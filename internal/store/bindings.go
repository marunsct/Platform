// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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
	// WaitingFor says who must act for the binding to move on (app, operator or matura) and Waiting what it waits
	// for, in plain words; WaitingSince is when it began. They are shown in listings and the app's own reads, not in
	// events, and are empty for a binding that waits for nothing.
	WaitingFor   string     `json:"waiting_for,omitempty"`
	Waiting      string     `json:"waiting,omitempty"`
	WaitingSince *time.Time `json:"waiting_since,omitempty"`
	// DataCheck is the latest count of the organisation's rows in the app's own database (ADR 0012), where the app
	// declared a data map and an operator registered a check login. Only the lists that ask for it fill it.
	DataCheck *DataCheck `json:"data_check,omitempty"`

	claimed bool // the app said it deleted the data (data_deleted_at is set)
	// legacyReady: the stored manifest does not say who confirms this storage (see legacyReadyManifest)
	legacyReady bool
	// deletesItself: Matura deletes the service's rows itself: its data map said delete.by: matura when the
	// organisation's deletion began (W7; data_delete_by), or says so now on a binding with no such record
	deletesItself bool
}

const bindingCols = `id, tenant_id, app_id, service, kind, mode, manager, instance_id, database_name, schema_name,
	location_label, state, error, version, dedicated, drift, key_prefix`

func bindingDests(b *Binding) []any {
	return []any{&b.ID, &b.TenantID, &b.AppID, &b.Service, &b.Kind, &b.Mode, &b.Manager, &b.InstanceID,
		&b.DatabaseName, &b.SchemaName, &b.LocationLabel, &b.State, &b.Error, &b.Version, &b.Dedicated, &b.Drift,
		&b.KeyPrefix}
}

func scanBinding(row pgx.Row) (Binding, error) {
	var b Binding
	return b, mapErr(row.Scan(bindingDests(&b)...))
}

// bindingColsWaiting is bindingCols and when the binding last changed, for what scanBindingWaiting says about it.
const bindingColsWaiting = bindingCols + `, updated_at, data_deleted_at IS NOT NULL,
	coalesce((SELECT ` + legacyReadyManifest + ` FROM app a WHERE a.id = binding.app_id), false),
	coalesce(binding.data_delete_by, (SELECT a.manifest #>> ARRAY['data', 'services', binding.service, 'delete', 'by']
		FROM app a WHERE a.id = binding.app_id), '') = 'matura'`

// scanBindingWaiting scans bindingColsWaiting and says what the binding waits for; grace is the store's readyGrace.
func scanBindingWaiting(row pgx.Row, grace time.Duration) (Binding, error) {
	var b Binding
	var since time.Time
	if err := row.Scan(append(bindingDests(&b), &since, &b.claimed, &b.legacyReady, &b.deletesItself)...); err != nil {
		return b, mapErr(err)
	}
	b.fillWaiting(since, grace)
	return b, nil
}

// fillWaiting says who must act for the binding to move on. A binding in a state that waits for nobody says nothing.
func (b *Binding) fillWaiting(since time.Time, grace time.Duration) {
	detail, who := heldDetail(b.Error)
	mine := b.deletesItself && b.Kind == "postgres" && (b.Manager == "app" || b.Mode == "shared")
	switch {
	case b.State == "retiring" && mine && detail != "":
		// Matura deletes this service's rows itself, and its last turn stopped (W7). The names of a table and a
		// constraint are an operator's to read, in the binding's error: this text also goes to the organisation
		detail, _, _ = strings.Cut(detail, heldWhere)
		b.WaitingFor = WaitOperator
		b.Waiting = "Matura is deleting this organisation's data in the app's database and stopped: " + detail +
			". Matura tries again; an operator can fix the cause, or confirm the deletion"
	case b.State == "retiring" && mine:
		b.WaitingFor = WaitMatura
		b.Waiting = "Matura is deleting this organisation's data in the app's database, by the app's data map"
	case b.State == "retiring" && b.Manager == "app" && detail != "":
		// the app said its data is gone and Matura's count disagrees, or could not be made (ADR 0012 §5.2)
		b.WaitingFor = who
		if who == WaitApp {
			b.Waiting = "the app said it deleted this organisation's data, but Matura's count disagrees: " + detail +
				". The app must delete the rest; an operator who knows the data is gone can override the hold"
		} else {
			b.Waiting = "the app said it deleted this organisation's data, but Matura could not verify it: " + detail +
				". An operator can fix the check, or override the hold"
		}
	case b.State == "retiring" && b.Manager == "app" && b.claimed:
		b.WaitingFor = WaitMatura
		b.Waiting = "the app said it deleted this organisation's data; Matura is counting what is left"
	case b.State == "requested" && b.Manager == "app":
		b.WaitingFor = WaitApp
		b.Waiting = "the app has not registered its storage for this organisation and confirmed it is ready " +
			"(PUT, then POST :ready, on the app's bindings API)"
		if b.legacyReady && b.Mode == "shared" && !b.Dedicated && b.Kind == "postgres" && grace > 0 {
			// an app registered before the setting "ready" existed (readyGrace)
			b.Waiting += "; if it does not confirm by " + since.Add(grace).UTC().Format("2006-01-02 15:04 MST") +
				", Matura assumes the storage ready (the manifest does not say the app must confirm)"
		}
	case (b.State == "provisioned" || b.State == "migrating") && b.Manager == "app":
		b.WaitingFor = WaitApp
		b.Waiting = "the app has not confirmed that it migrated this organisation's storage and serves it " +
			"(POST :ready)"
	case b.State == "retiring" && b.Manager == "app":
		b.WaitingFor = WaitApp
		b.Waiting = "the organisation is being deleted: the app has not confirmed that it deleted this " +
			"organisation's data (POST :deleted), and Matura does not assume it did; an operator who knows the data " +
			"is gone can confirm it"
	case b.State == "requested" && b.Dedicated && b.InstanceID == nil:
		b.WaitingFor = WaitOperator
		b.Waiting = "an operator has not yet assigned the dedicated server this organisation's data needs"
	case b.State == "retiring":
		b.WaitingFor = WaitMatura
		b.Waiting = "Matura is removing this organisation's data"
	default:
		return
	}
	b.WaitingSince = &since
}

// Who a waiting binding waits for.
const (
	WaitApp      = "app"
	WaitOperator = "operator"
	WaitMatura   = "matura"
)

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
		rows, err := tx.Query(ctx, `SELECT `+bindingColsWaiting+` FROM binding WHERE tenant_id = $1 AND app_id = $2
			ORDER BY service <> 'main', service`, tenantID, app.ID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Binding, error) { return scanBindingWaiting(r, s.readyGrace) })
		return err
	})
	return out, err
}

// AppBinding is the calling app's binding of a service for a tenant.
func (s *Store) AppBinding(ctx context.Context, app App, tenantID uuid.UUID, service string) (Binding, error) {
	var out Binding
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = scanBindingWaiting(tx.QueryRow(ctx, `SELECT `+bindingColsWaiting+` FROM binding
			WHERE tenant_id = $1 AND app_id = $2 AND service = $3`, tenantID, app.ID, service), s.readyGrace)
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
//
// Where the app declared a data map for the service and an operator registered a check login, the claim is not
// believed unchecked: it is recorded, the binding stays retiring, and the provisioner counts (datarun.go). An app that
// says more than it deleted is held, not finished.
func (s *Store) BindingDataDeleted(ctx context.Context, app App, tenantID uuid.UUID, service string) (Binding, error) {
	return s.BindingDataDeletedWith(ctx, app, tenantID, service, nil)
}

// BindingDataDeletedWith is BindingDataDeleted with the app's own account of what it deleted (ADR 0012 §5.1), which is
// shown as the app's words and never as Matura's count.
func (s *Store) BindingDataDeletedWith(ctx context.Context, app App, tenantID uuid.UUID, service string,
	report *AppDataReport) (Binding, error) {
	if err := report.Validate(); err != nil {
		return Binding{}, err
	}
	out, err := s.changeBinding(ctx, app, tenantID, service, func(tx pgx.Tx, b Binding) (string, string, error) {
		mine := false // Matura deletes this service's data itself (delete.by: matura when the deletion began, W7)
		if b.State == "retiring" && b.Kind == "postgres" && (b.Manager == "app" || b.Mode == "shared") {
			var err error
			if mine, err = bindingDeletesItself(ctx, tx, b.ID); err != nil {
				return "", "", err
			}
		}
		switch {
		case b.State == "deleted":
			return "", "", nil
		case b.State != "retiring":
			return "", "", stateErr(b.State, "retiring (the tenant is being deleted)")
		case mine:
			// the app's word is recorded and changes nothing: the binding ends with Matura's own deletion
			return "", "", recordMaturaClaim(ctx, tx, app, b, report)
		case b.Manager == "app":
			checks, err := checksService(ctx, tx, b.AppID, service)
			if err != nil {
				return "", "", err
			}
			// a check that was in force when the deletion began still is, though its login or map went away since:
			// the claim is recorded and the provisioner holds it (review H4)
			inForce, err := bindingInForce(ctx, tx, b.ID)
			if err != nil {
				return "", "", err
			}
			if checks || inForce {
				return "", "", claimBinding(ctx, tx, app, b, report)
			}
			return "deleted", "deleted", nil
		}
		_, err := tx.Exec(ctx, `UPDATE binding SET data_deleted_at = coalesce(data_deleted_at, now()),
			next_attempt_at = now() WHERE id = $1`, b.ID)
		return "", "", err
	})
	if err == nil && out.State == "retiring" && out.Manager == "app" {
		// a claim that Matura counts after: the app is told what the binding waits for now
		if again, e := s.AppBinding(ctx, app, tenantID, service); e == nil {
			out = again
		}
	}
	return out, err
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
		// what is in force now decides how the app's word is weighed until the deletion ends (review H4), and who
		// deletes: a manifest that changes delete.by later does not move this deletion to another runner
		mapHash, login, err := checkInForce(ctx, tx, b)
		if err != nil {
			return err
		}
		out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'retiring', version = $2,
			next_attempt_at = now(), attempts = 0, updated_at = now(), data_map_hash = $3, data_check_login = $4,
			data_delete_by = `+deleteByNow+`, data_held_at = NULL
			WHERE id = $1 RETURNING `+bindingCols, b.ID, v, mapHash, login))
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
		// storage the app keeps in shared tables has nothing to prepare for one organisation: it is ready at once
		state, event, label := "requested", "requested", (*string)(nil)
		if svc.AutoReady() && svc.Manager == "app" && mode == "shared" && !dedicated {
			l := autoReadyLabel
			state, event, label = "ready", "ready", &l
		}
		b, err = scanBinding(tx.QueryRow(ctx, `INSERT INTO binding (id, tenant_id, app_id, service, kind, mode, manager,
				state, version, dedicated, error, location_label)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $11, $8, $9, $10, $12)
			ON CONFLICT (tenant_id, app_id, service) DO UPDATE SET kind = EXCLUDED.kind, mode = EXCLUDED.mode,
				manager = EXCLUDED.manager, state = EXCLUDED.state, instance_id = NULL, database_name = NULL,
				schema_name = NULL, role_name = NULL, role_secret = NULL, owner_role_secret = NULL,
				pending_role_secret = NULL, pending_owner_secret = NULL, location_label = EXCLUDED.location_label,
				error = EXCLUDED.error, drift = NULL, key_prefix = NULL, provider = NULL,
				dedicated = EXCLUDED.dedicated, version = EXCLUDED.version, updated_at = now(),
				data_deleted_at = NULL, data_map_hash = NULL, data_check_login = NULL, data_delete_by = NULL,
				data_held_at = NULL
			RETURNING `+bindingCols, ids.New(), t.ID, app.ID, svc.Name, svc.Kind, mode, svc.Manager, v, dedicated,
			waiting, state, label))
		if err != nil {
			return nil, 0, err
		}
		if err := emitBinding(ctx, tx, event, app.Slug, b); err != nil {
			return nil, 0, err
		}
		made++
		if svc.Name == MainService {
			main = &b
		}
	}
	return main, made, nil
}

// autoReadyLabel is where Matura says storage is when the app keeps it in shared tables and Matura marked it ready.
const autoReadyLabel = "kept by the app"

// autoReadyBindings finds bindings that wait for an app to confirm storage that needs no confirmation (the stored
// manifest says ready: auto): the rows made before the manifest that says so was applied. Only a manifest that says
// auto, and that Normalize accepted, so every row found is one markAutoReady marks; the order is by binding, so that
// nothing found and not marked (changed meanwhile) can keep the others out (review M5).
const autoReadyBindings = `SELECT b.tenant_id, a.slug, b.service
	FROM binding b JOIN app a ON a.id = b.app_id
	WHERE b.state = 'requested' AND b.manager = 'app' AND b.kind = 'postgres' AND b.mode = 'shared' AND NOT b.dedicated
		AND CASE WHEN b.service = 'main' THEN a.manifest #>> '{tenancy,ready}'
			WHEN jsonb_typeof(a.manifest->'services') = 'array' THEN (SELECT s->>'ready'
				FROM jsonb_array_elements(a.manifest->'services') s WHERE s->>'name' = b.service) END = 'auto'
	ORDER BY b.updated_at, b.id LIMIT 100`

// markAutoReady moves a requested binding of an auto-ready service to ready, as the app's :ready would, and answers
// whether it did. Locked and checked again, so that an app's own call that comes first is not repeated.
func markAutoReady(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, appSlug, service string) (bool, error) {
	app, err := getAppBySlug(ctx, tx, appSlug)
	if err != nil {
		return false, err
	}
	if !app.Manifest.service(service).AutoReady() {
		return false, nil
	}
	b, err := serviceBinding(ctx, tx, tenantID, app.ID, service, "FOR UPDATE")
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil || b.State != "requested" || b.Manager != "app" || b.Mode != "shared" || b.Dedicated {
		return false, err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return false, err
	}
	out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'ready', error = NULL,
		location_label = coalesce(location_label, $3), version = $2, updated_at = now() WHERE id = $1
		RETURNING `+bindingCols, b.ID, v, autoReadyLabel))
	if err != nil {
		return false, err
	}
	return true, emitBinding(ctx, tx, "ready", appSlug, out)
}

// SetReadyGrace sets how long a binding of shared storage that the app keeps, whose stored manifest does not say who
// confirms it, waits for the app before ReconcileBindings assumes it ready; zero, the default, never. Such a manifest
// was stored before the setting "ready" existed and says nothing: the binding is the app's to confirm, but an app that
// never does (it does not register, as nothing in its storage is per organisation) must not leave the organisation's
// tile at "setting up" for ever.
func (s *Store) SetReadyGrace(d time.Duration) { s.readyGrace = max(d, 0) }

// legacyReadyManifest is, for an app row aliased a and the binding row (the table binding), whether the stored
// manifest has storage for the binding's service that Matura may mark ready (shared, kept by the app, the only mode and
// manager) and does not say who confirms it. A manifest applied by this Matura writes ready out in that case, so what
// says nothing was stored by an older one. An explicit ready: app is not matched, and never repaired.
const legacyReadyManifest = `CASE WHEN binding.service = 'main' THEN
		coalesce(a.manifest #>> '{tenancy,ready}', '') = ''
		AND a.manifest #> '{tenancy,modes}' = '["shared"]'::jsonb AND a.manifest #> '{tenancy,managers}' = '["app"]'::jsonb
	WHEN jsonb_typeof(a.manifest->'services') = 'array' THEN EXISTS (SELECT 1
		FROM jsonb_array_elements(a.manifest->'services') s WHERE s->>'name' = binding.service
			AND coalesce(s->>'ready', '') = '' AND s->'modes' = '["shared"]'::jsonb AND s->>'manager' = 'app')
	ELSE false END`

// legacyReadyBindings finds the bindings legacyReadyManifest describes that have waited in requested for longer than
// the grace period ($1 seconds). Every row it finds is one markLegacyReady marks (the same conditions, and the order is
// by binding), so that nothing found and not marked can keep the others out (review M5); a limit keeps a round short.
const legacyReadyBindings = `SELECT binding.tenant_id, a.slug, binding.service
	FROM binding JOIN app a ON a.id = binding.app_id
	WHERE binding.state = 'requested' AND binding.manager = 'app' AND binding.kind = 'postgres'
		AND binding.mode = 'shared' AND NOT binding.dedicated
		AND binding.updated_at < now() - make_interval(secs => $1) AND ` + legacyReadyManifest + `
	ORDER BY binding.updated_at, binding.id LIMIT 100`

// graceText is a duration in the plain form of a setting: 1h, 30m, 90s.
func graceText(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", int(d.Round(time.Second)/time.Second))
}

// legacyReadyRule names the rule in the audit log.
const legacyReadyRule = "legacy-ready-grace"

// markLegacyReady moves a requested binding of legacy shared storage that waited longer than grace to ready, as the
// app's :ready would, with a label that says Matura assumed it and an audit entry that names the rule, and answers
// whether it did. Locked and checked again: an app that confirmed meanwhile, or a manifest applied meanwhile (which
// says ready), is not overridden.
func markLegacyReady(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, appSlug, service string,
	grace time.Duration) (bool, error) {
	app, err := getAppBySlug(ctx, tx, appSlug)
	if err != nil {
		return false, err
	}
	b, err := serviceBinding(ctx, tx, tenantID, app.ID, service, "FOR UPDATE")
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil || b.State != "requested" || b.Manager != "app" || b.Kind != "postgres" || b.Mode != "shared" ||
		b.Dedicated {
		return false, err
	}
	// the manifest as it is now, and the time by the database's clock, as legacyReadyBindings has them
	var due, legacy bool
	var waited float64
	if err := tx.QueryRow(ctx, `SELECT updated_at < now() - make_interval(secs => $2),
		extract(epoch FROM now() - updated_at)::float8,
		coalesce((SELECT `+legacyReadyManifest+` FROM app a WHERE a.id = binding.app_id), false)
		FROM binding WHERE id = $1`, b.ID, grace.Seconds()).Scan(&due, &waited, &legacy); err != nil || !due || !legacy {
		return false, err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return false, err
	}
	label := "assumed ready: no confirmation from the app after " + graceText(grace)
	out, err := scanBinding(tx.QueryRow(ctx, `UPDATE binding SET state = 'ready', error = NULL,
		location_label = $3, version = $2, updated_at = now() WHERE id = $1 RETURNING `+bindingCols, b.ID, v, label))
	if err != nil {
		return false, err
	}
	if err := emitBinding(ctx, tx, "ready", appSlug, out); err != nil {
		return false, err
	}
	prefix, subject := auditNames(tenantID, appSlug, service)
	why := "the app's manifest was stored before it said who confirms the storage, and the app did not confirm"
	return true, audit(ctx, tx, tenantID, prefix+".assumed-ready", subject,
		map[string]any{"rule": legacyReadyRule, "app": appSlug, "service": service, "grace": graceText(grace),
			"waited_seconds": int64(waited), "why": why})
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

// BindingWorkMark changes when something happened that ReconcileBindings may have work after: an app was changed
// (a service may have been added), or an organisation began to be deleted, whichever replica did it. It is asked at
// every round of the provisioner, so it reads only the apps and the few organisations being deleted.
func (s *Store) BindingWorkMark(ctx context.Context) (mark string, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT (SELECT coalesce(max(version), 0) FROM app) || '/' ||
			(SELECT coalesce(max(version), 0) FROM tenant WHERE status = 'deleting')`).Scan(&mark)
	})
	return mark, err
}

// ReconcileBindings brings bindings in line with what tenants and manifests ask for, and returns how many it requested
// or retired or marked ready: it requests the bindings of services added to an app, retires those of a tenant being
// deleted that are not retiring (a replica from before linked services retires only "main"), and marks ready those
// of services that need no confirmation from the app (autoReadyBindings), and those of services whose manifest says
// nothing about it that the app has not confirmed for longer than the grace period (legacyReadyBindings).
func (s *Store) ReconcileBindings(ctx context.Context) (int, error) {
	type missing struct {
		tenant uuid.UUID
		app    string
	}
	var lacking []missing
	var orphans []uuid.UUID
	type unconfirmed struct {
		tenant       uuid.UUID
		app, service string
	}
	var waiting, assumed []unconfirmed
	grace := s.readyGrace
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		// a deletion an older replica began has no record of who deletes: what the manifest says now is written
		if err := recordDeleteBy(ctx, tx); err != nil {
			return err
		}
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
		rows, err = tx.Query(ctx, `-- organisation by organisation (the inner LIMIT), not by reading every binding
			SELECT t.id FROM tenant t CROSS JOIN LATERAL (SELECT 1 FROM binding b WHERE b.tenant_id = t.id
				AND b.state NOT IN ('retiring', 'deleted') LIMIT 1) live
			WHERE t.status IN ('deleting', 'deleted') LIMIT 100`)
		if err != nil {
			return err
		}
		orphans, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, autoReadyBindings)
		if err != nil {
			return err
		}
		waiting, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (unconfirmed, error) {
			var u unconfirmed
			return u, r.Scan(&u.tenant, &u.app, &u.service)
		})
		if err != nil || grace <= 0 {
			return err
		}
		rows, err = tx.Query(ctx, legacyReadyBindings, grace.Seconds())
		if err != nil {
			return err
		}
		assumed, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (unconfirmed, error) {
			var u unconfirmed
			return u, r.Scan(&u.tenant, &u.app, &u.service)
		})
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
	for _, u := range waiting {
		done := false
		if err := s.tx(ctx, Scope{TenantID: u.tenant, Operator: true}, func(tx pgx.Tx) (err error) {
			done, err = markAutoReady(ctx, tx, u.tenant, u.app, u.service)
			return err
		}); err != nil {
			failed = append(failed, fmt.Errorf("marking %s of %s ready for tenant %s: %w", u.service, u.app, u.tenant, err))
			continue
		}
		if done {
			n++
		}
	}
	for _, u := range assumed {
		done := false
		if err := s.tx(ctx, Scope{TenantID: u.tenant, Operator: true}, func(tx pgx.Tx) (err error) {
			done, err = markLegacyReady(ctx, tx, u.tenant, u.app, u.service, grace)
			return err
		}); err != nil {
			failed = append(failed, fmt.Errorf("assuming %s of %s ready for tenant %s: %w", u.service, u.app, u.tenant, err))
			continue
		}
		if done {
			n++
		}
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
