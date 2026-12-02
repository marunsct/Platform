// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Bindings (ADR 0010, technical specification §7.9): what Matura made for one tenant, app and service. The binding of
// the service "main" is the tenant's placement for the app (§7.1–§7.8), which the placement API and the
// matura.placement.* events keep showing.

// Binding is one tenant's share of one of an app's services.
type Binding struct {
	ID            uuid.UUID  `json:"id"`
	TenantID      uuid.UUID  `json:"tenant_id"`
	AppID         uuid.UUID  `json:"app_id"`
	Service       string     `json:"service"`
	Kind          string     `json:"kind"`
	Mode          string     `json:"mode"`
	Manager       string     `json:"manager"`
	InstanceID    *uuid.UUID `json:"instance_id"`
	DatabaseName  *string    `json:"database_name"`
	SchemaName    *string    `json:"schema_name"`
	LocationLabel *string    `json:"location_label"`
	KeyPrefix     *string    `json:"key_prefix,omitempty"` // valkey: what the tenant's keys and channels start with
	State         string     `json:"state"`
	Error         *string    `json:"error,omitempty"`
	Drift         *string    `json:"drift,omitempty"` // what the last drift check found and could not repair
	Dedicated     bool       `json:"dedicated,omitempty"`
	Version       int64      `json:"version"`
}

const bindingCols = `id, tenant_id, app_id, service, kind, mode, manager, instance_id, database_name, schema_name,
	location_label, state, error, version, dedicated, drift, key_prefix`

func scanBinding(row pgx.Row) (Binding, error) {
	var b Binding
	err := row.Scan(&b.ID, &b.TenantID, &b.AppID, &b.Service, &b.Kind, &b.Mode, &b.Manager, &b.InstanceID,
		&b.DatabaseName, &b.SchemaName, &b.LocationLabel, &b.State, &b.Error, &b.Version, &b.Dedicated, &b.Drift,
		&b.KeyPrefix)
	return b, mapErr(err)
}

// HideInstallation takes off a binding what only the installation's operators see: it names their servers.
func (b *Binding) HideInstallation() { b.Error, b.Drift, b.InstanceID = nil, nil, nil }

// HideInstallation is the same for a placement.
func (p *Placement) HideInstallation() { p.Error, p.DBServerID = nil, nil }

// Placement is the binding as the placement API shows it.
func (b Binding) Placement() Placement {
	return Placement{ID: b.ID, TenantID: b.TenantID, AppID: b.AppID, Mode: b.Mode, Manager: b.Manager,
		DBServerID: b.InstanceID, DatabaseName: b.DatabaseName, SchemaName: b.SchemaName, LocationLabel: b.LocationLabel,
		State: b.State, Error: b.Error, Version: b.Version, Dedicated: b.Dedicated}
}

// bindingSubject names a binding in the audit log and in events; the service "main" keeps its placement's name there.
func bindingSubject(tenantID uuid.UUID, appSlug, service string) string {
	return "tenants/" + tenantID.String() + "/apps/" + appSlug + "/bindings/" + service
}

// auditNames are the action prefix and subject under which what maturad does to a binding is audited.
func auditNames(tenantID uuid.UUID, appSlug, service string) (prefix, subject string) {
	if service == MainService {
		return "placement", "tenants/" + tenantID.String() + "/apps/" + appSlug + "/placement"
	}
	return "binding", bindingSubject(tenantID, appSlug, service)
}

// emitBinding records a change of a binding: matura.binding.<event> and, for the service "main", also
// matura.placement.<event>, which alone is audited there (they are one change). The app's events carry all of it; the
// entry in the tenant's audit log does not name the server (HideInstallation).
func emitBinding(ctx context.Context, tx pgx.Tx, event, appSlug string, b Binding) error {
	typ, subject := "binding."+event, bindingSubject(b.TenantID, appSlug, b.Service)
	hidden := b
	hidden.HideInstallation()
	var full, shown any = b, hidden
	if b.Service == MainService {
		if _, err := queueEvent(ctx, tx, b.Version, b.TenantID, typ, subject, b); err != nil {
			return err
		}
		typ, subject = "placement."+event, "tenants/"+b.TenantID.String()+"/apps/"+appSlug+"/placement"
		full, shown = b.Placement(), hidden.Placement()
	}
	if _, err := queueEvent(ctx, tx, b.Version, b.TenantID, typ, subject, full); err != nil {
		return err
	}
	return audit(ctx, tx, b.TenantID, typ, subject, shown)
}

// AppBindings are the calling app's bindings for a tenant, "main" first.
func (s *Store) AppBindings(ctx context.Context, app App, tenantID uuid.UUID) ([]Binding, error) {
	var out []Binding
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+bindingCols+` FROM binding WHERE tenant_id = $1 AND app_id = $2
			ORDER BY service <> 'main', service`, tenantID, app.ID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Binding, error) { return scanBinding(r) })
		return err
	})
	return out, err
}

// AppBinding is the calling app's binding of a service for a tenant.
func (s *Store) AppBinding(ctx context.Context, app App, tenantID uuid.UUID, service string) (Binding, error) {
	var out Binding
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = serviceBinding(ctx, tx, tenantID, app.ID, service, "")
		return err
	})
	return out, err
}

// serviceBinding is the app's binding of a service for a tenant, locked when asked.
func serviceBinding(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID, service, lock string) (Binding, error) {
	return scanBinding(tx.QueryRow(ctx, `SELECT `+bindingCols+` FROM binding
		WHERE tenant_id = $1 AND app_id = $2 AND service = $3 `+lock, tenantID, appID, service))
}

// changeBinding locks the app's binding, lets fn decide the new state (or none), and records it.
func (s *Store) changeBinding(ctx context.Context, app App, tenantID uuid.UUID, service string,
	fn func(tx pgx.Tx, b Binding) (state, event string, err error)) (Binding, error) {
	var out Binding
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		b, err := serviceBinding(ctx, tx, tenantID, app.ID, service, "FOR UPDATE")
		if err != nil {
			return err
		}
		state, event, err := fn(tx, b)
		if err != nil || state == "" {
			out = b
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = $2, error = NULL, version = $3,
			updated_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID, state, v))
		if err != nil {
			return err
		}
		return emitBinding(ctx, tx, event, app.Slug, out)
	})
	return out, err
}

func stateErr(state, want string) error {
	return conflictf("the placement is %s; this needs it to be %s", state, want)
}

// RegisterBinding records storage an app created itself (manager: app) and marks the binding provisioned.
func (s *Store) RegisterBinding(ctx context.Context, app App, tenantID uuid.UUID, service string,
	in AppStorage) (Binding, error) {
	if in.LocationLabel == "" || len(in.LocationLabel) > 200 {
		return Binding{}, invalid("location_label is required (at most 200 characters), e.g. \"eu-west-1 / prod-db\"")
	}
	return s.changeBinding(ctx, app, tenantID, service, func(tx pgx.Tx, b Binding) (string, string, error) {
		if b.Manager != "app" {
			return "", "", conflictf("Matura manages this tenant's storage; ask for credentials instead")
		}
		switch b.State {
		case "requested", "provisioned", "failed", "ready":
		default:
			return "", "", stateErr(b.State, "requested, provisioned or ready")
		}
		if _, err := tx.Exec(ctx, `UPDATE binding SET location_label = $2, database_name = $3, schema_name = $4
			WHERE id = $1`, b.ID, in.LocationLabel, nullable(in.DatabaseName), nullable(in.SchemaName)); err != nil {
			return "", "", err
		}
		if b.State == "ready" { // moved within the app's own storage: stays ready, the change is still an event
			return "ready", "ready", nil
		}
		return "provisioned", "provisioned", nil
	})
}

// BindingReady records that the app migrated the tenant's storage and serves it.
func (s *Store) BindingReady(ctx context.Context, app App, tenantID uuid.UUID, service string) (Binding, error) {
	return s.changeBinding(ctx, app, tenantID, service, func(_ pgx.Tx, b Binding) (string, string, error) {
		switch b.State {
		case "ready":
			return "", "", nil
		case "provisioned", "migrating":
			return "ready", "ready", nil
		}
		return "", "", stateErr(b.State, "provisioned")
	})
}

// BindingDataDeleted records that the app deleted a retiring tenant's data. App-managed storage is then gone;
// platform-managed storage is dropped by the provisioner, which marks it deleted.
func (s *Store) BindingDataDeleted(ctx context.Context, app App, tenantID uuid.UUID, service string) (Binding, error) {
	return s.changeBinding(ctx, app, tenantID, service, func(tx pgx.Tx, b Binding) (string, string, error) {
		switch {
		case b.State == "deleted":
			return "", "", nil
		case b.State != "retiring":
			return "", "", stateErr(b.State, "retiring (the tenant is being deleted)")
		case b.Manager == "app":
			return "deleted", "deleted", nil
		}
		_, err := tx.Exec(ctx, `UPDATE binding SET data_deleted_at = coalesce(data_deleted_at, now()),
			next_attempt_at = now() WHERE id = $1`, b.ID)
		return "", "", err
	})
}

// retireBindings starts deleting a tenant's storage for every app and service (tenant.deleting).
func retireBindings(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT `+bindingCols+` FROM binding
		WHERE tenant_id = $1 AND state NOT IN ('retiring', 'deleted') ORDER BY app_id, service = 'main', service
		FOR UPDATE`, tenantID)
	if err != nil {
		return err
	}
	bs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Binding, error) { return scanBinding(r) })
	if err != nil {
		return err
	}
	for _, b := range bs {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		var slug string
		if err := tx.QueryRow(ctx, `SELECT slug FROM app WHERE id = $1`, b.AppID).Scan(&slug); err != nil {
			return err
		}
		out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'retiring', version = $2,
			next_attempt_at = now(), attempts = 0, updated_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID, v))
		if err != nil {
			return err
		}
		if err := emitBinding(ctx, tx, "retiring", slug, out); err != nil {
			return err
		}
	}
	return nil
}

// planChoice is what a tenant's plan asks of where its data goes.
type planChoice struct {
	required  *string // data_mode_required, which is about postgres
	dedicated bool    // likewise
	services  map[string]ServiceLimit
}

func tenantPlanChoice(ctx context.Context, tx pgx.Tx, t Tenant) (planChoice, error) {
	var c planChoice
	if t.Plan == nil {
		return c, nil
	}
	var limits []byte
	err := tx.QueryRow(ctx, `SELECT data_mode_required, dedicated, limits FROM plan WHERE id = $1`, *t.Plan).
		Scan(&c.required, &c.dedicated, &limits)
	if err != nil {
		if mapErr(err) == ErrNotFound {
			return c, nil
		}
		return c, err
	}
	var l struct {
		Services map[string]ServiceLimit `json:"services"`
	}
	// a plan written before limits.services meant something may hold anything there
	_ = json.Unmarshal(limits, &l)
	c.services = l.Services
	return c, nil
}

// of returns the mode the plan requires of a kind of service (nil: none) and whether it asks for a dedicated instance.
func (c planChoice) of(kind string) (required *string, dedicated bool) {
	if kind == "postgres" {
		required, dedicated = c.required, c.dedicated
	}
	if l, ok := c.services[kind]; ok {
		if l.Mode != "" {
			required = &l.Mode
		}
		dedicated = dedicated || l.Dedicated
	}
	return required, dedicated
}

// chooseMode picks the mode for a tenant enabling a service (DP-3): the plan's required mode, else the tenant's
// default if the service supports it, else the service's default. dedicated is the plan's: the tenant's data goes on
// an instance of its own (such a plan requires database mode).
func chooseMode(c planChoice, t Tenant, app string, svc Service) (mode string, dedicated bool, err error) {
	required, dedicated := c.of(svc.Kind)
	if required != nil {
		if !slices.Contains(svc.Modes, *required) {
			if svc.Name == MainService {
				return "", false, invalid("the tenant's plan requires %s data placement, which %s does not support",
					*required, app)
			}
			return "", false, invalid("the tenant's plan requires %s data placement, which the service %q of %s "+
				"does not support", *required, svc.Name, app)
		}
		return *required, dedicated, nil
	}
	if svc.Kind == "postgres" && slices.Contains(svc.Modes, t.DataModeDefault) {
		return t.DataModeDefault, dedicated, nil
	}
	return svc.Default, dedicated, nil
}

// ensureBindings requests the bindings a tenant that enabled an app lacks, one per service, and returns the one of
// "main" (nil when the app has none). With enabling, as when the tenant enables the app, a binding deleted earlier is
// requested again and a service the plan cannot have refuses the whole call; without, only missing bindings are made
// and such a service is left out.
func ensureBindings(ctx context.Context, tx pgx.Tx, t Tenant, app App, enabling bool) (main *Binding, made int,
	err error) {
	choice, err := tenantPlanChoice(ctx, tx, t)
	if err != nil {
		return nil, 0, err
	}
	services := app.Manifest.StorageServices()
	// "main" last, so that placement.requested follows what else enabling the app asked for
	slices.SortStableFunc(services, func(a, b Service) int {
		switch {
		case a.Name == b.Name:
			return 0
		case a.Name == MainService:
			return 1
		case b.Name == MainService:
			return -1
		}
		return 0
	})
	for _, svc := range services {
		b, err := serviceBinding(ctx, tx, t.ID, app.ID, svc.Name, "")
		switch {
		case err == nil && (b.State != "deleted" || !enabling):
			if svc.Name == MainService {
				main = &b
			}
			continue
		case err != nil && !errors.Is(err, ErrNotFound):
			return nil, 0, err
		}
		mode, dedicated, err := chooseMode(choice, t, app.Slug, svc)
		if err != nil {
			if !enabling {
				continue
			}
			return nil, 0, err
		}
		var waiting *string
		if dedicated && svc.Manager == "platform" {
			msg := waitingFor(svc.Name)
			waiting = &msg
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return nil, 0, err
		}
		b, err = scanBinding(tx.QueryRow(ctx, `INSERT INTO binding (id, tenant_id, app_id, service, kind, mode, manager,
				state, version, dedicated, error)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'requested', $8, $9, $10)
			ON CONFLICT (tenant_id, app_id, service) DO UPDATE SET kind = EXCLUDED.kind, mode = EXCLUDED.mode,
				manager = EXCLUDED.manager, state = 'requested', instance_id = NULL, database_name = NULL,
				schema_name = NULL, role_name = NULL, role_secret = NULL, owner_role_secret = NULL,
				pending_role_secret = NULL, pending_owner_secret = NULL, location_label = NULL, error = EXCLUDED.error,
				drift = NULL, key_prefix = NULL, provider = NULL,
				dedicated = EXCLUDED.dedicated, version = EXCLUDED.version, updated_at = now()
			RETURNING `+bindingCols, ids.New(), t.ID, app.ID, svc.Name, svc.Kind, mode, svc.Manager, v, dedicated,
			waiting))
		if err != nil {
			return nil, 0, err
		}
		if err := emitBinding(ctx, tx, "requested", app.Slug, b); err != nil {
			return nil, 0, err
		}
		made++
		if svc.Name == MainService {
			main = &b
		}
	}
	return main, made, nil
}

// missingBindings finds tenants that lack the binding of a service their app now lists: the service was added to the
// manifest after they enabled the app, or an older replica enabled it. Only apps whose manifest lists services are
// looked at. A service whose mode the tenant's plan cannot have is not counted (ensureBindings would leave it out).
const missingBindings = `SELECT ta.tenant_id, a.slug
	FROM app a JOIN tenant_app ta ON ta.app_id = a.id AND ta.status = 'enabled'
		JOIN tenant t ON t.id = ta.tenant_id AND t.status NOT IN ('deleting', 'deleted')
		LEFT JOIN plan pl ON pl.id = t.plan
	WHERE a.status = 'active' AND jsonb_typeof(a.manifest->'services') = 'array' AND EXISTS (
		SELECT 1 FROM (
			SELECT s->>'name' AS name, s->>'kind' AS kind, s->'modes' AS modes
				FROM jsonb_array_elements(a.manifest->'services') s
				WHERE s->>'kind' <> 'celery' -- a recipe over other services, with no bindings of its own
			UNION ALL SELECT 'main', 'postgres', a.manifest->'tenancy'->'modes'
				WHERE jsonb_typeof(a.manifest->'tenancy'->'modes') = 'array'
		) svc
		WHERE NOT EXISTS (SELECT 1 FROM binding b WHERE b.tenant_id = t.id AND b.app_id = a.id AND b.service = svc.name)
		  AND coalesce(svc.modes ? coalesce(pl.limits #>> ARRAY['services', svc.kind, 'mode'],
				CASE WHEN svc.kind = 'postgres' THEN pl.data_mode_required END), true))
	ORDER BY a.slug, ta.tenant_id LIMIT 100`

// ReconcileBindings brings bindings in line with what tenants and manifests ask for, and returns how many it requested
// or retired: it requests the bindings of services added to an app, and retires those of a tenant being deleted that
// are not retiring (a replica from before linked services retires only "main").
func (s *Store) ReconcileBindings(ctx context.Context) (int, error) {
	type missing struct {
		tenant uuid.UUID
		app    string
	}
	var lacking []missing
	var orphans []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, missingBindings)
		if err != nil {
			return err
		}
		if lacking, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (missing, error) {
			var m missing
			return m, r.Scan(&m.tenant, &m.app)
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT DISTINCT b.tenant_id FROM binding b JOIN tenant t ON t.id = b.tenant_id
			WHERE t.status IN ('deleting', 'deleted') AND b.state NOT IN ('retiring', 'deleted') LIMIT 100`)
		if err != nil {
			return err
		}
		orphans, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	var failed []error // one tenant's failure does not stop the others
	for _, m := range lacking {
		made := 0
		err := s.tx(ctx, Scope{TenantID: m.tenant, Operator: true}, func(tx pgx.Tx) error {
			// locked so that a deletion or a disabling that happens now is seen, or waits
			t, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1 FOR SHARE`, m.tenant))
			if err != nil || t.Status == "deleting" || t.Status == "deleted" {
				return err
			}
			app, err := getAppBySlug(ctx, tx, m.app)
			if err != nil {
				return err
			}
			var enabled bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_app WHERE tenant_id = $1 AND app_id = $2
				AND status = 'enabled')`, m.tenant, app.ID).Scan(&enabled); err != nil || !enabled {
				return err
			}
			_, made, err = ensureBindings(ctx, tx, t, app, false)
			return err
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("bindings of %s for tenant %s: %w", m.app, m.tenant, err))
			continue
		}
		n += made
	}
	for _, tid := range orphans {
		if err := s.tx(ctx, Scope{TenantID: tid, Operator: true}, func(tx pgx.Tx) error {
			return retireBindings(ctx, tx, tid)
		}); err != nil {
			failed = append(failed, fmt.Errorf("retiring the bindings of tenant %s: %w", tid, err))
			continue
		}
		n++
	}
	return n, errors.Join(failed...)
}

// checkBindingPlans refuses a manifest with a service that a tenant already using the app cannot be given: its plan
// requires a mode the service does not list.
func checkBindingPlans(ctx context.Context, tx pgx.Tx, app App) error {
	for _, svc := range app.Manifest.StorageServices() {
		var tenant, mode string
		err := tx.QueryRow(ctx, `SELECT t.slug, r.mode FROM tenant_app ta
				JOIN tenant t ON t.id = ta.tenant_id AND t.status NOT IN ('deleting', 'deleted')
				JOIN plan pl ON pl.id = t.plan
				CROSS JOIN LATERAL (SELECT coalesce(pl.limits #>> ARRAY['services', $3, 'mode'],
					CASE WHEN $3 = 'postgres' THEN pl.data_mode_required END) AS mode) r
			WHERE ta.app_id = $1 AND ta.status = 'enabled' AND r.mode IS NOT NULL AND NOT r.mode = ANY ($4)
				AND NOT EXISTS (SELECT 1 FROM binding b WHERE b.tenant_id = t.id AND b.app_id = $1 AND b.service = $2)
			LIMIT 1`, app.ID, svc.Name, svc.Kind, svc.Modes).Scan(&tenant, &mode)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		return invalid("the service %q cannot be added: the organisation %s uses the app on a plan that requires %s "+
			"data placement, which the service does not list", svc.Name, tenant, mode)
	}
	return nil
}
