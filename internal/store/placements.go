// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
)

// Data placement (technical specification §7, TS7b): where each tenant's data for each app lives, and its lifecycle
// requested → provisioned → ready → retiring → deleted. Platform-managed placements are provisioned by
// internal/placement; app-managed ones are registered by the app.

func placementAAD(id uuid.UUID, purpose string) string {
	return "placement:" + id.String() + ":" + purpose
}

// ListPlacements returns where a tenant's data lives for each app it enabled.
func (s *Store) ListPlacements(ctx context.Context, sc Scope, tenantID uuid.UUID) ([]Placement, error) {
	var out []Placement
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+placementCols+` FROM binding
			WHERE tenant_id = $1 AND service = 'main' ORDER BY created_at`,
			tenantID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Placement, error) { return scanPlacement(r) })
		return err
	})
	return out, err
}

// ListTenantBindings are the tenant's bindings of every app and service, by app, "main" first.
func (s *Store) ListTenantBindings(ctx context.Context, sc Scope, tenantID uuid.UUID) ([]Binding, error) {
	var out []Binding
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+bindingColsWaiting+` FROM binding WHERE tenant_id = $1
			ORDER BY app_id, service <> 'main', service`, tenantID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Binding, error) { return scanBindingWaiting(r, s.readyGrace) })
		if err != nil {
			return err
		}
		bs := make([]uuid.UUID, len(out))
		for i, b := range out {
			bs[i] = b.ID
		}
		checks, err := latestChecks(ctx, tx, bs)
		for i := range out {
			out[i].DataCheck = checks[out[i].ID]
		}
		return err
	})
	return out, err
}

// AppPlacement is the calling app's placement for a tenant.
func (s *Store) AppPlacement(ctx context.Context, app App, tenantID uuid.UUID) (Placement, error) {
	var out Placement
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = scanPlacement(tx.QueryRow(ctx, `SELECT `+placementCols+` FROM binding
			WHERE tenant_id = $1 AND app_id = $2 AND service = 'main'`, tenantID, app.ID))
		return err
	})
	return out, err
}

// AppStorage is what an app-managed placement says about where it keeps the tenant's data.
type AppStorage struct {
	LocationLabel string `json:"location_label"`
	DatabaseName  string `json:"database_name,omitempty"`
	SchemaName    string `json:"schema_name,omitempty"`
}

// RegisterPlacement records storage an app created itself (manager: app) and marks it provisioned.
func (s *Store) RegisterPlacement(ctx context.Context, app App, tenantID uuid.UUID, in AppStorage) (Placement, error) {
	b, err := s.RegisterBinding(ctx, app, tenantID, MainService, in)
	return b.Placement(), err
}

// PlacementReady records that the app migrated the tenant's storage and serves it.
func (s *Store) PlacementReady(ctx context.Context, app App, tenantID uuid.UUID) (Placement, error) {
	b, err := s.BindingReady(ctx, app, tenantID, MainService)
	return b.Placement(), err
}

// PlacementDataDeleted records that the app deleted a retiring tenant's data.
func (s *Store) PlacementDataDeleted(ctx context.Context, app App, tenantID uuid.UUID) (Placement, error) {
	return s.PlacementDataDeletedWith(ctx, app, tenantID, nil)
}

// PlacementDataDeletedWith is PlacementDataDeleted with the app's own account of what it deleted.
func (s *Store) PlacementDataDeletedWith(ctx context.Context, app App, tenantID uuid.UUID,
	report *AppDataReport) (Placement, error) {
	b, err := s.BindingDataDeletedWith(ctx, app, tenantID, MainService, report)
	return b.Placement(), err
}

// waitingForServer is a dedicated placement's error until an operator assigns it a server.
const waitingForServer = "waiting for an operator to assign a dedicated database server " +
	"(PUT /admin/v1/tenants/{tid}/apps/{app}/db-server)"

// waitingFor is a dedicated binding's error until an operator assigns it an instance.
func waitingFor(service string) string {
	if service == MainService {
		return waitingForServer
	}
	return "waiting for an operator to assign a dedicated instance " +
		"(PUT /admin/v1/tenants/{tid}/apps/{app}/bindings/" + service + "/instance)"
}

// AssignDBServer says which database server a platform-managed placement is created on: AssignInstance for "main".
func (s *Store) AssignDBServer(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug string,
	server uuid.UUID) (Placement, error) {
	b, err := s.AssignInstance(ctx, sc, tenantID, appSlug, MainService, server)
	return b.Placement(), err
}

// AssignInstance says which instance a platform-managed binding is created on (operators), before it is created:
// moving existing storage is not supported. A dedicated binding takes only a dedicated instance that holds no other
// tenant's data; any other binding only an instance that is not dedicated. The provisioner then uses that instance and
// no other.
func (s *Store) AssignInstance(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug, service string,
	instance uuid.UUID) (Binding, error) {
	var out Binding
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		b, err := serviceBinding(ctx, tx, tenantID, app.ID, service, "FOR UPDATE")
		if err != nil {
			return err
		}
		if b.Manager != "platform" {
			return fmt.Errorf("%w: the app manages this tenant's storage itself", ErrConflict)
		}
		if b.State != "requested" && b.State != "failed" {
			return fmt.Errorf("%w: the placement is %s; a server is assigned before the storage is created "+
				"(moving it is not supported)", ErrConflict, b.State)
		}
		var name, status, kind string
		var dedicated bool
		// the lock makes two assignments, or an assignment and a change of the flag, wait for each other
		err = tx.QueryRow(ctx, `SELECT name, status, dedicated, kind FROM service_instance WHERE id = $1 FOR UPDATE`,
			instance).Scan(&name, &status, &dedicated, &kind)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return invalid("%s %s does not exist", instanceNoun(b.Kind), instance)
		case err != nil:
			return err
		case kind != b.Kind:
			return invalid("instance %q is %s; the service %q needs %s", name, kind, service, b.Kind)
		case status != "active":
			return invalid("%s %q is %s; assign an active one", instanceNoun(b.Kind), name, status)
		case b.Dedicated && !dedicated:
			return invalid("the tenant needs a dedicated server, and %q is not one", name)
		case !b.Dedicated && dedicated:
			return invalid("%s %q is dedicated; this placement is not", instanceNoun(b.Kind), name)
		}
		if dedicated {
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM binding
				WHERE instance_id = $1 AND tenant_id <> $2 AND state <> 'deleted')`, instance, tenantID).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return fmt.Errorf("%w: dedicated server %q already holds another tenant's data", ErrConflict, name)
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanBinding(tx.QueryRow(ctx, `UPDATE binding SET instance_id = $2, state = 'requested',
				error = NULL, attempts = 0, next_attempt_at = now(), version = $3, updated_at = now()
			WHERE id = $1 RETURNING `+bindingCols, b.ID, instance, v))
		if err != nil {
			return err
		}
		prefix, subject := auditNames(tenantID, app.Slug, service)
		// the tenant's log says that a server was assigned; which one is the installation's business
		if err := audit(ctx, tx, tenantID, prefix+".server.assigned", subject, map[string]any{}); err != nil {
			return err
		}
		if err := audit(ctx, tx, uuid.Nil, prefix+".server.assigned", subject,
			map[string]any{"db_server_id": instance, "db_server": name, "previous_db_server_id": b.InstanceID}); err != nil {
			return err
		}
		return emitBinding(ctx, tx, "requested", app.Slug, out)
	})
	return out, err
}

// Credentials connect an app to a platform-managed placement (technical specification §7.4).
type Credentials struct {
	Host       string    `json:"host"`
	Port       int       `json:"port"`
	SSLMode    string    `json:"sslmode"`
	Database   string    `json:"database"`
	User       string    `json:"user"`
	Password   string    `json:"password"`
	SearchPath string    `json:"search_path,omitempty"`
	Mode       string    `json:"mode"`
	ExpiresAt  time.Time `json:"expires_at"` // when the password is next replaced (§7.4); ask again then
	// ConnectionLimit is how many connections the tenant's own role may have open in all, as last applied to it (§7.7);
	// 0: no limit, as in shared mode.
	ConnectionLimit int `json:"connection_limit,omitempty"`
}

// PlacementCredentials returns the runtime credentials of a platform-managed placement, or with migrate the role
// that owns the tables (the same role except in shared mode). A suspended tenant gets none (ErrTenantSuspended),
// whatever its mode, and one just resumed none (ErrConflict) until the provisioner has let its role log in again: a
// password the server refuses would look like a fault to the app.
func (s *Store) PlacementCredentials(ctx context.Context, km secrets.KeyManager, app App, tenantID uuid.UUID,
	migrate bool) (Credentials, error) {
	l, err := s.tenantLogin(ctx, km, app, tenantID, MainService, migrate)
	if err != nil {
		return Credentials{}, err
	}
	return l.Credentials, nil
}

// instanceNoun is what messages call an instance of an engine.
func instanceNoun(kind string) string {
	if kind == "postgres" {
		return "database server"
	}
	return kind + " instance"
}

// login is what a platform-managed binding logs in with, and what the binding is.
type login struct {
	Credentials
	kind, provider, keyPrefix string
}

// storedLogin is a binding's login as it is stored.
type storedLogin struct {
	id                  uuid.UUID
	database            *string
	role, owner         *string
	secret, ownerSecret []byte
	changed             time.Time
	pending             bool
	host, sslmode       string
	port                int
	kind                string
	provider, keyPrefix *string
	connectionLimit     int
}

const storedLoginCols = `p.id, p.database_name, s.host, s.port, s.sslmode, p.role_name, p.role_secret,
	p.owner_role_name, p.owner_role_secret, p.password_changed_at, p.pending_role_secret IS NOT NULL, p.kind,
	p.provider, p.key_prefix,
	CASE WHEN p.mode = 'shared' THEN 0 ELSE greatest(coalesce((p.role_limits->>'connection_limit')::bigint, 0), 0) END`

func scanStoredLogin(row pgx.Row) (storedLogin, error) {
	var l storedLogin
	err := row.Scan(&l.id, &l.database, &l.host, &l.port, &l.sslmode, &l.role, &l.secret, &l.owner, &l.ownerSecret,
		&l.changed, &l.pending, &l.kind, &l.provider, &l.keyPrefix, &l.connectionLimit)
	return l, mapErr(err)
}

// open opens the login's password, or with migrate the owner's.
func (s *Store) open(km secrets.KeyManager, l storedLogin, migrate bool) (Credentials, error) {
	role, sealed, purpose := l.role, l.secret, "runtime"
	if migrate && l.owner != nil {
		role, sealed, purpose = l.owner, l.ownerSecret, "owner"
	}
	// a Postgres login is one into a database, a Valkey login one limited to a key prefix
	namespace := l.database
	if l.kind == "valkey" {
		namespace = l.keyPrefix
	}
	if role != nil && sealed == nil && namespace != nil { // see RepairPasswords
		return Credentials{}, conflictf("the storage's password is being restored; try again shortly")
	}
	if role == nil || sealed == nil || namespace == nil {
		return Credentials{}, fmt.Errorf("placement %s has no stored credentials", l.id)
	}
	pw, err := km.Open(sealed, placementAAD(l.id, purpose))
	if err != nil {
		return Credentials{}, err
	}
	c := Credentials{Host: l.host, Port: l.port, SSLMode: l.sslmode, User: *role, Password: string(pw),
		ConnectionLimit: l.connectionLimit}
	if l.database != nil {
		c.Database = *l.database
	}
	c.ExpiresAt = s.credentialsExpiry(time.Now(), l.changed, l.pending).UTC().Truncate(time.Second)
	return c, nil
}

// tenantLogin is the login of a tenant's binding of a service, refused as PlacementCredentials says.
func (s *Store) tenantLogin(ctx context.Context, km secrets.KeyManager, app App, tenantID uuid.UUID, service string,
	migrate bool) (login, error) {
	var b Binding
	var stored storedLogin
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		var err error
		if b, err = serviceBinding(ctx, tx, tenantID, app.ID, service, ""); err != nil {
			return err
		}
		if b.Manager != "platform" {
			return conflictf("the app manages this tenant's storage itself")
		}
		var suspended, closed bool
		if err := tx.QueryRow(ctx, `SELECT `+loginDisabled+`, p.login_disabled OR p.access_pending
				FROM tenant t
			JOIN binding p ON p.tenant_id = t.id AND p.id = $2 WHERE t.id = $1`, tenantID, b.ID).
			Scan(&suspended, &closed); err != nil {
			return mapErr(err)
		}
		if suspended {
			return ErrTenantSuspended
		}
		switch b.State {
		case "provisioned", "migrating", "ready":
		default:
			return stateErr(b.State, "provisioned or ready")
		}
		if closed {
			return conflictf("access to the organisation's storage is being restored; try again shortly")
		}
		// the lock waits for a password change under way, so that a replaced password is never handed out
		stored, err = scanStoredLogin(tx.QueryRow(ctx, `SELECT `+storedLoginCols+`
			FROM binding p JOIN service_instance s ON s.id = p.instance_id WHERE p.id = $1 FOR SHARE OF p`, b.ID))
		return err
	})
	if err != nil {
		return login{}, err
	}
	c, err := s.open(km, stored, migrate)
	if err != nil {
		return login{}, err
	}
	c.Mode = b.Mode
	if b.SchemaName != nil {
		c.SearchPath = *b.SchemaName
	}
	return stored.as(c), nil
}

// as is the stored login with its password opened.
func (l storedLogin) as(c Credentials) login {
	out := login{Credentials: c, kind: l.kind}
	if l.provider != nil {
		out.provider = *l.provider
	}
	if l.keyPrefix != nil {
		out.keyPrefix = *l.keyPrefix
	}
	return out
}

// appLogin is the app binding of a service: what its shared tenants log in with, on the instance that has held them
// longest. It belongs to no tenant, so no tenant's suspension refuses it.
func (s *Store) appLogin(ctx context.Context, km secrets.KeyManager, app App, service string,
	migrate bool) (login, error) {
	const held = `app_id = $1 AND service = $2 AND manager = 'platform' AND mode = 'shared' AND state <> 'deleted'
		AND role_name IS NOT NULL AND instance_id IS NOT NULL`
	var holders []storedLogin
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var instance uuid.UUID
		err := tx.QueryRow(ctx, `SELECT instance_id FROM binding WHERE `+held+`
			ORDER BY created_at, id LIMIT 1`, app.ID, service).Scan(&instance)
		if errors.Is(err, pgx.ErrNoRows) {
			if app.Manifest.service(service).Name == "" {
				return ErrNotFound
			}
			return conflictf("no organisation shares storage of the service %q yet", service)
		}
		if err != nil {
			return err
		}
		// the lock waits for a password change under way
		rows, err := tx.Query(ctx, `SELECT `+storedLoginCols+`
			FROM binding p JOIN service_instance s ON s.id = p.instance_id
			WHERE `+held+` AND p.instance_id = $3
			ORDER BY p.role_secret IS NULL, p.updated_at DESC LIMIT 20 FOR SHARE OF p`, app.ID, service, instance)
		if err != nil {
			return err
		}
		holders, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (storedLogin, error) { return scanStoredLogin(r) })
		return err
	})
	if err != nil {
		return login{}, err
	}
	// every holder has the same password, sealed under its own tenant's key: any that opens will do
	err = conflictf("no organisation shares storage of the service %q yet", service)
	for _, h := range holders {
		var c Credentials
		if c, err = s.open(km, h, migrate); err == nil {
			c.Mode = "shared"
			out := h.as(c)
			if out.keyPrefix != "" { // not narrower than the app's namespace
				out.keyPrefix = ValkeyNamespace(app.Slug, service, c.Mode, strings.HasPrefix(out.keyPrefix, "{"))
			}
			return out, nil
		}
	}
	return login{}, err
}

// ServiceCredentials connect an app to a platform-managed binding under the key names of the Service Binding
// Specification 1.1.0 (technical specification §7.9.5).
type ServiceCredentials struct {
	Type       string `json:"type"`     // the client protocol
	Provider   string `json:"provider"` // the engine
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	URI        string `json:"uri"`
	Database   string `json:"database,omitempty"` // postgres
	SSLMode    string `json:"sslmode"`
	SearchPath string `json:"search_path,omitempty"`
	// KeyPrefix is what every key and channel of the tenant starts with, or without a tenant of the app (valkey).
	KeyPrefix string    `json:"key_prefix,omitempty"`
	Service   string    `json:"service"`
	Mode      string    `json:"mode"`
	ExpiresAt time.Time `json:"expires_at"`
}

// BindingCredentials returns the login of a tenant's binding of a service, or without a tenant (uuid.Nil) of the app
// binding that the app's shared tenants use. With migrate it is the role that owns the tables, which only Postgres
// has.
func (s *Store) BindingCredentials(ctx context.Context, km secrets.KeyManager, app App, tenantID uuid.UUID,
	service string, migrate bool) (ServiceCredentials, error) {
	if migrate && app.Manifest.service(service).Kind == "valkey" {
		return ServiceCredentials{}, invalid("purpose migrate is about postgres: a valkey binding has one login")
	}
	var l login
	var err error
	if tenantID == uuid.Nil {
		l, err = s.appLogin(ctx, km, app, service, migrate)
	} else {
		l, err = s.tenantLogin(ctx, km, app, tenantID, service, migrate)
	}
	if err != nil {
		return ServiceCredentials{}, err
	}
	out := ServiceCredentials{Host: l.Host, Port: l.Port, Username: l.User, Password: l.Password, SSLMode: l.SSLMode,
		Service: service, Mode: l.Mode, ExpiresAt: l.ExpiresAt}
	uri := url.URL{User: url.UserPassword(l.User, l.Password),
		Host: net.JoinHostPort(strings.Trim(l.Host, "[]"), strconv.Itoa(l.Port))}
	switch l.kind {
	case "postgres":
		out.Type, out.Provider, out.Database, out.SearchPath = "postgresql", "postgresql", l.Database, l.SearchPath
		uri.Scheme, uri.Path, uri.RawQuery = "postgresql", "/"+l.Database, "sslmode="+url.QueryEscape(l.SSLMode)
	case "valkey":
		out.Type, out.Provider, out.KeyPrefix = "redis", l.provider, l.keyPrefix
		uri.Scheme = "rediss"
		if l.SSLMode == "disable" {
			uri.Scheme = "redis"
		}
	default:
		return ServiceCredentials{}, fmt.Errorf("no credential format for a %s binding", l.kind)
	}
	out.URI = uri.String()
	return out, nil
}

// --- the provisioner's side ------------------------------------------------------------------------------------------

// PlacementJob is a platform-managed placement that needs work: provisioning (Retire false) or dropping (Retire true).
type PlacementJob struct {
	Placement
	AppSlug    string
	Service    string
	Kind       string // the engine
	TenantSlug string
	Attempts   int
	Retire     bool
	// for Retire: what was created
	RoleName      *string
	OwnerRoleName *string
	KeyPrefix     *string
	// for provisioning
	Extensions []string        // the Postgres extensions the app's manifest lists for the service
	RoleLimits json.RawMessage // what the tenant's plan and overrides ask of its own role
}

// NextPlacementJob returns the next platform-managed placement due for provisioning or dropping among the engines
// named (none: all), or ErrNotFound.
func (s *Store) NextPlacementJob(ctx context.Context, kinds ...string) (PlacementJob, error) {
	return s.NextPlacementJobElsewhere(ctx, nil, kinds...)
}

// nextPlacement selects the next placement to make or to drop. Each kind is found through a partial index of its own
// (migration 0111), so that the bindings of deleted organisations that wait for their app are not read at every turn.
// $1 are the engines (null: any) and $2 the organisations to leave out.
func nextPlacement() string {
	branch := func(condition string) string {
		return `(SELECT p.id, p.next_attempt_at FROM binding p JOIN app a ON a.id = p.app_id
			WHERE ` + ofKinds + ` AND p.manager = 'platform' AND p.next_attempt_at <= now()
			  AND p.tenant_id <> ALL ($2) AND ` + condition + `
			ORDER BY p.next_attempt_at, p.id LIMIT 1)`
	}
	return `SELECT id FROM (` +
		// a dedicated placement without a server waits for an operator
		branch(`p.state IN ('requested', 'failed') AND (NOT p.dedicated OR p.instance_id IS NOT NULL)`) + ` UNION ALL ` +
		branch(`p.state = 'retiring' AND p.data_deleted_at IS NOT NULL
				-- shared storage whose rows Matura deletes itself (delete.by: matura, W7) is dropped only after
				-- Matura's deletion finished, or an operator gave their word: never on the app's :deleted alone
				AND NOT (p.mode = 'shared' AND p.kind = 'postgres'
					AND coalesce(p.data_delete_by, a.manifest #>> ARRAY['data', 'services', p.service, 'delete', 'by'],
						'') = 'matura'
					AND NOT EXISTS (SELECT 1 FROM data_run r WHERE r.binding_id = p.id AND r.final
						AND r.kind IN ('delete', 'vouch')))`) + `) c
		ORDER BY next_attempt_at, id LIMIT 1`
}

// NextPlacementJobElsewhere is NextPlacementJob leaving out the organisations named, whose storage is being worked on
// just now.
func (s *Store) NextPlacementJobElsewhere(ctx context.Context, busy []uuid.UUID, kinds ...string) (PlacementJob,
	error) {
	if busy == nil {
		busy = []uuid.UUID{} // "<> ALL (NULL)" would select nothing
	}
	var j PlacementJob
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `SELECT p.id, p.tenant_id, p.app_id, p.mode, p.manager, p.instance_id,
				p.database_name, p.schema_name, p.location_label, p.state, p.error, p.version,
				a.slug, t.slug, p.attempts, p.state = 'retiring', p.role_name, p.owner_role_name, p.dedicated,
				a.manifest, `+roleLimits+`, p.kind, p.service, p.key_prefix
			FROM binding p JOIN app a ON a.id = p.app_id JOIN tenant t ON t.id = p.tenant_id
				LEFT JOIN plan pl ON pl.id = t.plan
			WHERE p.id = (`+nextPlacement()+`)`, kinds, busy)
		var m Manifest
		err := mapErr(row.Scan(&j.ID, &j.TenantID, &j.AppID, &j.Mode, &j.Manager, &j.DBServerID, &j.DatabaseName,
			&j.SchemaName, &j.LocationLabel, &j.State, &j.Error, &j.Version, &j.AppSlug, &j.TenantSlug, &j.Attempts,
			&j.Retire, &j.RoleName, &j.OwnerRoleName, &j.Dedicated, rawManifest{&m}, &j.RoleLimits,
			&j.Kind, &j.Service, &j.KeyPrefix))
		j.Extensions = m.service(j.Service).Extensions
		return err
	})
	return j, err
}

// PlacementServer is the database server a job provisions on: the one an operator assigned, if any, and otherwise
// the one PickInstance chooses. A dedicated placement is never given a server nobody assigned.
func (s *Store) PlacementServer(ctx context.Context, j PlacementJob) (uuid.UUID, error) {
	if j.DBServerID == nil {
		if j.Dedicated {
			return uuid.Nil, invalid("%s", waitingFor(j.Service))
		}
		return s.PickInstance(ctx, j)
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var name, status string
		if err := tx.QueryRow(ctx, `SELECT name, status FROM service_instance WHERE id = $1`, *j.DBServerID).
			Scan(&name, &status); err != nil {
			return mapErr(err)
		}
		if status != "active" {
			return invalid("the assigned %s %q is %s; activate it or assign another", instanceNoun(j.Kind), name, status)
		}
		return nil
	})
	return *j.DBServerID, err
}

// PickInstance chooses where a new binding goes: for shared mode the instance already holding the app's shared
// namespace, else the active, non-dedicated instance of that engine with the fewest bindings.
func (s *Store) PickInstance(ctx context.Context, j PlacementJob) (uuid.UUID, error) {
	kind, appID, mode := j.Kind, j.AppID, j.Mode
	var id uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if mode == "shared" {
			err := tx.QueryRow(ctx, `SELECT p.instance_id FROM binding p JOIN service_instance s ON s.id = p.instance_id
				WHERE p.app_id = $1 AND p.mode = 'shared' AND p.manager = 'platform' AND s.status = 'active'
					AND s.kind = $2 AND p.service = $3 AND NOT s.dedicated AND p.role_name IS NOT NULL
				ORDER BY p.created_at LIMIT 1`, appID, kind, j.Service).Scan(&id)
			if err == nil {
				return nil
			}
			if err != pgx.ErrNoRows {
				return err
			}
		}
		err := tx.QueryRow(ctx, `SELECT s.id FROM service_instance s
			WHERE s.kind = $1 AND s.status = 'active' AND NOT s.dedicated
			ORDER BY (SELECT count(*) FROM binding p WHERE p.instance_id = s.id AND p.state <> 'deleted'), s.name
			LIMIT 1`, kind).Scan(&id)
		if err == pgx.ErrNoRows {
			if kind != "postgres" {
				return invalid("no active %s instance is registered; an operator adds one at /admin/v1/service-instances",
					kind)
			}
			return invalid("no active database server is registered; an operator adds one at /admin/v1/db-servers")
		}
		return err
	})
	return id, err
}

// SharedRolePasswords returns the passwords of the shared-mode roles of one of the app's services ("main" unless
// named) on a server, as another tenant's binding holds them: the roles are common to those tenants, so provisioning one more must not change them. found is false
// when no placement holds them yet. When some do but none opens (their keys are unavailable), it is an error.
func (s *Store) SharedRolePasswords(ctx context.Context, km secrets.KeyManager, appID, server uuid.UUID,
	service ...string) (runtime, owner string, found bool, err error) {
	of := MainService
	if len(service) > 0 {
		of = service[0]
	}
	type held struct {
		id             uuid.UUID
		runtime, owner []byte
	}
	var rows []held
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		r, err := tx.Query(ctx, `SELECT id, role_secret, owner_role_secret FROM binding
			WHERE app_id = $1 AND instance_id = $2 AND service = $3 AND mode = 'shared' AND manager = 'platform'
			AND role_secret IS NOT NULL AND (owner_role_secret IS NOT NULL OR owner_role_name IS NULL)
			ORDER BY updated_at DESC LIMIT 20`, appID, server, of)
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(r, func(r pgx.CollectableRow) (held, error) {
			var h held
			return h, r.Scan(&h.id, &h.runtime, &h.owner)
		})
		return err
	})
	if err != nil {
		return "", "", false, err
	}
	// opened outside the transaction: it may call a key service; any tenant's copy will do
	for _, h := range rows {
		var a, b []byte
		if a, err = km.Open(h.runtime, placementAAD(h.id, "runtime")); err != nil {
			continue
		}
		if h.owner != nil { // an engine whose shared namespace has one login has no owner
			if b, err = km.Open(h.owner, placementAAD(h.id, "owner")); err != nil {
				continue
			}
		}
		return string(a), string(b), true, nil
	}
	if err != nil {
		err = fmt.Errorf("the shared roles' passwords cannot be opened: %w", err)
	}
	return "", "", false, err
}

// Provisioned is what the provisioner created for a placement.
type Provisioned struct {
	DBServerID              uuid.UUID
	Database, Schema, Label string
	Role, Owner             string
	RolePassword            string
	OwnerPassword           string
	RoleLimits              json.RawMessage // applied to the tenant's own role; empty in shared mode
	KeyPrefix, Provider     string          // valkey
}

// PlacementProvisioned stores what was created (passwords sealed) and marks the placement provisioned.
func (s *Store) PlacementProvisioned(ctx context.Context, km secrets.KeyManager, j PlacementJob, in Provisioned) error {
	km = s.forTenant(km, j.TenantID)
	sealed, err := km.Seal([]byte(in.RolePassword), placementAAD(j.ID, "runtime"))
	if err != nil {
		return err
	}
	var owner any
	var ownerSealed []byte
	if in.Owner != "" {
		owner = in.Owner
		if ownerSealed, err = km.Seal([]byte(in.OwnerPassword), placementAAD(j.ID, "owner")); err != nil {
			return err
		}
	}
	limits := []byte(`{}`)
	if len(in.RoleLimits) > 0 {
		limits = in.RoleLimits
	}
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		// the flag may have changed since the server was chosen; the lock holds it until this is recorded
		var dedicated bool
		if err := tx.QueryRow(ctx, `SELECT dedicated FROM service_instance WHERE id = $1 FOR SHARE`, in.DBServerID).
			Scan(&dedicated); err != nil {
			return mapErr(err)
		}
		if dedicated != j.Dedicated {
			return invalid("the %s's dedicated flag changed while the storage was being created", instanceNoun(j.Kind))
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'provisioned', error = NULL,
				instance_id = $2, database_name = $3, schema_name = $4, role_name = $5, role_secret = $6,
				owner_role_name = $7, owner_role_secret = $8, location_label = $9, attempts = 0, version = $10,
				role_limits = $11, key_prefix = $13, provider = $14, updated_at = now(),
				pending_role_secret = NULL, pending_owner_secret = NULL, rotation_attempts = 0,
				rotation_attempt_at = now(), drift = NULL, drift_check_at = now() + $12::interval,
				-- shared mode's passwords are as old as the roles', which this tenant joins
				password_changed_at = coalesce((SELECT min(o.password_changed_at) FROM binding o
					WHERE binding.mode = 'shared' AND o.mode = 'shared' AND o.manager = 'platform' AND o.id <> $1
						AND o.app_id = binding.app_id AND o.service = binding.service AND o.instance_id = $2 AND o.state <> 'deleted'
						AND o.role_secret IS NOT NULL), now())
			WHERE id = $1 AND state IN ('requested', 'failed') AND (instance_id IS NULL OR instance_id = $2)
			RETURNING `+bindingCols,
			j.ID, in.DBServerID, nullable(in.Database), nullable(in.Schema), in.Role, sealed, owner, ownerSealed, in.Label, v,
			limits, driftEvery, nullable(in.KeyPrefix), nullable(in.Provider)))
		if err != nil {
			// ErrNotFound: the tenant started deleting meanwhile (the next round drops it), or another server was
			// assigned (the next round uses it)
			return err
		}
		return emitBinding(ctx, tx, "provisioned", j.AppSlug, out)
	})
}

// PlacementDropped marks a retired placement's storage as gone.
func (s *Store) PlacementDropped(ctx context.Context, j PlacementJob) error {
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'deleted', error = NULL,
				role_secret = NULL, owner_role_secret = NULL, pending_role_secret = NULL, pending_owner_secret = NULL,
				attempts = 0, version = $2, updated_at = now()
			WHERE id = $1 AND state = 'retiring' RETURNING `+bindingCols, j.ID, v))
		if err != nil {
			return err
		}
		return emitBinding(ctx, tx, "deleted", j.AppSlug, out)
	})
}

// PlacementFailed records a failed step and when to try again (1 min doubling to 1 h). Provisioning failures show
// as state failed; a failed drop stays retiring with the error.
func (s *Store) PlacementFailed(ctx context.Context, j PlacementJob, cause error) error {
	wait := time.Minute << min(j.Attempts, 6)
	msg := storable(cause.Error(), 500)
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE binding SET error = $2, attempts = attempts + 1,
				next_attempt_at = now() + $3::interval,
				state = CASE WHEN state = 'requested' THEN 'failed' ELSE state END
			-- a server assigned while this attempt ran is tried at once
			WHERE id = $1 AND (state = 'retiring' OR instance_id IS NOT DISTINCT FROM $4)`, j.ID, msg,
			fmt.Sprintf("%d seconds", int(min(wait, time.Hour).Seconds())), j.DBServerID)
		return err
	})
}
