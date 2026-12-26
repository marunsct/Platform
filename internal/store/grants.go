// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

const grantCols = `g.id, g.tenant_id, g.app_id, a.slug, g.workspace_id, g.subject_type, g.subject_id, g.role, g.status,
	g.version`

func scanGrant(row pgx.Row) (Grant, error) {
	var g Grant
	err := row.Scan(&g.ID, &g.TenantID, &g.AppID, &g.AppSlug, &g.WorkspaceID, &g.SubjectType, &g.SubjectID, &g.Role,
		&g.Status, &g.Version)
	return g, mapErr(err)
}

func grantSubject(g Grant) string {
	return "tenants/" + g.TenantID.String() + "/grants/" + g.ID.String()
}

type NewGrant struct {
	App         string
	UserID      uuid.UUID
	Role        string
	WorkspaceID *uuid.UUID // nil: the whole tenant
}

// CreateGrant gives an active member an app role (RL-3). The app must be enabled for the tenant, the role must be
// one of the app's, and a workspace must belong to the tenant (composite foreign key).
func (s *Store) CreateGrant(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewGrant) (Grant, error) {
	var out Grant
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// before the membership's row, which createGrant locks, as every change of a membership takes them
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var err error
		out, err = createGrant(ctx, tx, tenantID, in)
		return err
	})
	return out, err
}

func createGrant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in NewGrant) (Grant, error) {
	return createGrantNoted(ctx, tx, tenantID, in, nil)
}

// createGrantNoted is createGrant with a note for the audit record (insertGrant).
func createGrantNoted(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in NewGrant, note map[string]any) (Grant, error) {
	var out Grant
	err := func() error {
		app, err := getAppBySlug(ctx, tx, in.App)
		if err != nil {
			if err == ErrNotFound {
				return invalid("app %q does not exist", in.App)
			}
			return err
		}
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_app WHERE tenant_id = $1 AND app_id = $2
			AND status = 'enabled')`, tenantID, app.ID).Scan(&enabled); err != nil {
			return err
		}
		if !enabled {
			return invalid("enable %s for this organisation before granting its roles", app.Slug)
		}
		// locked, so that a removal under way ends first and no grant outlives it
		m, err := getMember(ctx, tx, tenantID, in.UserID, true)
		if err != nil || m.Status != "active" {
			return invalid("the user is not an active member of this organisation")
		}
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_role WHERE app_id = $1 AND name = $2)`,
			app.ID, in.Role).Scan(&known); err != nil {
			return err
		}
		if !known {
			return invalid("%s has no role %q", app.Slug, in.Role)
		}
		if in.WorkspaceID != nil {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace WHERE tenant_id = $1 AND id = $2
				AND status = 'active')`, tenantID, *in.WorkspaceID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return invalid("workspace does not exist in this organisation")
			}
		}
		out, err = insertGrant(ctx, tx, tenantID, app.ID, in, note)
		return err
	}()
	return out, err
}

// insertGrant writes a grant whose app, member, role and workspace the caller has checked, and announces it
// (grant.added). note, when not nil, is added to the audit record only (who or what made the grant); the event apps
// read stays the grant itself (contract §5).
func insertGrant(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID, in NewGrant, note map[string]any) (Grant, error) {
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return Grant{}, err
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO role_grant (id, tenant_id, app_id, workspace_id, subject_type, subject_id,
		role, status, version) VALUES ($1, $2, $3, $4, 'user', $5, $6, 'active', $7)`,
		id, tenantID, appID, in.WorkspaceID, in.UserID, in.Role, v); err != nil {
		return Grant{}, mapErr(err)
	}
	out, err := getGrant(ctx, tx, tenantID, id)
	if err != nil {
		return Grant{}, err
	}
	return out, emitNoted(ctx, tx, v, tenantID, "grant.added", grantSubject(out), out, note)
}

// emitNoted is emit with note merged into the audit record's data; the event in the outbox is payload alone.
func emitNoted(ctx context.Context, tx pgx.Tx, version int64, tenantID uuid.UUID, typ, subject string, payload any,
	note map[string]any) error {
	if len(note) == 0 {
		return emit(ctx, tx, version, tenantID, typ, subject, payload)
	}
	body, err := queueEvent(ctx, tx, version, tenantID, typ, subject, payload)
	if err != nil {
		return err
	}
	data := map[string]any{}
	if err := json.Unmarshal(body, &data); err != nil {
		return err
	}
	for k, v := range note {
		data[k] = v
	}
	if err := audit(ctx, tx, tenantID, typ, subject, data); err != nil {
		return err
	}
	return revokeOnChange(ctx, tx, tenantID, typ, payload)
}

// roleFullAccess is the condition, on app a and its app_role r, that the role is the app's owner role or holds "*".
const roleFullAccess = `(r.name = coalesce(a.manifest->>'owner_role', '') OR '*' = ANY(r.permissions))`

// grantDefaultRoles is the join rule before access only through roles (RL-4 as it was; docs/review/2026-11-30-
// portals-roles-linking.md §2.2), which grantOnJoin (collections.go) keeps for organisations whose change has not run
// and for sign-up links made with grant_defaults: each enabled app's default role for the whole tenant, except apps in
// skip (the join named roles for them) and apps where the member already has an active grant. By a sign-up link
// (signup), a default role with full access is left out and audited, as signupCollections does a collection.
func grantDefaultRoles(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, skip map[string]bool, signup bool) error {
	rows, err := tx.Query(ctx, `SELECT a.slug, r.name, `+roleFullAccess+` FROM tenant_app ta
		JOIN app a ON a.id = ta.app_id AND a.status = 'active'
		JOIN app_role r ON r.app_id = a.id AND r.is_default
		WHERE ta.tenant_id = $1 AND ta.status = 'enabled'
		  AND NOT EXISTS (SELECT 1 FROM role_grant g WHERE g.tenant_id = $1 AND g.app_id = a.id
		                  AND g.subject_type = 'user' AND g.subject_id = $2 AND g.status = 'active')
		ORDER BY a.slug`, tenantID, userID)
	if err != nil {
		return err
	}
	type def struct {
		app, role string
		full      bool
	}
	defs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (def, error) {
		var d def
		return d, r.Scan(&d.app, &d.role, &d.full)
	})
	if err != nil {
		return err
	}
	for _, d := range defs {
		if skip[d.app] {
			continue
		}
		if signup && d.full {
			if err := audit(ctx, tx, tenantID, "authz.denied", "tenants/"+tenantID.String()+"/apps/"+d.app,
				map[string]any{"reason": "signup-default-role-refused", "app": d.app, "role": d.role}); err != nil {
				return err
			}
			continue
		}
		if _, err := createGrant(ctx, tx, tenantID, NewGrant{App: d.app, UserID: userID, Role: d.role}); err != nil {
			return err
		}
	}
	return nil
}

func getGrant(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (Grant, error) {
	return scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM role_grant g JOIN app a ON a.id = g.app_id
		WHERE g.tenant_id = $1 AND g.id = $2`, tenantID, id))
}

type GrantFilter struct {
	App         string
	UserID      uuid.UUID
	Users       []uuid.UUID // only grants to these people
	EarlierRule string      // default or admin: only grants the earlier rules probably made (GrantListing.EarlierRule)
}

// GrantListing is a grant as the organisation's list shows it: when it was made, what made it, and whether the rules
// before access only through roles probably made it (docs/review/2026-11-30-portals-roles-linking.md §2.5, R4).
type GrantListing struct {
	Grant
	CreatedAt time.Time     `json:"created_at"`
	Sources   []GrantSource `json:"sources"`
	// EarlierRule is "default" for a grant the default-role rule probably made (the app's default role, for the whole
	// organisation, not from a directory group or a collection, made within five seconds of the person's joining and
	// before the change), "admin" for an admin's owner role the change made explicit; empty otherwise. A guess.
	EarlierRule string `json:"earlier_rule,omitempty"`
}

// GrantSource is why a role is held: direct (by hand), collection, directory (a group mapping) or owner (an
// organisation's owners hold each app's owner role without a grant).
type GrantSource struct {
	Kind         string     `json:"kind"`
	CollectionID *uuid.UUID `json:"collection_id,omitempty"`
	Collection   string     `json:"collection,omitempty"`
	Group        string     `json:"group,omitempty"`
}

// earlierRuleGrants is the condition, on role_grant g and tenant t, of a grant the earlier rules probably made: the
// kind it is ('default' or 'admin'), or NULL.
const earlierRuleGrants = `CASE
	WHEN t.access_v2_at IS NULL OR g.status <> 'active' OR g.subject_type <> 'user'
		OR EXISTS (SELECT 1 FROM role_collection_grant x WHERE x.tenant_id = g.tenant_id AND x.grant_id = g.id)
		OR EXISTS (SELECT 1 FROM scim_managed_grant x WHERE x.tenant_id = g.tenant_id AND x.grant_id = g.id) THEN NULL
	WHEN g.created_at = t.access_v2_at THEN 'admin'
	WHEN g.created_at < t.access_v2_at AND g.workspace_id IS NULL
		AND EXISTS (SELECT 1 FROM app_role r WHERE r.app_id = g.app_id AND r.name = g.role AND r.is_default)
		AND EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id = g.tenant_id AND m.user_id = g.subject_id
			AND g.created_at BETWEEN m.joined_at - interval '5 seconds' AND m.joined_at + interval '5 seconds')
		THEN 'default'
	END`

// ListGrants lists the tenant's active grants by app, role and id, a page at a time; next is "" on the last page.
func (s *Store) ListGrants(ctx context.Context, sc Scope, tenantID uuid.UUID, f GrantFilter, p Page) (out []GrantListing, next string, err error) {
	after, err := p.after("grants", "ssu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		users := f.Users
		if f.UserID != uuid.Nil {
			users = []uuid.UUID{f.UserID}
		}
		rows, err := tx.Query(ctx, `SELECT `+grantCols+`, g.created_at, coalesce(`+earlierRuleGrants+`, '')
			FROM role_grant g JOIN app a ON a.id = g.app_id JOIN tenant t ON t.id = g.tenant_id
			WHERE g.tenant_id = $1 AND g.status = 'active' AND ($2 = '' OR a.slug = $2)
			  AND ($3::uuid[] IS NULL OR g.subject_id = ANY($3))
			  AND ($4 OR (a.slug, g.role, g.id) > ($5, $6, $7::uuid))
			  AND ($9 = '' OR `+earlierRuleGrants+` = $9)
			ORDER BY a.slug, g.role, g.id LIMIT $8`, tenantID, f.App, users,
			after == nil, keyAt(after, 0), keyAt(after, 1), uuidOr(keyAt(after, 2)), p.Size()+1, f.EarlierRule)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (GrantListing, error) {
			var l GrantListing
			g := &l.Grant
			err := r.Scan(&g.ID, &g.TenantID, &g.AppID, &g.AppSlug, &g.WorkspaceID, &g.SubjectType, &g.SubjectID, &g.Role,
				&g.Status, &g.Version, &l.CreatedAt, &l.EarlierRule)
			return l, err
		})
		if err != nil {
			return err
		}
		out, next = cut(out, p, "grants", func(l GrantListing) []string {
			return []string{l.AppSlug, l.Role, l.ID.String()}
		})
		ids := make([]uuid.UUID, len(out))
		for i := range out {
			ids[i] = out[i].ID
		}
		sources, err := grantSources(ctx, tx, tenantID, ids)
		if err != nil {
			return err
		}
		for i := range out {
			out[i].Sources = sources.of(out[i].ID)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// grantSourceMap is what made each of a tenant's grants that was not made by hand.
type grantSourceMap map[uuid.UUID][]GrantSource

func (m grantSourceMap) of(id uuid.UUID) []GrantSource {
	if s := m[id]; len(s) > 0 {
		return s
	}
	return []GrantSource{{Kind: "direct"}}
}

// grantSources reads the collections and directory groups behind the tenant's active grants: those of ids, or every
// one for nil.
func grantSources(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, ids []uuid.UUID) (grantSourceMap, error) {
	out := grantSourceMap{}
	rows, err := tx.Query(ctx, `SELECT r.grant_id, c.id, c.name FROM role_collection_grant r
		JOIN role_collection c ON c.tenant_id = r.tenant_id AND c.id = r.collection_id
		JOIN role_grant g ON g.tenant_id = r.tenant_id AND g.id = r.grant_id AND g.status = 'active'
		WHERE r.tenant_id = $1 AND ($2::uuid[] IS NULL OR r.grant_id = ANY($2)) ORDER BY lower(c.name), c.id`,
		tenantID, ids)
	if err != nil {
		return nil, err
	}
	var gid, cid uuid.UUID
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&gid, &cid, &name}, func() error {
		id := cid
		out[gid] = append(out[gid], GrantSource{Kind: "collection", CollectionID: &id, Collection: name})
		return nil
	}); err != nil {
		return nil, err
	}
	// a group-made grant, with the groups whose mappings give it (none left: it goes at the next reconciliation)
	rows, err = tx.Query(ctx, `SELECT mg.grant_id, coalesce((SELECT array_agg(DISTINCT mp.group_name ORDER BY mp.group_name)
			FROM `+directoryGroups+` g JOIN scim_group_mapping mp ON mp.tenant_id = g.tenant_id AND mp.app_id = rg.app_id AND mp.role = rg.role
				AND `+scimGroupMatches+`
			WHERE g.tenant_id = mg.tenant_id AND g.user_id = mg.user_id), '{}')
		FROM scim_managed_grant mg
		JOIN role_grant rg ON rg.tenant_id = mg.tenant_id AND rg.id = mg.grant_id AND rg.status = 'active'
		WHERE mg.tenant_id = $1 AND ($2::uuid[] IS NULL OR mg.grant_id = ANY($2))`, tenantID, ids)
	if err != nil {
		return nil, err
	}
	var groups []string
	if _, err := pgx.ForEachRow(rows, []any{&gid, &groups}, func() error {
		if len(groups) == 0 {
			out[gid] = append(out[gid], GrantSource{Kind: "directory"})
		}
		for _, name := range groups {
			out[gid] = append(out[gid], GrantSource{Kind: "directory", Group: name})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// GrantsRevoked is the answer of RevokeGrants: what was revoked, and what was not, with why.
type GrantsRevoked struct {
	Revoked []uuid.UUID    `json:"revoked"`
	Refused []GrantRefusal `json:"refused"`
}

// GrantRefusal is a grant RevokeGrants left: not-found (no such active grant), collection (a collection made it;
// Collection names it) or directory (a directory group's mapping made it).
type GrantRefusal struct {
	ID         uuid.UUID `json:"id"`
	Reason     string    `json:"reason"`
	Collection string    `json:"collection,omitempty"`
}

// MaxRevokeGrants is how many grants one RevokeGrants takes.
const MaxRevokeGrants = 500

// RevokeGrants revokes several grants by hand in one transaction, for the review after the change to access only
// through roles (screen R4): each as RevokeGrant would, except that a grant a collection or a directory group made is
// left and listed with the reason, and nothing fails for one grant.
func (s *Store) RevokeGrants(ctx context.Context, sc Scope, tenantID uuid.UUID, ids []uuid.UUID) (GrantsRevoked, error) {
	out := GrantsRevoked{Revoked: []uuid.UUID{}, Refused: []GrantRefusal{}}
	if len(ids) == 0 || len(ids) > MaxRevokeGrants {
		return out, invalid("ids: 1 to %d grants", MaxRevokeGrants)
	}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		out = GrantsRevoked{Revoked: []uuid.UUID{}, Refused: []GrantRefusal{}}
		if err := lockForCollections(ctx, tx, tenantID); err != nil {
			return err
		}
		seen := map[uuid.UUID]bool{}
		var users []uuid.UUID
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			g, err := getGrant(ctx, tx, tenantID, id)
			if err == ErrNotFound || (err == nil && g.Status != "active") {
				out.Refused = append(out.Refused, GrantRefusal{ID: id, Reason: "not-found"})
				continue
			}
			if err != nil {
				return err
			}
			var ce *CollectionGrantError
			if err := refuseCollectionGrant(ctx, tx, g); errors.As(err, &ce) {
				out.Refused = append(out.Refused, GrantRefusal{ID: id, Reason: "collection", Collection: ce.Collections[0]})
				continue
			} else if err != nil {
				return err
			}
			grouped, err := directoryGrant(ctx, tx, tenantID, id)
			if err != nil {
				return err
			}
			if grouped {
				out.Refused = append(out.Refused, GrantRefusal{ID: id, Reason: "directory"})
				continue
			}
			if err := revokeGrant(ctx, tx, g); err != nil {
				return err
			}
			out.Revoked = append(out.Revoked, id)
			users = append(users, g.SubjectID)
		}
		return reconcileCollections(ctx, tx, tenantID, users)
	})
	return out, err
}

// directoryGrant says whether a directory group's mapping made the grant.
func directoryGrant(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (bool, error) {
	var grouped bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM scim_managed_grant WHERE tenant_id = $1 AND grant_id = $2)`,
		tenantID, id).Scan(&grouped)
	return grouped, err
}

// revokeGrant ends g, unless it has ended since it was read.
func revokeGrant(ctx context.Context, tx pgx.Tx, g Grant) error {
	return revokeGrantNoted(ctx, tx, g, nil)
}

// revokeGrantNoted is revokeGrant with a note for the audit record (insertGrant).
func revokeGrantNoted(ctx context.Context, tx pgx.Tx, g Grant, note map[string]any) error {
	// Lock the row and read it again before taking a version: a change this waits for (a role rename) must end up
	// with the older version, and the event must carry what that change left.
	g, err := scanGrant(tx.QueryRow(ctx, `SELECT `+grantCols+` FROM role_grant g JOIN app a ON a.id = g.app_id
		WHERE g.tenant_id = $1 AND g.id = $2 FOR UPDATE OF g`, g.TenantID, g.ID))
	if err != nil || g.Status != "active" {
		return err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE role_grant SET status = 'revoked', version = $3, updated_at = now()
		WHERE tenant_id = $1 AND id = $2`, g.TenantID, g.ID, v); err != nil {
		return err
	}
	g.Status, g.Version = "revoked", v
	return emitNoted(ctx, tx, v, g.TenantID, "grant.revoked", grantSubject(g), g, note)
}

// RevokeGrant revokes a grant by hand. One a role collection made is refused (CollectionGrantError, 409), and so is
// one a directory group's mapping made (ErrConflict); a collection the person holds that wants the role grants it
// again at once.
//
// Locks: the tenant is locked first (lockTenant), before the grant's row, as every change that
// reconciles collections takes them; locking the tenant after the row would let this wait for a collection's change
// that waits for the row.
func (s *Store) RevokeGrant(ctx context.Context, sc Scope, tenantID, id uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil {
			return err
		}
		g, err := getGrant(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		if g.Status != "active" {
			return ErrNotFound
		}
		// a grant a role collection made goes with the collection (collections.go)
		if err := refuseCollectionGrant(ctx, tx, g); err != nil {
			return err
		}
		if grouped, err := directoryGrant(ctx, tx, tenantID, id); err != nil {
			return err
		} else if grouped {
			return conflictf("a directory group gives this role; change the group's mapping, or the person's groups in " +
				"the directory")
		}
		if err := revokeGrant(ctx, tx, g); err != nil {
			return err
		}
		// a collection the person holds may want the role this grant gave by hand
		return reconcileCollections(ctx, tx, tenantID, []uuid.UUID{g.SubjectID})
	})
}

// revokeGrantsOf ends what someone leaving the organisation holds there: their API keys, what they allowed outside
// clients, and their roles.
func revokeGrantsOf(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error {
	if err := revokeAPIKeysOf(ctx, tx, tenantID, userID); err != nil {
		return err
	}
	if err := endOutsideConsentsOf(ctx, tx, tenantID, userID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT `+grantCols+` FROM role_grant g JOIN app a ON a.id = g.app_id
		WHERE g.tenant_id = $1 AND g.subject_type = 'user' AND g.subject_id = $2 AND g.status = 'active'`,
		tenantID, userID)
	if err != nil {
		return err
	}
	grants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Grant, error) { return scanGrant(r) })
	if err != nil {
		return err
	}
	for _, g := range grants {
		if err := revokeGrant(ctx, tx, g); err != nil {
			return err
		}
	}
	return nil
}
