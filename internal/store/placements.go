// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
)

// Data placement (technical specification §7, TS7b): where each tenant's data for each app lives, and its lifecycle
// requested → provisioned → ready → retiring → deleted. Platform-managed placements are provisioned by
// internal/placement; app-managed ones are registered by the app.

func placementSubject(p Placement, appSlug string) string {
	return "tenants/" + p.TenantID.String() + "/apps/" + appSlug + "/placement"
}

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

// changePlacement locks the app's placement for a tenant, lets fn decide the new state (or none), and records it.
func (s *Store) changePlacement(ctx context.Context, app App, tenantID uuid.UUID,
	fn func(tx pgx.Tx, p Placement) (state, event string, err error)) (Placement, error) {
	var out Placement
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		p, err := scanPlacement(tx.QueryRow(ctx, `SELECT `+placementCols+` FROM binding
			WHERE tenant_id = $1 AND app_id = $2 AND service = 'main' FOR UPDATE`, tenantID, app.ID))
		if err != nil {
			return err
		}
		state, event, err := fn(tx, p)
		if err != nil || state == "" {
			out = p
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanPlacement(tx.QueryRow(ctx, `UPDATE binding SET state = $2, error = NULL, version = $3,
			updated_at = now() WHERE id = $1 RETURNING `+placementCols, p.ID, state, v))
		if err != nil {
			return err
		}
		return emit(ctx, tx, v, tenantID, event, placementSubject(out, app.Slug), out)
	})
	return out, err
}

func stateErr(p Placement, want string) error {
	return fmt.Errorf("%w: the placement is %s; this needs it to be %s", ErrConflict, p.State, want)
}

// AppStorage is what an app-managed placement says about where it keeps the tenant's data.
type AppStorage struct {
	LocationLabel string `json:"location_label"`
	DatabaseName  string `json:"database_name,omitempty"`
	SchemaName    string `json:"schema_name,omitempty"`
}

// RegisterPlacement records storage an app created itself (manager: app) and marks it provisioned.
func (s *Store) RegisterPlacement(ctx context.Context, app App, tenantID uuid.UUID, in AppStorage) (Placement, error) {
	if in.LocationLabel == "" || len(in.LocationLabel) > 200 {
		return Placement{}, invalid("location_label is required (at most 200 characters), e.g. \"eu-west-1 / prod-db\"")
	}
	return s.changePlacement(ctx, app, tenantID, func(tx pgx.Tx, p Placement) (string, string, error) {
		if p.Manager != "app" {
			return "", "", fmt.Errorf("%w: Matura manages this tenant's storage; ask for credentials instead", ErrConflict)
		}
		switch p.State {
		case "requested", "provisioned", "failed", "ready":
		default:
			return "", "", stateErr(p, "requested, provisioned or ready")
		}
		if _, err := tx.Exec(ctx, `UPDATE binding SET location_label = $2, database_name = $3, schema_name = $4
			WHERE id = $1`, p.ID, in.LocationLabel, nullable(in.DatabaseName), nullable(in.SchemaName)); err != nil {
			return "", "", err
		}
		if p.State == "ready" { // moved within the app's own storage: stays ready, the change is still an event
			return "ready", "placement.ready", nil
		}
		return "provisioned", "placement.provisioned", nil
	})
}

// PlacementReady records that the app migrated the tenant's storage and serves it.
func (s *Store) PlacementReady(ctx context.Context, app App, tenantID uuid.UUID) (Placement, error) {
	return s.changePlacement(ctx, app, tenantID, func(_ pgx.Tx, p Placement) (string, string, error) {
		switch p.State {
		case "ready":
			return "", "", nil
		case "provisioned", "migrating":
			return "ready", "placement.ready", nil
		}
		return "", "", stateErr(p, "provisioned")
	})
}

// PlacementDataDeleted records that the app deleted a retiring tenant's data. App-managed storage is then gone;
// platform-managed storage is dropped by the provisioner, which marks it deleted.
func (s *Store) PlacementDataDeleted(ctx context.Context, app App, tenantID uuid.UUID) (Placement, error) {
	return s.changePlacement(ctx, app, tenantID, func(tx pgx.Tx, p Placement) (string, string, error) {
		switch {
		case p.State == "deleted":
			return "", "", nil
		case p.State != "retiring":
			return "", "", stateErr(p, "retiring (the tenant is being deleted)")
		case p.Manager == "app":
			return "deleted", "placement.deleted", nil
		}
		_, err := tx.Exec(ctx, `UPDATE binding SET data_deleted_at = coalesce(data_deleted_at, now()),
			next_attempt_at = now() WHERE id = $1`, p.ID)
		return "", "", err
	})
}

// retirePlacements starts deleting a tenant's storage for every app (tenant.deleting).
func retirePlacements(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT `+placementCols+` FROM binding
		WHERE tenant_id = $1 AND state NOT IN ('retiring', 'deleted') FOR UPDATE`, tenantID)
	if err != nil {
		return err
	}
	ps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Placement, error) { return scanPlacement(r) })
	if err != nil {
		return err
	}
	for _, p := range ps {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		var slug string
		if err := tx.QueryRow(ctx, `SELECT slug FROM app WHERE id = $1`, p.AppID).Scan(&slug); err != nil {
			return err
		}
		out, err := scanPlacement(tx.QueryRow(ctx, `UPDATE binding SET state = 'retiring', version = $2,
			next_attempt_at = now(), attempts = 0, updated_at = now() WHERE id = $1 RETURNING `+placementCols, p.ID, v))
		if err != nil {
			return err
		}
		if err := emit(ctx, tx, v, tenantID, "placement.retiring", placementSubject(out, slug), out); err != nil {
			return err
		}
	}
	return nil
}

// waitingForServer is a dedicated placement's error until an operator assigns it a server.
const waitingForServer = "waiting for an operator to assign a dedicated database server " +
	"(PUT /admin/v1/tenants/{tid}/apps/{app}/db-server)"

// AssignDBServer says which database server a platform-managed placement is created on (operators), before it is
// created: moving existing storage is not supported. A dedicated placement takes only a dedicated server that holds no
// other tenant's data; any other placement only a server that is not dedicated. The provisioner then uses that server
// and no other.
func (s *Store) AssignDBServer(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug string,
	server uuid.UUID) (Placement, error) {
	var out Placement
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		p, err := scanPlacement(tx.QueryRow(ctx, `SELECT `+placementCols+` FROM binding
			WHERE tenant_id = $1 AND app_id = $2 AND service = 'main' FOR UPDATE`, tenantID, app.ID))
		if err != nil {
			return err
		}
		if p.Manager != "platform" {
			return fmt.Errorf("%w: the app manages this tenant's storage itself", ErrConflict)
		}
		if p.State != "requested" && p.State != "failed" {
			return fmt.Errorf("%w: the placement is %s; a server is assigned before the storage is created "+
				"(moving it is not supported)", ErrConflict, p.State)
		}
		var name, status string
		var dedicated bool
		// the lock makes two assignments, or an assignment and a change of the flag, wait for each other
		err = tx.QueryRow(ctx, `SELECT name, status, dedicated FROM service_instance WHERE id = $1 AND kind = 'postgres' FOR UPDATE`, server).
			Scan(&name, &status, &dedicated)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return invalid("database server %s does not exist", server)
		case err != nil:
			return err
		case status != "active":
			return invalid("database server %q is %s; assign an active one", name, status)
		case p.Dedicated && !dedicated:
			return invalid("the tenant needs a dedicated server, and %q is not one", name)
		case !p.Dedicated && dedicated:
			return invalid("database server %q is dedicated; this placement is not", name)
		}
		if dedicated {
			var taken bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM binding
				WHERE instance_id = $1 AND tenant_id <> $2 AND state <> 'deleted')`, server, tenantID).Scan(&taken); err != nil {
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
		out, err = scanPlacement(tx.QueryRow(ctx, `UPDATE binding SET instance_id = $2, state = 'requested',
				error = NULL, attempts = 0, next_attempt_at = now(), version = $3, updated_at = now()
			WHERE id = $1 RETURNING `+placementCols, p.ID, server, v))
		if err != nil {
			return err
		}
		if err := audit(ctx, tx, tenantID, "placement.server.assigned", placementSubject(out, app.Slug),
			map[string]any{"db_server_id": server, "db_server": name, "previous_db_server_id": p.DBServerID}); err != nil {
			return err
		}
		return emit(ctx, tx, v, tenantID, "placement.requested", placementSubject(out, app.Slug), out)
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
}

// PlacementCredentials returns the runtime credentials of a platform-managed placement, or with migrate the role
// that owns the tables (the same role except in shared mode). A suspended tenant gets none (ErrTenantSuspended),
// whatever its mode, and one just resumed none (ErrConflict) until the provisioner has let its role log in again: a
// password the server refuses would look like a fault to the app.
func (s *Store) PlacementCredentials(ctx context.Context, km secrets.KeyManager, app App, tenantID uuid.UUID,
	migrate bool) (Credentials, error) {
	var c Credentials
	var p Placement
	var role, owner *string
	var sealed, ownerSealed []byte
	var changed time.Time
	var pending bool
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		var err error
		p, err = scanPlacement(tx.QueryRow(ctx, `SELECT `+placementCols+` FROM binding
			WHERE tenant_id = $1 AND app_id = $2 AND service = 'main'`, tenantID, app.ID))
		if err != nil {
			return err
		}
		if p.Manager != "platform" {
			return fmt.Errorf("%w: the app manages this tenant's storage itself", ErrConflict)
		}
		var suspended, closed bool
		if err := tx.QueryRow(ctx, `SELECT `+loginDisabled+`, p.login_disabled OR p.access_pending
				FROM tenant t
			JOIN binding p ON p.tenant_id = t.id AND p.id = $2 WHERE t.id = $1`, tenantID, p.ID).
			Scan(&suspended, &closed); err != nil {
			return mapErr(err)
		}
		if suspended {
			return ErrTenantSuspended
		}
		switch p.State {
		case "provisioned", "migrating", "ready":
		default:
			return stateErr(p, "provisioned or ready")
		}
		if closed {
			return fmt.Errorf("%w: access to the organisation's storage is being restored; try again shortly",
				ErrConflict)
		}
		// the lock waits for a password change under way, so that a replaced password is never handed out
		return tx.QueryRow(ctx, `SELECT s.host, s.port, s.sslmode, p.role_name, p.role_secret, p.owner_role_name,
				p.owner_role_secret, p.password_changed_at, p.pending_role_secret IS NOT NULL
			FROM binding p JOIN service_instance s ON s.id = p.instance_id WHERE p.id = $1 FOR SHARE OF p`, p.ID).
			Scan(&c.Host, &c.Port, &c.SSLMode, &role, &sealed, &owner, &ownerSealed, &changed, &pending)
	})
	if err != nil {
		return Credentials{}, err
	}
	purpose := "runtime"
	if migrate && owner != nil {
		role, sealed, purpose = owner, ownerSealed, "owner"
	}
	if role != nil && sealed == nil && p.DatabaseName != nil { // see RepairPasswords
		return Credentials{}, fmt.Errorf("%w: the storage's password is being restored; try again shortly", ErrConflict)
	}
	if role == nil || sealed == nil || p.DatabaseName == nil {
		return Credentials{}, fmt.Errorf("placement %s has no stored credentials", p.ID)
	}
	pw, err := km.Open(sealed, placementAAD(p.ID, purpose))
	if err != nil {
		return Credentials{}, err
	}
	c.Database, c.User, c.Password, c.Mode = *p.DatabaseName, *role, string(pw), p.Mode
	if p.SchemaName != nil {
		c.SearchPath = *p.SchemaName
	}
	c.ExpiresAt = s.credentialsExpiry(time.Now(), changed, pending).UTC().Truncate(time.Second)
	return c, nil
}

// --- the provisioner's side ------------------------------------------------------------------------------------------

// PlacementJob is a platform-managed placement that needs work: provisioning (Retire false) or dropping (Retire true).
type PlacementJob struct {
	Placement
	AppSlug    string
	Kind       string // the engine
	TenantSlug string
	Attempts   int
	Retire     bool
	// for Retire: what was created
	RoleName      *string
	OwnerRoleName *string
	// for provisioning
	Extensions []string        // the Postgres extensions the app's manifest lists
	RoleLimits json.RawMessage // what the tenant's plan and overrides ask of its own role
}

// NextPlacementJob returns the next platform-managed placement due for provisioning or dropping among the engines
// named (none: all), or ErrNotFound.
func (s *Store) NextPlacementJob(ctx context.Context, kinds ...string) (PlacementJob, error) {
	var j PlacementJob
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `SELECT p.id, p.tenant_id, p.app_id, p.mode, p.manager, p.instance_id,
				p.database_name, p.schema_name, p.location_label, p.state, p.error, p.version,
				a.slug, t.slug, p.attempts, p.state = 'retiring', p.role_name, p.owner_role_name, p.dedicated,
				CASE WHEN jsonb_typeof(a.manifest->'tenancy'->'extensions') = 'array'
					THEN ARRAY(SELECT jsonb_array_elements_text(a.manifest->'tenancy'->'extensions')) ELSE '{}' END,
				`+roleLimits+`, p.kind
			FROM binding p JOIN app a ON a.id = p.app_id JOIN tenant t ON t.id = p.tenant_id
				LEFT JOIN plan pl ON pl.id = t.plan
			WHERE `+ofKinds+` AND p.manager = 'platform' AND p.next_attempt_at <= now()
			  AND (p.state IN ('requested', 'failed') OR (p.state = 'retiring' AND p.data_deleted_at IS NOT NULL))
			  -- a dedicated placement without a server waits for an operator
			  AND (p.state = 'retiring' OR NOT p.dedicated OR p.instance_id IS NOT NULL)
			ORDER BY p.next_attempt_at LIMIT 1`, kinds)
		return mapErr(row.Scan(&j.ID, &j.TenantID, &j.AppID, &j.Mode, &j.Manager, &j.DBServerID, &j.DatabaseName,
			&j.SchemaName, &j.LocationLabel, &j.State, &j.Error, &j.Version, &j.AppSlug, &j.TenantSlug, &j.Attempts,
			&j.Retire, &j.RoleName, &j.OwnerRoleName, &j.Dedicated, &j.Extensions, &j.RoleLimits,
			&j.Kind))
	})
	return j, err
}

// PlacementServer is the database server a job provisions on: the one an operator assigned, if any, and otherwise
// the one PickInstance chooses. A dedicated placement is never given a server nobody assigned.
func (s *Store) PlacementServer(ctx context.Context, j PlacementJob) (uuid.UUID, error) {
	if j.DBServerID == nil {
		if j.Dedicated {
			return uuid.Nil, invalid(waitingForServer)
		}
		return s.PickInstance(ctx, j.Kind, j.AppID, j.Mode)
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var name, status string
		if err := tx.QueryRow(ctx, `SELECT name, status FROM service_instance WHERE id = $1`, *j.DBServerID).
			Scan(&name, &status); err != nil {
			return mapErr(err)
		}
		if status != "active" {
			return invalid("the assigned database server %q is %s; activate it or assign another", name, status)
		}
		return nil
	})
	return *j.DBServerID, err
}

// PickInstance chooses where a new binding goes: for shared mode the instance already holding the app's shared
// namespace, else the active, non-dedicated instance of that engine with the fewest bindings.
func (s *Store) PickInstance(ctx context.Context, kind string, appID uuid.UUID, mode string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if mode == "shared" {
			err := tx.QueryRow(ctx, `SELECT p.instance_id FROM binding p JOIN service_instance s ON s.id = p.instance_id
				WHERE p.app_id = $1 AND p.mode = 'shared' AND p.manager = 'platform' AND s.status = 'active'
					AND s.kind = $2 AND NOT s.dedicated AND p.database_name IS NOT NULL
				ORDER BY p.created_at LIMIT 1`, appID, kind).Scan(&id)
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
				return invalid("no active %s instance is registered", kind)
			}
			return invalid("no active database server is registered; an operator adds one at /admin/v1/db-servers")
		}
		return err
	})
	return id, err
}

// SharedRolePasswords returns the passwords of the app's shared-mode roles on a server, as another tenant's placement
// holds them: the roles are common to those tenants, so provisioning one more must not change them. found is false
// when no placement holds them yet. When some do but none opens (their keys are unavailable), it is an error.
func (s *Store) SharedRolePasswords(ctx context.Context, km secrets.KeyManager, appID, server uuid.UUID) (runtime,
	owner string, found bool, err error) {
	type held struct {
		id             uuid.UUID
		runtime, owner []byte
	}
	var rows []held
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		r, err := tx.Query(ctx, `SELECT id, role_secret, owner_role_secret FROM binding
			WHERE app_id = $1 AND instance_id = $2 AND mode = 'shared' AND manager = 'platform'
			AND role_secret IS NOT NULL AND (owner_role_secret IS NOT NULL OR owner_role_name IS NULL)
			ORDER BY updated_at DESC LIMIT 20`, appID, server)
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
			return invalid("the database server's dedicated flag changed while the storage was being created")
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err := scanPlacement(tx.QueryRow(ctx, `UPDATE binding SET state = 'provisioned', error = NULL,
				instance_id = $2, database_name = $3, schema_name = $4, role_name = $5, role_secret = $6,
				owner_role_name = $7, owner_role_secret = $8, location_label = $9, attempts = 0, version = $10,
				role_limits = $11, updated_at = now(),
				pending_role_secret = NULL, pending_owner_secret = NULL, rotation_attempts = 0,
				rotation_attempt_at = now(),
				-- shared mode's passwords are as old as the roles', which this tenant joins
				password_changed_at = coalesce((SELECT min(o.password_changed_at) FROM binding o
					WHERE binding.mode = 'shared' AND o.mode = 'shared' AND o.manager = 'platform' AND o.id <> $1
						AND o.app_id = binding.app_id AND o.instance_id = $2 AND o.state <> 'deleted'
						AND o.role_secret IS NOT NULL), now())
			WHERE id = $1 AND state IN ('requested', 'failed') AND (instance_id IS NULL OR instance_id = $2)
			RETURNING `+placementCols,
			j.ID, in.DBServerID, nullable(in.Database), nullable(in.Schema), in.Role, sealed, owner, ownerSealed, in.Label, v,
			limits))
		if err != nil {
			// ErrNotFound: the tenant started deleting meanwhile (the next round drops it), or another server was
			// assigned (the next round uses it)
			return err
		}
		return emit(ctx, tx, v, j.TenantID, "placement.provisioned", placementSubject(out, j.AppSlug), out)
	})
}

// PlacementDropped marks a retired placement's storage as gone.
func (s *Store) PlacementDropped(ctx context.Context, j PlacementJob) error {
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err := scanPlacement(tx.QueryRow(ctx, `UPDATE binding SET state = 'deleted', error = NULL,
				role_secret = NULL, owner_role_secret = NULL, pending_role_secret = NULL, pending_owner_secret = NULL,
				attempts = 0, version = $2, updated_at = now()
			WHERE id = $1 AND state = 'retiring' RETURNING `+placementCols, j.ID, v))
		if err != nil {
			return err
		}
		return emit(ctx, tx, v, j.TenantID, "placement.deleted", placementSubject(out, j.AppSlug), out)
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
