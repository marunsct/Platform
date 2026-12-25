// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

const appCols = `id, slug, name, client_id, manifest, status, version`

func scanApp(row pgx.Row) (App, error) {
	var a App
	var raw []byte
	if err := row.Scan(&a.ID, &a.Slug, &a.Name, &a.ClientID, &raw, &a.Status, &a.Version); err != nil {
		return a, mapErr(err)
	}
	return a, json.Unmarshal(raw, &a.Manifest)
}

// ApplyApp registers an app or updates it from its manifest (RL-1). Applying the same manifest twice changes
// nothing; roles created or edited in Matura are never overwritten (RL-10, see syncManifestRoles).
func (s *Store) ApplyApp(ctx context.Context, sc Scope, m Manifest) (App, bool, error) {
	res, err := s.ApplyManifest(ctx, sc, m, false)
	return res.App, res.Changed, err
}

// errDryRun rolls back an apply that was only asked what it would do.
var errDryRun = errors.New("dry run")

// ApplyManifest is ApplyApp, saying what changed. A dry run does everything an apply does, every check included,
// in a transaction it then rolls back: the result is what an apply would answer now, and nothing is stored.
func (s *Store) ApplyManifest(ctx context.Context, sc Scope, m Manifest, dryRun bool) (ApplyResult, error) {
	if err := m.Normalize(); err != nil {
		return ApplyResult{}, err
	}
	var out ApplyResult
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		out = ApplyResult{DryRun: dryRun, Changes: []ManifestChange{}, Roles: []RoleChange{}}
		cur, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1 FOR UPDATE`, m.Slug))
		if err != nil && err != ErrNotFound {
			return err
		}
		out.Created = err == ErrNotFound
		var before []Role
		if !out.Created {
			if sameManifest(cur.Manifest, m) {
				out.App = cur
				return nil
			}
			if before, err = listRoles(ctx, tx, cur.ID); err != nil {
				return err
			}
		}
		out.Changed = true
		var old *Manifest
		if !out.Created {
			old = &cur.Manifest
		}
		if err := refuseNewGateway(old, m); err != nil {
			return err
		}
		if out.Changes, err = manifestChanges(old, m); err != nil {
			return err
		}
		// what a person approved was the map as it was: a changed map is approved again (ADR 0012 §3.8)
		if !out.Created {
			if err := dropApprovalsOnChange(ctx, tx, cur.ID, dataMapChanges(old, m)); err != nil {
				return err
			}
			// an organisation being deleted is told in its own log when the map its deletion is weighed by changes
			// (review H4); the deletion itself waits for a person's approval of the new map, or an override
			if err := auditMapChangeDuringDeletions(ctx, tx, cur.ID, m.Slug, dataMapChanges(old, m)); err != nil {
				return err
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		body, _ := json.Marshal(m)
		id := cur.ID
		if id == uuid.Nil {
			id = ids.New()
		}
		out.App, err = scanApp(tx.QueryRow(ctx, `INSERT INTO app (id, slug, name, client_id, manifest, status, version)
			VALUES ($1, $2, $3, $4, $5, 'active', $6)
			ON CONFLICT (slug) DO UPDATE SET name = EXCLUDED.name, client_id = EXCLUDED.client_id,
				manifest = EXCLUDED.manifest, version = EXCLUDED.version, updated_at = now()
			RETURNING `+appCols, id, m.Slug, m.Name, m.ClientID, body, v))
		if err != nil {
			return err
		}
		if err := emptyRemovedRoles(ctx, tx, out.App, m, v); err != nil {
			return err
		}
		if err := syncManifestRoles(ctx, tx, out.App, m, v); err != nil {
			return err
		}
		if len(m.Services) > 0 {
			if err := checkBindingPlans(ctx, tx, out.App); err != nil {
				return err
			}
		}
		after, err := listRoles(ctx, tx, out.App.ID)
		if err != nil {
			return err
		}
		out.Roles = roleChanges(before, after, m.Roles)
		// a change of a data map changes what Matura deletes or checks: the installation's log keeps it (ADR 0012)
		for _, c := range dataMapChanges(old, m) {
			if err := audit(ctx, tx, uuid.Nil, "app.data_map.changed", "apps/"+m.Slug, map[string]any{
				"app": m.Slug, "service": c.Service, "action": c.Action, "old_hash": c.OldHash, "new_hash": c.NewHash,
				"old_by": c.OldBy, "new_by": c.NewBy, "tables_added": c.TablesAdded, "tables_removed": c.TablesRemoved,
			}); err != nil {
				return err
			}
		}
		if err := emit(ctx, tx, v, uuid.Nil, "app.manifest.updated", "apps/"+m.Slug, out.App); err != nil {
			return err
		}
		if dryRun {
			return errDryRun
		}
		return nil
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	if err != nil {
		return ApplyResult{}, err
	}
	out.Warnings = m.Warnings()
	return out, nil
}

// emptyRemovedRoles takes the roles the manifest no longer has out of organisations' role collections, before
// syncManifestRoles deletes them (or refuses to). That writes to the organisations' audit chains, which come before the
// installation's; syncManifestRoles writes to the installation's as it goes.
func emptyRemovedRoles(ctx context.Context, tx pgx.Tx, app App, m Manifest, v int64) error {
	// held until the end, so that no collection takes one of them up again meanwhile
	if _, err := tx.Exec(ctx, `SELECT 1 FROM app_role WHERE app_id = $1 ORDER BY name FOR UPDATE`, app.ID); err != nil {
		return err
	}
	roles, err := listRoles(ctx, tx, app.ID)
	if err != nil {
		return err
	}
	for _, r := range roles {
		if r.Origin != "manifest" || r.Edited || slices.ContainsFunc(m.Roles, func(d RoleDef) bool { return d.Name == r.Name }) {
			continue
		}
		if err := removeRoleFromCollections(ctx, tx, app, r.Name, v); err != nil {
			return err
		}
	}
	return nil
}

// PublicApp is an app as people who are not operators see it: its client id is empty and its manifest the public part.
type PublicApp struct {
	App
	Manifest PublicManifest `json:"manifest"` // in place of App's
	// Used says that an organisation of the person's has the app, or had it and turned it off. An app that is not used
	// is listed for them to enable: its manifest holds the names alone.
	Used bool `json:"-"`
}

// ListAppsFor lists the apps that the organisations the user is an active member of have enabled or turned off, or,
// when tenant is not nil, that one alone (an agent's token is for one organisation). Owners and admins, who enable
// apps, get every other active app too, by name; not with a tenant, because an agent enables none.
func (s *Store) ListAppsFor(ctx context.Context, userID uuid.UUID, tenant *uuid.UUID) ([]PublicApp, error) {
	var out []PublicApp
	// operator scope: which apps an organisation has is readable in its own scope only, and this asks for several
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+appCols+`, used FROM (SELECT app.*, EXISTS (
				SELECT 1 FROM tenant_app ta JOIN membership m ON m.tenant_id = ta.tenant_id
				WHERE ta.app_id = app.id AND m.user_id = $1 AND m.status = 'active'
					AND ($2::uuid IS NULL OR m.tenant_id = $2)) AS used FROM app WHERE status = 'active') a
			WHERE used OR ($2::uuid IS NULL AND EXISTS (SELECT 1 FROM membership m WHERE m.user_id = $1
				AND m.status = 'active' AND m.tenant_role IN ('owner', 'admin')))
			ORDER BY slug`, userID, tenant)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PublicApp, error) {
			var used bool
			a, err := scanApp(rowAnd{r, []any{&used}})
			p := PublicApp{App: a, Manifest: PublicManifest{Slug: a.Slug, Name: a.Name}, Used: used}
			if used {
				p.Manifest = a.Manifest.Public()
			}
			p.App.Manifest, p.ClientID = Manifest{}, ""
			return p, err
		})
		return err
	})
	return out, err
}

// ListApps lists every active app with its whole manifest, for operators and maturad itself (ListAppsFor for anyone
// else).
func (s *Store) ListApps(ctx context.Context) ([]App, error) {
	var out []App
	err := s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+appCols+` FROM app WHERE status = 'active' ORDER BY slug`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (App, error) { return scanApp(r) })
		return err
	})
	return out, err
}

func getAppBySlug(ctx context.Context, tx pgx.Tx, slug string) (App, error) {
	return scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE slug = $1 AND status = 'active'`, slug))
}

func (s *Store) GetApp(ctx context.Context, slug string) (App, error) {
	var out App
	err := s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		var err error
		out, err = getAppBySlug(ctx, tx, slug)
		return err
	})
	return out, err
}

// placementCols reads a binding as a placement; the placement API is about the service "main" (§7.9).
const placementCols = `id, tenant_id, app_id, mode, manager, instance_id, database_name, schema_name,
	location_label, state, error, version, dedicated`

func scanPlacement(row pgx.Row) (Placement, error) {
	var p Placement
	err := row.Scan(&p.ID, &p.TenantID, &p.AppID, &p.Mode, &p.Manager, &p.DBServerID, &p.DatabaseName, &p.SchemaName,
		&p.LocationLabel, &p.State, &p.Error, &p.Version, &p.Dedicated)
	return p, mapErr(err)
}

// EnableApp turns an app on for a tenant and requests a binding for each of its services, which records where the
// tenant's data will live (state "requested"; the provisioner creates what Matura manages).
func (s *Store) EnableApp(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug string) (TenantApp, error) {
	return s.EnableAppFor(ctx, sc, tenantID, appSlug, "")
}

// EnableAppFor is EnableApp with a choice of who gets the app's default role (defaultrole.go), in the same
// transaction; "" leaves an earlier choice as it is.
func (s *Store) EnableAppFor(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug, choice string) (TenantApp, error) {
	if err := checkDefaultRoleChoice(choice); err != nil {
		return TenantApp{}, err
	}
	var out TenantApp
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		var note map[string]any
		if choice != "" {
			note = map[string]any{"default_role": choice}
			if err := lockForDefaultRole(ctx, tx, tenantID, app.ID); err != nil {
				return err
			}
		}
		t, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1`, tenantID))
		if err != nil {
			return err
		}
		if err := checkAppAllowed(ctx, tx, tenantID, app.Slug); err != nil {
			return err
		}
		// SCIM groups mapped to the app's roles, and the holders of role collections that name them (collections.go),
		// get them now, under the lock membership changes take (taken first, as they do)
		var mapped, collected bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM scim_group_mapping WHERE tenant_id = $1
			AND app_id = $2), EXISTS (SELECT 1 FROM role_collection_item WHERE tenant_id = $1 AND app_id = $2)`,
			tenantID, app.ID).Scan(&mapped, &collected); err != nil {
			return err
		}
		if mapped || collected {
			if err := lockTenant(ctx, tx, tenantID); err != nil {
				return err
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO tenant_app (tenant_id, app_id, status, version)
			VALUES ($1, $2, 'enabled', $3)
			ON CONFLICT (tenant_id, app_id) DO UPDATE SET status = 'enabled', version = EXCLUDED.version,
				updated_at = now()
			RETURNING tenant_id, app_id, status, version`, tenantID, app.ID, v).
			Scan(&out.TenantID, &out.AppID, &out.Status, &out.Version); err != nil {
			return mapErr(err)
		}
		out.AppSlug = app.Slug
		subject := "tenants/" + tenantID.String() + "/apps/" + app.Slug
		if err := emitNoted(ctx, tx, v, tenantID, "tenant_app.enabled", subject, out, note); err != nil {
			return err
		}
		main, _, err := ensureBindings(ctx, tx, t, app, true)
		if err != nil {
			return err
		}
		if main != nil {
			p := main.Placement()
			out.Placement = &p
		}
		if choice == DefaultRoleOff { // before the collections give it for the app being on again
			if err := takeDefaultRole(ctx, tx, tenantID, app); err != nil {
				return err
			}
		}
		if mapped {
			if err := reconcileEnabledApp(ctx, tx, tenantID, app.ID); err != nil {
				return err
			}
		}
		if collected {
			if err := reconcileCollectionsOfApp(ctx, tx, tenantID, app.ID); err != nil {
				return err
			}
		}
		if choice == DefaultRoleNewMembers || choice == DefaultRoleAllMembers {
			out.DefaultRole, err = giveDefaultRole(ctx, tx, tenantID, app, choice)
		}
		return err
	})
	return out, err
}

func (s *Store) DisableApp(ctx context.Context, sc Scope, tenantID uuid.UUID, appSlug string) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE tenant_app SET status = 'disabled', version = $3, updated_at = now()
			WHERE tenant_id = $1 AND app_id = $2 AND status = 'enabled'`, tenantID, app.ID, v)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		// the placement and its data stay: disabling is reversible, deleting the tenant removes data (TN-5)
		return emit(ctx, tx, v, tenantID, "tenant_app.disabled", "tenants/"+tenantID.String()+"/apps/"+app.Slug,
			map[string]any{"tenant_id": tenantID, "app_id": app.ID, "app": app.Slug, "version": v})
	})
}

func (s *Store) ListTenantApps(ctx context.Context, sc Scope, tenantID uuid.UUID) ([]TenantApp, error) {
	var out []TenantApp
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT ta.tenant_id, ta.app_id, a.slug, ta.status, ta.version,
				p.id, p.tenant_id, p.app_id, p.mode, p.manager, p.location_label, p.state, p.version, p.dedicated,
				(SELECT count(*) FROM role_grant g WHERE g.tenant_id = ta.tenant_id AND g.app_id = ta.app_id
					AND g.status = 'active')
			FROM tenant_app ta JOIN app a ON a.id = ta.app_id
			LEFT JOIN binding p ON p.tenant_id = ta.tenant_id AND p.app_id = ta.app_id AND p.service = 'main'
			WHERE ta.tenant_id = $1 ORDER BY a.slug`, tenantID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantApp, error) {
			var ta TenantApp
			var p struct {
				ID, TenantID, AppID  *uuid.UUID
				Mode, Manager, State *string
				Label                *string
				Version              *int64
				Dedicated            *bool
			}
			if err := r.Scan(&ta.TenantID, &ta.AppID, &ta.AppSlug, &ta.Status, &ta.Version,
				&p.ID, &p.TenantID, &p.AppID, &p.Mode, &p.Manager, &p.Label, &p.State, &p.Version, &p.Dedicated,
				&ta.RolesGranted); err != nil {
				return ta, err
			}
			if p.ID != nil {
				ta.Placement = &Placement{ID: *p.ID, TenantID: *p.TenantID, AppID: *p.AppID, Mode: *p.Mode,
					Manager: *p.Manager, LocationLabel: p.Label, State: *p.State, Version: *p.Version, Dedicated: *p.Dedicated}
			}
			return ta, nil
		})
		if err != nil {
			return err
		}
		return everyoneRoles(ctx, tx, tenantID, out)
	})
	return out, err
}

// rawManifest scans a jsonb manifest column into a Manifest.
type rawManifest struct{ m *Manifest }

func (r rawManifest) Scan(src any) error {
	switch v := src.(type) {
	case []byte:
		return json.Unmarshal(v, r.m)
	case string:
		return json.Unmarshal([]byte(v), r.m)
	}
	return invalid("manifest column has an unexpected type")
}
