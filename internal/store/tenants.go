// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

const tenantCols = `id, slug, name, kind, status, plan, data_mode_default, status_reason, purge_after, support_access, awaiting_owner, version, created_at, updated_at`

// tenantColsOf is tenantCols qualified with a table alias, for joins.
func tenantColsOf(alias string) string {
	cols := strings.Split(tenantCols, ", ")
	for i, c := range cols {
		cols[i] = alias + "." + c
	}
	return strings.Join(cols, ", ")
}

func tenantDest(t *Tenant) []any {
	return []any{&t.ID, &t.Slug, &t.Name, &t.Kind, &t.Status, &t.Plan, &t.DataModeDefault, &t.StatusReason,
		&t.PurgeAfter, &t.SupportAccess, &t.AwaitingOwner, &t.Version, &t.CreatedAt, &t.UpdatedAt}
}

func scanTenant(row pgx.Row) (Tenant, error) {
	var t Tenant
	err := row.Scan(tenantDest(&t)...)
	return t, mapErr(err)
}

const workspaceCols = `id, tenant_id, name, status, is_default, version, updated_at`

func scanWorkspace(row pgx.Row) (Workspace, error) {
	var w Workspace
	err := row.Scan(&w.ID, &w.TenantID, &w.Name, &w.Status, &w.IsDefault, &w.Version, &w.UpdatedAt)
	return w, mapErr(err)
}

type NewTenant struct {
	Slug string
	Name string
	Kind string // company (default), shared or personal
	Plan string
}

// SetSelfServiceTenants sets the plan of an organisation that someone who is not an operator creates
// (MATURA_DEFAULT_PLAN; empty: none) and how many organisations one account may own (MATURA_MAX_TENANTS_PER_USER;
// 0: any number). Call it before the store is used. Neither holds for operators.
func (s *Store) SetSelfServiceTenants(defaultPlan string, maxPerUser int) {
	s.defaultPlan, s.maxTenantsPerUser = defaultPlan, maxPerUser
}

// CheckDefaultPlan is the start-up check of the default plan: it must exist.
func (s *Store) CheckDefaultPlan(ctx context.Context) error {
	if s.defaultPlan == "" {
		return nil
	}
	return s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		if err := planExists(ctx, tx, s.defaultPlan); err != nil {
			return fmt.Errorf("%w: unset the setting, start maturad, create the plan (PUT /admin/v1/plans/{id}), then "+
				"set it again", err)
		}
		return nil
	})
}

// ownerLockClass is the first key of the advisory lock that serialises one account's creating of organisations.
const ownerLockClass = 7351096

// checkOwnedTenants refuses another organisation to an account that owns as many as one may: active owner memberships
// in organisations that are not deleted, however they came about. It holds a lock on the account until tx ends, so that
// requests that race are counted one after another. tx acts as that user, whose own memberships row-level security
// shows.
func checkOwnedTenants(ctx context.Context, tx pgx.Tx, userID uuid.UUID, max int) error {
	if max <= 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, ownerLockClass,
		userID.String()); err != nil {
		return err
	}
	var owned int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM membership m JOIN tenant t ON t.id = m.tenant_id
		WHERE m.user_id = $1 AND m.tenant_role = 'owner' AND m.status = 'active' AND t.status <> 'deleted'`,
		userID).Scan(&owned); err != nil {
		return err
	}
	if owned >= max {
		return &LimitError{Limit: "max_tenants", Max: &max, Used: owned,
			Msg: fmt.Sprintf("one account may own %d organisations here and yours owns %d; delete one, or ask the "+
				"installation's operators", max, owned)}
	}
	return nil
}

// maxNameLength is how many characters the name of an organisation or a workspace may have (migration 0096 holds the
// database to it).
const maxNameLength = 120

// checkName checks the name of an organisation or a workspace.
func checkName(name string) error {
	if strings.TrimSpace(name) == "" {
		return invalid("name is required")
	}
	if utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return invalid("name must be at most %d characters, without line breaks or other control characters",
			maxNameLength)
	}
	return nil
}

// CreateTenant creates the tenant, its default workspace and the owners' memberships in one transaction. For a scope
// that is not an operator's, the owner may own only so many organisations, and one created without a plan gets the
// installation's default plan (SetSelfServiceTenants).
func (s *Store) CreateTenant(ctx context.Context, sc Scope, in NewTenant, ownerID uuid.UUID,
	coOwners ...uuid.UUID) (Tenant, error) {
	if err := in.check(); err != nil {
		return Tenant{}, err
	}
	if !sc.Operator && in.Plan == "" {
		in.Plan = s.defaultPlan
	}
	var out Tenant
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		if !sc.Operator {
			if err := checkOwnedTenants(ctx, tx, ownerID, s.maxTenantsPerUser); err != nil {
				return err
			}
		}
		var err error
		if out, err = createTenant(ctx, tx, in, false); err != nil {
			return err
		}
		for _, owner := range append([]uuid.UUID{ownerID}, coOwners...) {
			if _, err := addMember(ctx, tx, out.ID, owner, "owner", false); err != nil {
				return err
			}
		}
		if ownerID == sc.UserID { // an organisation of their own, like anyone's
			return nil
		}
		return auditOperator(ctx, tx, sc, out.ID, "tenant.created", createdByOperator(out))
	})
	return out, err
}

func createdByOperator(t Tenant) map[string]any {
	return map[string]any{"slug": t.Slug, "name": t.Name, "kind": t.Kind, "plan": t.Plan}
}

// check validates a new tenant and fills in its defaults.
func (in *NewTenant) check() error {
	if !ids.ValidSlug(in.Slug) {
		return invalid("slug %q must be 3-40 lower-case letters, digits or inner hyphens, and not reserved", in.Slug)
	}
	if err := checkName(in.Name); err != nil {
		return err
	}
	if in.Kind == "" {
		in.Kind = "company"
	}
	return nil
}

// createTenant writes a checked tenant and its default workspace, and leaves tx in the new tenant's scope. Every
// tenant is created here, and follows access only through roles from the start (access_v2_at, accessupgrade.go): the
// one-time change, its audit record and its mail are for tenants made before that rule.
func createTenant(ctx context.Context, tx pgx.Tx, in NewTenant, awaitingOwner bool) (Tenant, error) {
	id := ids.New()
	if err := setTenant(ctx, tx, id); err != nil {
		return Tenant{}, err
	}
	mode := "shared"
	if in.Plan != "" {
		if err := tx.QueryRow(ctx, `SELECT coalesce(data_mode_required, data_mode_default) FROM plan WHERE id = $1`,
			in.Plan).Scan(&mode); err != nil {
			if mapErr(err) == ErrNotFound {
				return Tenant{}, invalid("plan %q does not exist", in.Plan)
			}
			return Tenant{}, err
		}
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return Tenant{}, err
	}
	out, err := scanTenant(tx.QueryRow(ctx, `INSERT INTO tenant (id, slug, name, kind, status, plan,
		data_mode_default, version, awaiting_owner, access_v2_at)
		VALUES ($1, $2, $3, $4, 'active', $5, $6, $7, $8, now())
		RETURNING `+tenantCols,
		id, in.Slug, in.Name, in.Kind, nullable(in.Plan), mode, v, awaitingOwner))
	if err != nil {
		return out, err
	}
	if err := emit(ctx, tx, v, id, "tenant.created", "tenants/"+id.String(), out.Contract()); err != nil {
		return out, err
	}
	_, err = createWorkspace(ctx, tx, id, "Default", true)
	return out, err
}

// TenantListQuery is a page of the tenants a scope sees; Only, when set, is the one tenant to list (an agent's).
type TenantListQuery struct {
	Page
	Only uuid.UUID
}

// ListTenants returns what row-level security lets the scope see, by slug, a page at a time: the user's tenants, or
// all for operators. next is "" on the last page.
func (s *Store) ListTenants(ctx context.Context, sc Scope, q TenantListQuery) (out []Tenant, next string, err error) {
	after, err := q.after("tenants", "s")
	if err != nil {
		return nil, "", err
	}
	var only any
	if q.Only != uuid.Nil {
		only = q.Only
	}
	err = s.tx(ctx, sc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+tenantCols+` FROM tenant WHERE status <> 'deleted'
				AND ($1::uuid IS NULL OR id = $1) AND ($2 OR slug > $3)
			ORDER BY slug LIMIT $4`, only, after == nil, keyAt(after, 0), q.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Tenant, error) { return scanTenant(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, q.Page, "tenants", func(t Tenant) []string { return []string{t.Slug} })
	return out, next, nil
}

func (s *Store) GetTenant(ctx context.Context, sc Scope, id uuid.UUID) (Tenant, error) {
	var out Tenant
	err := s.tx(ctx, sc.InTenant(id), func(tx pgx.Tx) error {
		var err error
		out, err = scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1`, id))
		return err
	})
	return out, err
}

type TenantPatch struct {
	Name          *string
	Plan          *string // operators only; the API layer checks
	SupportAccess *string // approval, allowed or off; owners and operators
}

// UpdateTenant applies a patch. ifVersion, when non-zero, must equal the stored version (If-Match). Status changes
// go through ChangeTenantStatus.
func (s *Store) UpdateTenant(ctx context.Context, sc Scope, id uuid.UUID, p TenantPatch, ifVersion int64) (Tenant, error) {
	var out Tenant
	err := s.tx(ctx, sc.InTenant(id), func(tx pgx.Tx) error {
		cur, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if ifVersion != 0 && ifVersion != cur.Version {
			return ErrVersion
		}
		// a name from before the bounds may be sent back unchanged, with the rest of a form
		if p.Name != nil && *p.Name != cur.Name {
			if err := checkName(*p.Name); err != nil {
				return err
			}
		}
		if p.SupportAccess != nil && !supportPolicies[*p.SupportAccess] {
			return invalid("support_access can be approval, allowed or off")
		}
		if p.Plan != nil && *p.Plan != "" {
			if err := planExists(ctx, tx, *p.Plan); err != nil {
				return err
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanTenant(tx.QueryRow(ctx, `UPDATE tenant SET name = coalesce($2, name),
			plan = CASE WHEN $3::boolean THEN nullif($4, '') ELSE plan END,
			support_access = coalesce($5, support_access), version = $6, updated_at = now()
			WHERE id = $1 RETURNING `+tenantCols,
			id, p.Name, p.Plan != nil, p.Plan, p.SupportAccess, v))
		if err != nil {
			return err
		}
		if err := emit(ctx, tx, v, id, "tenant.updated", "tenants/"+id.String(), out.Contract()); err != nil {
			return err
		}
		if p.SupportAccess != nil {
			if err := endDisallowedSupport(ctx, tx, id, sc.UserID, *p.SupportAccess); err != nil {
				return err
			}
		}
		if p.Name == nil {
			return nil
		}
		return auditOperator(ctx, tx, sc, id, "tenant.renamed", map[string]any{"name": out.Name})
	})
	return out, err
}

func createWorkspace(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, name string, isDefault bool) (Workspace, error) {
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return Workspace{}, err
	}
	id := ids.New()
	w, err := scanWorkspace(tx.QueryRow(ctx, `INSERT INTO workspace (id, tenant_id, name, status, is_default, version)
		VALUES ($1, $2, $3, 'active', $4, $5) RETURNING `+workspaceCols, id, tenantID, name, isDefault, v))
	if err != nil {
		return w, err
	}
	return w, emit(ctx, tx, v, tenantID, "workspace.created", "tenants/"+tenantID.String()+"/workspaces/"+id.String(), w)
}

func (s *Store) CreateWorkspace(ctx context.Context, sc Scope, tenantID uuid.UUID, name string) (Workspace, error) {
	if err := checkName(name); err != nil {
		return Workspace{}, err
	}
	var out Workspace
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := checkWorkspaceLimit(ctx, tx, tenantID); err != nil {
			return err
		}
		var err error
		out, err = createWorkspace(ctx, tx, tenantID, name, false)
		return err
	})
	return out, err
}

// ListWorkspaces lists the tenant's workspaces that are not deleted, the default first and then by name, a page at a
// time; next is "" on the last page.
func (s *Store) ListWorkspaces(ctx context.Context, sc Scope, tenantID uuid.UUID, p Page) (out []Workspace, next string, err error) {
	after, err := p.after("workspaces", "bsu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+workspaceCols+` FROM workspace WHERE tenant_id = $1 AND status <> 'deleted'
				AND ($2 OR (NOT is_default, name, id) > ($3::boolean, $4, $5::uuid))
			ORDER BY NOT is_default, name, id LIMIT $6`, tenantID, after == nil, keyAt(after, 0) == "true",
			keyAt(after, 1), uuidOr(keyAt(after, 2)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Workspace, error) { return scanWorkspace(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "workspaces", func(w Workspace) []string {
		return []string{strconv.FormatBool(!w.IsDefault), w.Name, w.ID.String()}
	})
	return out, next, nil
}

// GetWorkspace is one of the workspaces ListWorkspaces lists.
func (s *Store) GetWorkspace(ctx context.Context, sc Scope, tenantID, id uuid.UUID) (Workspace, error) {
	var out Workspace
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspace
			WHERE tenant_id = $1 AND id = $2 AND status <> 'deleted'`, tenantID, id))
		return err
	})
	return out, err
}

type WorkspacePatch struct {
	Name      *string
	Status    *string // active or archived
	IfVersion int64   // when non-zero, must equal the stored version (If-Match)
}

func (s *Store) UpdateWorkspace(ctx context.Context, sc Scope, tenantID, id uuid.UUID, p WorkspacePatch) (Workspace, error) {
	var out Workspace
	reactivating := p.Status != nil && *p.Status == "active"
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if reactivating { // the collections' grants in it are reconciled below; the tenant's lock comes first
			if err := lockForCollections(ctx, tx, tenantID); err != nil {
				return err
			}
		}
		cur, err := scanWorkspace(tx.QueryRow(ctx, `SELECT `+workspaceCols+` FROM workspace
			WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, id))
		if err != nil {
			return err
		}
		if p.IfVersion != 0 && p.IfVersion != cur.Version {
			return ErrVersion
		}
		typ := "workspace.updated"
		if p.Status != nil {
			switch {
			case *p.Status != "active" && *p.Status != "archived":
				return invalid("status can be active or archived")
			case *p.Status == "archived" && cur.IsDefault:
				return invalid("the default workspace cannot be archived")
			case *p.Status == "archived":
				typ = "workspace.archived"
			}
		}
		if p.Name != nil && *p.Name != cur.Name {
			if err := checkName(*p.Name); err != nil {
				return err
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanWorkspace(tx.QueryRow(ctx, `UPDATE workspace SET name = coalesce($3, name),
			status = coalesce($4, status), version = $5, updated_at = now() WHERE tenant_id = $1 AND id = $2
			RETURNING `+workspaceCols, tenantID, id, p.Name, p.Status, v))
		if err != nil {
			return err
		}
		if err := emit(ctx, tx, v, tenantID, typ, "tenants/"+tenantID.String()+"/workspaces/"+id.String(), out); err != nil {
			return err
		}
		if reactivating && cur.Status != "active" { // the roles collections name in it, which waited for it
			return reconcileCollectionsOfWorkspace(ctx, tx, tenantID, id)
		}
		return nil
	})
	return out, err
}

// TenantBySlug finds a tenant that is not deleted by its slug (operator scope).
func (s *Store) TenantBySlug(ctx context.Context, slug string) (Tenant, error) {
	var out Tenant
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var err error
		out, err = scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE slug = $1 AND status <> 'deleted'`, slug))
		return mapErr(err)
	})
	return out, err
}
