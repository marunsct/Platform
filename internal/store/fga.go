// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Fine-grained permissions (TS11): bookkeeping for the OpenFGA store, and the facts and changes internal/access
// writes to it. Everything here is installation-wide and runs with operator scope.

// FGAState is the installation's OpenFGA store, base model and sync cursor.
type FGAState struct {
	StoreID     string
	BaseModelID string
	BaseHash    string
	Cursor      *int64 // nil: write every current fact again
	SyncedAt    *time.Time
	Skipped     int64 // changes the sync gave up on (SkipFGAChange)
	SweepDue    bool  // a pass over the store for deleted tenants' tuples is due (RequestFGASweep)
}

func (s *Store) FGAState(ctx context.Context) (FGAState, error) {
	var out FGAState
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(store_id, ''), coalesce(base_model_id, ''), coalesce(base_hash, ''),
			cursor, synced_at, skipped, coalesce(sweep_due <= now(), false) FROM fga_state`).Scan(&out.StoreID, &out.BaseModelID, &out.BaseHash, &out.Cursor,
			&out.SyncedAt, &out.Skipped, &out.SweepDue)
	})
	return out, err
}

// SetFGAStore records the store; a store other than the one recorded starts over: no models, no cursor.
func (s *Store) SetFGAStore(ctx context.Context, storeID string) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var cur *string
		if err := tx.QueryRow(ctx, `SELECT store_id FROM fga_state FOR UPDATE`).Scan(&cur); err != nil {
			return err
		}
		if cur != nil && *cur == storeID {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM fga_app_model`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE fga_state SET store_id = $1, base_model_id = NULL, base_hash = NULL,
			cursor = NULL, synced_at = NULL, sweep_due = NULL, swept_at = NULL`, storeID)
		return err
	})
}

// ForgetFGAModels drops the recorded model ids (OpenFGA lost them); the store id and cursor stay.
func (s *Store) ForgetFGAModels(ctx context.Context) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM fga_app_model`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE fga_state SET base_model_id = NULL, base_hash = NULL`)
		return err
	})
}

func (s *Store) SetFGABaseModel(ctx context.Context, id, hash string) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE fga_state SET base_model_id = $1, base_hash = $2`, id, hash)
		return err
	})
}

// SetFGACursor records how far the sync has applied the outbox; nil makes the next round write everything again.
func (s *Store) SetFGACursor(ctx context.Context, cursor *int64) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE fga_state SET cursor = $1, synced_at = now()`, cursor)
		return err
	})
}

// AdvanceFGACursor moves the cursor after changes were applied. A cursor cleared meanwhile stays cleared, so that a
// full sync asked for while a round ran (`maturad reconcile`) is not lost.
func (s *Store) AdvanceFGACursor(ctx context.Context, cursor int64) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE fga_state SET cursor = $1, synced_at = now() WHERE cursor IS NOT NULL`, cursor)
		return err
	})
}

// SkipFGAChange moves the sync's cursor past a change it cannot apply, counts it and records it in the installation's
// audit log. Nothing applies the change afterwards; a full sync (a cleared cursor) mirrors what is then true.
func (s *Store) SkipFGAChange(ctx context.Context, c Change, cause error) error {
	reason := storable(cause.Error(), 500)
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE fga_state SET cursor = $1, synced_at = now(), skipped = skipped + 1
			WHERE cursor < $1`, c.Seq)
		if err != nil || tag.RowsAffected() == 0 { // passed already
			return err
		}
		detail := map[string]any{"seq": c.Seq, "change": c.ID, "type": c.Type, "subject": c.Subject, "error": reason}
		if c.TenantID != nil {
			detail["tenant_id"] = *c.TenantID
		}
		return audit(ctx, tx, uuid.Nil, "fga.change_skipped", "fga/changes/"+strconv.FormatInt(c.Seq, 10), detail)
	})
}

// FGAAppModel returns the OpenFGA model id written for the app's model with this hash ("" when none).
func (s *Store) FGAAppModel(ctx context.Context, appID uuid.UUID, hash string) (string, error) {
	var id string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT model_id FROM fga_app_model WHERE app_id = $1 AND model_hash = $2`,
			appID, hash).Scan(&id)
		if err == pgx.ErrNoRows {
			return nil
		}
		return err
	})
	return id, err
}

func (s *Store) SetFGAAppModel(ctx context.Context, appID uuid.UUID, hash, modelID string) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO fga_app_model (app_id, model_hash, model_id) VALUES ($1, $2, $3)
			ON CONFLICT (app_id) DO UPDATE SET model_hash = EXCLUDED.model_hash, model_id = EXCLUDED.model_id,
				written_at = now()`, appID, hash, modelID)
		return err
	})
}

// AppTenantStatus says whether the tenant enabled the app and, if so, the tenant's status. A tenant that did not
// enable the app (or does not exist) is ErrNotFound, so apps cannot probe other tenants.
func (s *Store) AppTenantStatus(ctx context.Context, app App, tenantID uuid.UUID) (string, error) {
	var status string
	err := s.tx(ctx, Scope{TenantID: tenantID, Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT t.status FROM tenant_app ta JOIN tenant t ON t.id = ta.tenant_id
			WHERE ta.tenant_id = $1 AND ta.app_id = $2 AND ta.status = 'enabled'`, tenantID, app.ID).Scan(&status))
	})
	return status, err
}

// OutboxAfter returns up to limit sequenced outbox rows after the cursor, of every tenant and app, in feed order.
// A cursor older than the feed keeps is ErrGone.
func (s *Store) OutboxAfter(ctx context.Context, after int64, limit int) ([]Change, error) {
	if _, err := s.Sequence(ctx); err != nil {
		return nil, err
	}
	var out []Change
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.seq, o.id, o.type, o.subject, o.tenant_id, o.version, o.created_at, o.payload
			FROM outbox o WHERE o.seq > $1 ORDER BY o.seq LIMIT $2`, after, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Change, error) {
			var c Change
			err := r.Scan(&c.Seq, &c.ID, &c.Type, &c.Subject, &c.TenantID, &c.Version, &c.Time, &c.Payload)
			return c, err
		})
		if err != nil {
			return err
		}
		return checkHorizon(ctx, tx, after)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// AccessFacts are facts maturad mirrors into OpenFGA.
type AccessFacts struct {
	Members    []Membership
	Workspaces []Workspace
	Grants     []Grant
	Groups     []SCIMGroupMember
}

// FactPos is where a page of facts ended; the zero value is the start. key is the place of the last fact in the order
// its table is read in, the tenant first.
type FactPos struct {
	table int
	key   factKey
}

type factKey [3]uuid.UUID

// FGAHead is the outbox position to go on from after a full sync. It is taken before the first page of facts is read,
// so replaying the outbox from it repeats at most changes already included, which writes ignore.
func (s *Store) FGAHead(ctx context.Context) (int64, error) {
	if _, err := s.Sequence(ctx); err != nil {
		return 0, err
	}
	var cursor int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error { return tx.QueryRow(ctx, feedHead).Scan(&cursor) })
	return cursor, err
}

// FGAFactsPage looks at up to limit records after the position, and returns the facts among them and the position to go on
// from; more is false at the end. With no tenant (uuid.Nil) it reads the current facts of every tenant that is not being deleted. With one it reads
// what that tenant's records say whatever its status, memberships and workspaces that have ended too: those of a deleted
// tenant end without a change of their own. Each page is a transaction of its own.
func (s *Store) FGAFactsPage(ctx context.Context, tenantID uuid.UUID, after FactPos, limit int) (out AccessFacts, next FactPos, more bool, err error) {
	next = after
	if tenantID != uuid.Nil {
		next.key[0] = tenantID
	}
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		if err := inKeyOrder(ctx, tx); err != nil {
			return err
		}
		page := factPage{ctx: ctx, tx: tx, tenant: tenantID != uuid.Nil, limit: limit}
		switch next.table {
		case 0:
			out.Members, err = readFacts(page, factQuery{columns: memberCols, table: "membership m",
				join: " JOIN app_user u ON u.id = m.user_id", key: []string{"m.tenant_id", "m.user_id"}, live: "m.status = 'active'"},
				&next, scanMember, func(m Membership) factKey { return factKey{m.TenantID, m.UserID} })
		case 1:
			out.Workspaces, err = readFacts(page, factQuery{columns: "w.id, w.tenant_id, w.name, w.status, w.is_default, w.version, w.updated_at",
				table: "workspace w", key: []string{"w.tenant_id", "w.id"}, live: "w.status <> 'deleted'"},
				&next, scanWorkspace, func(w Workspace) factKey { return factKey{w.TenantID, w.ID} })
		case 2:
			out.Grants, err = readFacts(page, activeGrants, &next, scanGrant, grantFactKey)
		case 3:
			out.Groups, err = readFacts(page, factQuery{columns: "m.tenant_id, m.group_id, m.user_id",
				table: "scim_group_member m", key: []string{"m.tenant_id", "m.group_id", "m.user_id"}, live: "true"},
				&next, func(r pgx.Row) (g SCIMGroupMember, err error) {
					err = r.Scan(&g.TenantID, &g.GroupID, &g.UserID)
					return g, err
				}, func(g SCIMGroupMember) factKey { return factKey{g.TenantID, g.GroupID, g.UserID} })
		}
		return err
	})
	if err != nil {
		return AccessFacts{}, after, false, err
	}
	return out, next, next.table <= 3, nil
}

// RoleGrantsPage is FGAFactsPage for the active grants of an app's role, in every tenant that is not being deleted (after
// a role is renamed).
func (s *Store) RoleGrantsPage(ctx context.Context, appID uuid.UUID, role string, after FactPos, limit int) (out []Grant, next FactPos, more bool, err error) {
	next = after
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		q := activeGrants
		q.where += " AND g.app_id = $5 AND g.role = $6"
		q.args = []any{appID, role}
		out, err = readFacts(factPage{ctx: ctx, tx: tx, limit: limit}, q, &next, scanGrant, grantFactKey)
		return err
	})
	if err != nil {
		return nil, after, false, err
	}
	return out, next, next.table == after.table, nil
}

// inKeyOrder has the later statements of tx, which read a table of every tenant page by page, follow an index that has
// the order they ask for. Left to choose, Postgres takes the operator's scope in a row-level security policy for a
// condition few rows meet, and reads and sorts the rest of the table for each page.
func inKeyOrder(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT set_config('enable_sort', 'off', true)`)
	return err
}

// factQuery reads the records of one table in the order of key, which an index of the table has.
type factQuery struct {
	columns, table string
	join           string   // what the columns need besides the table
	key            []string // the tenant's column first
	where          string   // holds for every record looked at; may use args, numbered after the limit and the key
	live           string   // the condition of a record that says a fact, in a tenant not being deleted
	args           []any
}

// activeGrants: the revoked ones are left out for a single tenant too, whose active grants an index lists.
var activeGrants = factQuery{columns: grantCols, table: "role_grant g", join: " JOIN app a ON a.id = g.app_id",
	key: []string{"g.tenant_id", "g.subject_id", "g.id"}, where: "g.status = 'active'", live: "true"}

func grantFactKey(g Grant) factKey { return factKey{g.TenantID, g.SubjectID, g.ID} }

type factPage struct {
	ctx    context.Context
	tx     pgx.Tx
	tenant bool // only the tenant the position names, and every record of it
	limit  int
}

// readFacts reads a page of q after pos, and moves pos to the last record looked at, or to the next table when there are
// no more. The page is cut from the one table before anything is joined to it: a page of records that say no fact is
// read and left behind too, and no page has to look for its end.
func readFacts[T any](p factPage, q factQuery, pos *FactPos, scan func(pgx.Row) (T, error), key func(T) factKey) ([]T, error) {
	args, marks := []any{p.limit}, []string{}
	for i := range q.key {
		args = append(args, pos.key[i])
		marks = append(marks, "$"+strconv.Itoa(len(args)))
	}
	order := strings.Join(q.key, ", ")
	where := `(` + order + `) > (` + strings.Join(marks, ", ") + `)`
	if q.where != "" {
		where += ` AND ` + q.where
	}
	live, join := "true", q.join
	if p.tenant {
		where += ` AND ` + q.key[0] + ` = $2`
	} else {
		live = q.live + ` AND t.status NOT IN ('deleting', 'deleted')`
		join += ` JOIN tenant t ON t.id = ` + q.key[0]
	}
	_, alias, _ := strings.Cut(q.table, " ")
	rows, err := p.tx.Query(p.ctx, `SELECT `+q.columns+`, `+live+` FROM (SELECT * FROM `+q.table+` WHERE `+where+
		` ORDER BY `+order+` LIMIT $1) `+alias+join+` ORDER BY `+order, append(args, q.args...)...)
	if err != nil {
		return nil, err
	}
	var out []T
	n := 0
	for rows.Next() {
		var is bool
		f, err := scan(rowAnd{rows, []any{&is}})
		if err != nil {
			rows.Close()
			return nil, err
		}
		n++
		pos.key = key(f)
		if is {
			out = append(out, f)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if n < p.limit {
		*pos = FactPos{table: pos.table + 1}
	}
	return out, nil
}

// CurrentFGAFacts returns those of the facts given that Matura's records hold now, in tenants not being deleted. A
// fact is told by what its tuple says: a member by tenant, person and role; a workspace by tenant and id; a grant by
// tenant, app, role, workspace and subject; a group member by all three ids.
func (s *Store) CurrentFGAFacts(ctx context.Context, f AccessFacts) (out AccessFacts, err error) {
	const live = ` JOIN tenant t ON t.id = k.tenant_id AND t.status NOT IN ('deleting', 'deleted')`
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if len(f.Members) > 0 {
			var tenants, users []uuid.UUID
			var roles []string
			for _, m := range f.Members {
				tenants, users, roles = append(tenants, m.TenantID), append(users, m.UserID), append(roles, m.TenantRole)
			}
			rows, err := tx.Query(ctx, `SELECT m.tenant_id, m.user_id, m.tenant_role
				FROM unnest($1::uuid[], $2::uuid[], $3::text[]) k (tenant_id, user_id, role)`+live+`
				JOIN membership m ON m.tenant_id = k.tenant_id AND m.user_id = k.user_id AND m.tenant_role = k.role
				WHERE m.status = 'active'`, tenants, users, roles)
			if err != nil {
				return err
			}
			if out.Members, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (m Membership, err error) {
				err = r.Scan(&m.TenantID, &m.UserID, &m.TenantRole)
				return m, err
			}); err != nil {
				return err
			}
		}
		if len(f.Workspaces) > 0 {
			var tenants, ids []uuid.UUID
			for _, w := range f.Workspaces {
				tenants, ids = append(tenants, w.TenantID), append(ids, w.ID)
			}
			rows, err := tx.Query(ctx, `SELECT w.tenant_id, w.id
				FROM unnest($1::uuid[], $2::uuid[]) k (tenant_id, id)`+live+`
				JOIN workspace w ON w.tenant_id = k.tenant_id AND w.id = k.id WHERE w.status <> 'deleted'`, tenants, ids)
			if err != nil {
				return err
			}
			if out.Workspaces, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (w Workspace, err error) {
				err = r.Scan(&w.TenantID, &w.ID)
				return w, err
			}); err != nil {
				return err
			}
		}
		if len(f.Grants) > 0 {
			var tenants, subjects []uuid.UUID
			var workspaces []*uuid.UUID
			var apps, kinds, roles []string
			for _, g := range f.Grants {
				tenants, subjects, roles = append(tenants, g.TenantID), append(subjects, g.SubjectID), append(roles, g.Role)
				apps, kinds, workspaces = append(apps, g.AppSlug), append(kinds, g.SubjectType), append(workspaces, g.WorkspaceID)
			}
			rows, err := tx.Query(ctx, `SELECT g.tenant_id, a.slug, g.workspace_id, g.subject_type, g.subject_id, g.role
				FROM unnest($1::uuid[], $2::text[], $3::uuid[], $4::text[], $5::uuid[], $6::text[])
					k (tenant_id, app, workspace_id, subject_type, subject_id, role)`+live+`
				JOIN app a ON a.slug = k.app
				JOIN role_grant g ON g.tenant_id = k.tenant_id AND g.subject_id = k.subject_id AND g.app_id = a.id
					AND g.role = k.role AND g.subject_type = k.subject_type
					AND g.workspace_id IS NOT DISTINCT FROM k.workspace_id
				WHERE g.status = 'active'`, tenants, apps, workspaces, kinds, subjects, roles)
			if err != nil {
				return err
			}
			if out.Grants, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (g Grant, err error) {
				err = r.Scan(&g.TenantID, &g.AppSlug, &g.WorkspaceID, &g.SubjectType, &g.SubjectID, &g.Role)
				return g, err
			}); err != nil {
				return err
			}
		}
		if len(f.Groups) > 0 {
			var tenants, groups, users []uuid.UUID
			for _, g := range f.Groups {
				tenants, groups, users = append(tenants, g.TenantID), append(groups, g.GroupID), append(users, g.UserID)
			}
			rows, err := tx.Query(ctx, `SELECT m.tenant_id, m.group_id, m.user_id
				FROM unnest($1::uuid[], $2::uuid[], $3::uuid[]) k (tenant_id, group_id, user_id)`+live+`
				JOIN scim_group_member m ON m.tenant_id = k.tenant_id AND m.group_id = k.group_id AND m.user_id = k.user_id`,
				tenants, groups, users)
			if err != nil {
				return err
			}
			if out.Groups, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (g SCIMGroupMember, err error) {
				err = r.Scan(&g.TenantID, &g.GroupID, &g.UserID)
				return g, err
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// DeletedTenants returns those of the tenants given that are deleted or being deleted.
func (s *Store) DeletedTenants(ctx context.Context, tenantIDs []uuid.UUID) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM tenant WHERE id = ANY($1) AND status IN ('deleting', 'deleted')`, tenantIDs)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	return out, err
}

// RequestFGASweep asks for a pass over the OpenFGA store for the tuples of deleted tenants, and says whether it is due:
// at once, or, when the last pass ended less than every ago, once that time is over. One already asked for keeps its
// time.
func (s *Store) RequestFGASweep(ctx context.Context, every time.Duration) (due bool, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE fga_state SET sweep_due = coalesce(sweep_due,
			greatest(now(), swept_at + $1 * interval '1 millisecond')) RETURNING sweep_due <= now()`,
			every.Milliseconds()).Scan(&due)
	})
	return due, err
}

// FGASwept records the end of such a pass.
func (s *Store) FGASwept(ctx context.Context) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE fga_state SET sweep_due = NULL, swept_at = now()`)
		return err
	})
}
