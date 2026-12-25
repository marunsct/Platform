// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Role collections and access only through roles (docs/review/2026-11-30-portals-roles-linking.md §2.2 to §2.5;
// migration 0073). A collection's roles are given as ordinary role_grant rows, remembered in role_collection_grant as
// SCIM's are in scim_managed_grant, so tokens, the change feed, the SDKs and access reviews do not change.
//
// The reconciler (reconcileCollections) runs where the plan says (§2.3): a collection's roles change, it is given or
// taken (collections.go), a grant is revoked by hand (grants.go), an app is enabled (apps.go), a role is renamed or
// deleted (roles.go), a directory group's members or mappings change and a person joins or becomes active again
// (scimgroups.go), a person leaves (members.go, markRemoved), a tenant is purged (lifecycle.go) and exported
// (exports.go).
//
// Locks. Every change that reconciles collections holds the tenant's lock (lockTenant) before any row it changes, as
// membership changes do; reconcileCollections takes it itself when the caller has not (a no-op when it has), so a
// caller that locks rows first risks a deadlock Postgres breaks, never a wrong result. RevokeGrant and RevokeGrants
// lock the tenant first as well (lockForCollections).
//
// What a person holds wants a role; it is granted when the person is an active member and the app is active and
// enabled and the workspace (if any) active, and it is kept, once granted, as long as a collection the person holds
// names it: disabling an app or archiving a workspace leaves grants alone, as it does grants by hand.

// Limits of role collections (§2.3).
const (
	MaxRoleCollections = 100 // per organisation
	MaxCollectionItems = 50  // roles per collection
	// CollectionBatch is how many people the worker reconciles in one transaction.
	CollectionBatch = 500
)

// CollectionInRequest is how many people a collection's change reaches in the request's transaction; above it the
// collection is marked applying and the worker (ApplyRoleCollections) brings the grants in line. A variable for tests.
var CollectionInRequest = 1000

// CollectionWorkInRequest is how many roles a change gives or takes in the request's transaction: people times roles
// changed. Above it the change goes to the background as well. A variable for tests.
var CollectionWorkInRequest = 5000

// inRequest says whether a change of so many roles for so many people is made in the request's transaction.
func inRequest(people, roles int) bool {
	return people <= CollectionInRequest && people*max(roles, 1) <= CollectionWorkInRequest
}

// RoleCollection is a collection as the API and a tenant export show it.
type RoleCollection struct {
	ID          uuid.UUID            `json:"id"`
	TenantID    uuid.UUID            `json:"tenant_id"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	OnJoin      bool                 `json:"on_join"`
	State       string               `json:"state"` // ready, applying
	Items       []RoleCollectionItem `json:"items"`
	People      int                  `json:"people"` // active members who hold it, directly or through a group
	Groups      int                  `json:"groups"` // directory groups it is given to
	Version     int64                `json:"version"`
	CreatedBy   *uuid.UUID           `json:"created_by"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
}

// RoleCollectionItem is one role of one app in a collection, for the whole organisation or one workspace.
type RoleCollectionItem struct {
	App         string     `json:"app"`
	Role        string     `json:"role"`
	WorkspaceID *uuid.UUID `json:"workspace_id"`
	// FullAccess: the app's owner role, or a role holding "*" (read only)
	FullAccess bool `json:"full_access"`
}

// RoleCollectionAssignment is who holds a collection: a member (subject user) or a directory group (subject group).
// A listing also shows each member who holds it through a group: ThroughGroup, subject user, source directory, and
// the group's assignment's id, which takes it from the whole group.
type RoleCollectionAssignment struct {
	ID           uuid.UUID  `json:"id"`
	CollectionID uuid.UUID  `json:"collection_id"`
	Subject      string     `json:"subject"` // user, group
	UserID       *uuid.UUID `json:"user_id,omitempty"`
	Email        *string    `json:"email,omitempty"`
	DisplayName  *string    `json:"display_name,omitempty"`
	Group        string     `json:"group,omitempty"`
	Source       string     `json:"source"` // manual, invitation, signup_link, directory
	ThroughGroup bool       `json:"through_group,omitempty"`
	CreatedBy    *uuid.UUID `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
}

// NewRoleCollection is what makes a collection.
type NewRoleCollection struct {
	Name        string
	Description string
	OnJoin      bool
	Items       []RoleCollectionItem
}

// RoleCollectionPatch changes a collection; nil leaves a field as it is. Items replaces the roles.
type RoleCollectionPatch struct {
	Name        *string
	Description *string
	OnJoin      *bool
	Items       *[]RoleCollectionItem
}

// CollectionGrantError refuses to revoke by hand a grant a collection made (409): it goes when no collection of the
// person wants it any more.
type CollectionGrantError struct{ Collections []string }

func (e *CollectionGrantError) Error() string {
	return fmt.Sprintf("conflict: the role collection %q gives this role; take the role out of the collection, or "+
		"the collection from the person", e.Collections[0])
}

func (e *CollectionGrantError) Unwrap() error { return ErrConflict }

func collectionTarget(tenantID, id uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/role-collections/" + id.String()
}

// --- holders --------------------------------------------------------------------------------------------------------

// collectionHolders is a query of (collection_id, user_id): who holds which collection of tenant $1, directly or
// through a directory group (named as group mappings name groups), whatever their membership's state. users, when
// not empty, is a condition on a user id column, such as "= ANY($2)".
func collectionHolders(users string) string {
	direct, grouped := "", ""
	if users != "" {
		direct, grouped = " AND a.user_id "+users, " AND gm.user_id "+users
	}
	return `SELECT a.collection_id, a.user_id FROM role_collection_assignment a
		WHERE a.tenant_id = $1 AND a.subject = 'user'` + direct + `
		UNION
		SELECT mp.collection_id, gm.user_id FROM role_collection_assignment mp
		JOIN scim_group g ON g.tenant_id = mp.tenant_id AND ` + scimGroupMatches + `
		JOIN scim_group_member gm ON gm.tenant_id = g.tenant_id AND gm.group_id = g.id
		WHERE mp.tenant_id = $1 AND mp.subject = 'group'` + grouped
}

// collectionAffected is everyone a change of the collection may concern: its holders, and whoever has a grant it
// made. In user id order.
func collectionAffected(ctx context.Context, tx pgx.Tx, tenantID, collectionID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT user_id FROM (`+collectionHolders("")+`) h WHERE h.collection_id = $2
		UNION SELECT user_id FROM role_collection_grant WHERE tenant_id = $1 AND collection_id = $2
		ORDER BY 1`, tenantID, collectionID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// usesCollections says whether anyone in the tenant holds a collection or has a grant one made: when nobody does,
// reconciling has nothing to do and needs no lock.
func usesCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (bool, error) {
	var used bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role_collection_assignment WHERE tenant_id = $1)
		OR EXISTS (SELECT 1 FROM role_collection_grant WHERE tenant_id = $1)`, tenantID).Scan(&used)
	return used, err
}

// lockForCollections takes the tenant's lock for a change that will reconcile collections; it must come before the
// change locks any row. It does so whether or not the tenant uses collections yet: the first use may come meanwhile
// (an app enabled for everyone, defaultrole.go), and a grant made refers to the tenant's row, which who joins or
// enables holds while they wait for the audit chain.
func lockForCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	return lockTenant(ctx, tx, tenantID)
}

// --- the reconciler ---------------------------------------------------------------------------------------------

// grantKey is one role of one person: an app, a role and a workspace (uuid.Nil: the whole organisation).
type grantKey struct {
	user, app uuid.UUID
	role      string
	workspace uuid.UUID
}

func keyOf(user, app uuid.UUID, role string, ws *uuid.UUID) grantKey {
	k := grantKey{user: user, app: app, role: role}
	if ws != nil {
		k.workspace = *ws
	}
	return k
}

// reconcileCollections makes the grants collections made for users match the collections they hold, directly or
// through a directory group: a role wanted, grantable and not held is granted and remembered; a remembered grant no
// collection wants any more is revoked (or, when a directory group's mapping wants it, handed to the group); a role
// the person holds some other way (by hand, through a group) gets no second grant. It takes the tenant's lock when it
// has anything to do (see the top of the file).
func reconcileCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, users []uuid.UUID) error {
	users = distinctIDs(users)
	if len(users) == 0 {
		return nil
	}
	used, err := usesCollections(ctx, tx, tenantID)
	if err != nil || !used {
		return err
	}
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return err
	}

	// what the collections they hold want: per key, the collections, and whether it may be granted now
	type wanted struct {
		collections map[uuid.UUID]string // id: name
		slug        string
		grantable   bool
	}
	want := map[grantKey]*wanted{}
	rows, err := tx.Query(ctx, `SELECT h.user_id, c.id, c.name, i.app_id, a.slug, i.role, i.workspace_id,
			m.status = 'active' AND a.status = 'active' AND coalesce(ta.status = 'enabled', false)
				AND (i.workspace_id IS NULL OR coalesce(w.status = 'active', false))
		FROM (`+collectionHolders("= ANY($2)")+`) h
		JOIN role_collection c ON c.tenant_id = $1 AND c.id = h.collection_id
		JOIN role_collection_item i ON i.tenant_id = $1 AND i.collection_id = c.id
		JOIN app a ON a.id = i.app_id
		JOIN membership m ON m.tenant_id = $1 AND m.user_id = h.user_id AND m.status <> 'removed'
		LEFT JOIN tenant_app ta ON ta.tenant_id = $1 AND ta.app_id = i.app_id
		LEFT JOIN workspace w ON w.tenant_id = $1 AND w.id = i.workspace_id`, tenantID, users)
	if err != nil {
		return err
	}
	var (
		uid, cid, appID uuid.UUID
		cname, slug     string
		role            string
		ws              *uuid.UUID
		grantable       bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&uid, &cid, &cname, &appID, &slug, &role, &ws, &grantable}, func() error {
		k := keyOf(uid, appID, role, ws)
		w := want[k]
		if w == nil {
			w = &wanted{collections: map[uuid.UUID]string{}, slug: slug}
			want[k] = w
		}
		w.collections[cid] = cname
		w.grantable = w.grantable || grantable
		return nil
	}); err != nil {
		return err
	}

	// their active grants, and the collections behind those collections made
	type held struct {
		grant       Grant
		collections map[uuid.UUID]bool
	}
	active := map[grantKey]*held{}
	rows, err = tx.Query(ctx, `SELECT `+grantCols+` FROM role_grant g JOIN app a ON a.id = g.app_id
		WHERE g.tenant_id = $1 AND g.subject_type = 'user' AND g.subject_id = ANY($2) AND g.status = 'active'`,
		tenantID, users)
	if err != nil {
		return err
	}
	grants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Grant, error) { return scanGrant(r) })
	if err != nil {
		return err
	}
	byID := map[uuid.UUID]*held{}
	for _, g := range grants {
		h := &held{grant: g, collections: map[uuid.UUID]bool{}}
		active[keyOf(g.SubjectID, g.AppID, g.Role, g.WorkspaceID)] = h
		byID[g.ID] = h
	}
	rows, err = tx.Query(ctx, `SELECT grant_id, collection_id FROM role_collection_grant
		WHERE tenant_id = $1 AND user_id = ANY($2)`, tenantID, users)
	if err != nil {
		return err
	}
	var gid uuid.UUID
	var stale []uuid.UUID // records of grants that are no longer active
	if _, err := pgx.ForEachRow(rows, []any{&gid, &cid}, func() error {
		if h := byID[gid]; h != nil {
			h.collections[cid] = true
		} else if !slices.Contains(stale, gid) {
			stale = append(stale, gid)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(stale) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM role_collection_grant WHERE tenant_id = $1 AND grant_id = ANY($2)`,
			tenantID, stale); err != nil {
			return err
		}
	}

	// the keys in a stable order, so that two runs make the same changes in the same order
	keys := make([]grantKey, 0, len(want)+len(active))
	for k := range want {
		keys = append(keys, k)
	}
	for k, h := range active {
		if len(h.collections) > 0 && want[k] == nil {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b grantKey) int {
		if c := strings.Compare(a.user.String(), b.user.String()); c != 0 {
			return c
		}
		if c := strings.Compare(a.app.String(), b.app.String()); c != 0 {
			return c
		}
		if c := strings.Compare(a.role, b.role); c != 0 {
			return c
		}
		return strings.Compare(a.workspace.String(), b.workspace.String())
	})

	for _, k := range keys {
		w, h := want[k], active[k]
		switch {
		case h != nil && len(h.collections) > 0: // a grant collections made: its records follow what wants it
			var desired map[uuid.UUID]string
			if w != nil {
				desired = w.collections
			}
			var gone []uuid.UUID
			for c := range h.collections {
				if _, ok := desired[c]; !ok {
					gone = append(gone, c)
				}
			}
			if len(desired) == 0 {
				if err := dropCollectionGrant(ctx, tx, h.grant, gone); err != nil {
					return err
				}
				continue
			}
			if len(gone) > 0 {
				if _, err := tx.Exec(ctx, `DELETE FROM role_collection_grant WHERE tenant_id = $1 AND grant_id = $2
					AND collection_id = ANY($3)`, tenantID, h.grant.ID, gone); err != nil {
					return err
				}
			}
			for c := range desired {
				if !h.collections[c] {
					if err := recordCollectionGrant(ctx, tx, tenantID, h.grant.ID, c, k.user); err != nil {
						return err
					}
				}
			}
		case h != nil: // held by hand or through a group: no second grant
		case w != nil && w.grantable:
			in := NewGrant{App: w.slug, UserID: k.user, Role: k.role}
			if k.workspace != uuid.Nil {
				wsID := k.workspace
				in.WorkspaceID = &wsID
			}
			g, err := insertGrant(ctx, tx, tenantID, k.app, in, collectionNote(w.collections))
			if err != nil {
				return err
			}
			for c := range w.collections {
				if err := recordCollectionGrant(ctx, tx, tenantID, g.ID, c, k.user); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func recordCollectionGrant(ctx context.Context, tx pgx.Tx, tenantID, grantID, collectionID, userID uuid.UUID) error {
	_, err := tx.Exec(ctx, `INSERT INTO role_collection_grant (tenant_id, grant_id, collection_id, user_id)
		VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, tenantID, grantID, collectionID, userID)
	return err
}

// collectionNote is what the audit record of a grant a collection made or revoked says about it.
func collectionNote(collections map[uuid.UUID]string) map[string]any {
	list := make([]map[string]any, 0, len(collections))
	for id, name := range collections {
		list = append(list, map[string]any{"id": id, "name": name})
	}
	slices.SortFunc(list, func(a, b map[string]any) int {
		return strings.Compare(a["name"].(string), b["name"].(string))
	})
	return map[string]any{"role_collections": list}
}

// dropCollectionGrant ends a grant no collection wants any more: it is revoked, unless a directory group's mapping
// wants the role, which then keeps it as its own.
func dropCollectionGrant(ctx context.Context, tx pgx.Tx, g Grant, collections []uuid.UUID) error {
	names := map[uuid.UUID]string{}
	rows, err := tx.Query(ctx, `SELECT id, name FROM role_collection WHERE tenant_id = $1 AND id = ANY($2)`,
		g.TenantID, collections)
	if err != nil {
		return err
	}
	var id uuid.UUID
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error { names[id] = name; return nil }); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM role_collection_grant WHERE tenant_id = $1 AND grant_id = $2`,
		g.TenantID, g.ID); err != nil {
		return err
	}
	var grouped bool
	if g.WorkspaceID == nil {
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM scim_group_member gm
			JOIN scim_group sg ON sg.tenant_id = gm.tenant_id AND sg.id = gm.group_id
			JOIN scim_group_mapping mp ON mp.tenant_id = sg.tenant_id AND mp.app_id = $3 AND mp.role = $4
				AND (lower(mp.group_name) = lower(sg.display_name) OR mp.group_name = sg.external_id
					OR lower(mp.group_name) = sg.id::text)
			WHERE gm.tenant_id = $1 AND gm.user_id = $2)`, g.TenantID, g.SubjectID, g.AppID, g.Role).
			Scan(&grouped); err != nil {
			return err
		}
	}
	if grouped {
		_, err := tx.Exec(ctx, `INSERT INTO scim_managed_grant (tenant_id, grant_id, user_id) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, g.TenantID, g.ID, g.SubjectID)
		return err
	}
	return revokeGrantNoted(ctx, tx, g, collectionNote(names))
}

func distinctIDs(in []uuid.UUID) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(in))
	seen := map[uuid.UUID]bool{}
	for _, id := range in {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// reconcileCollectionsOfApp gives the roles collections name in an app to the people who hold those collections, once
// the app is enabled for the tenant. EnableApp holds lockTenant when a collection names the app.
func reconcileCollectionsOfApp(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT h.user_id FROM (`+collectionHolders("")+`) h
		WHERE EXISTS (SELECT 1 FROM role_collection_item i WHERE i.tenant_id = $1 AND i.collection_id = h.collection_id
			AND i.app_id = $2)
		ORDER BY 1`, tenantID, appID)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	return reconcileCollections(ctx, tx, tenantID, users)
}

// reconcileCollectionsOfWorkspace gives the roles collections name in a workspace to the people who hold those
// collections, once the workspace is active again (archiving it left their grants alone, but no grant was made while
// it was archived). The caller holds lockTenant (lockForCollections).
func reconcileCollectionsOfWorkspace(ctx context.Context, tx pgx.Tx, tenantID, workspaceID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT h.user_id FROM (`+collectionHolders("")+`) h
		WHERE EXISTS (SELECT 1 FROM role_collection_item i WHERE i.tenant_id = $1 AND i.collection_id = h.collection_id
			AND i.workspace_id = $2)
		ORDER BY 1`, tenantID, workspaceID)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	return reconcileCollections(ctx, tx, tenantID, users)
}

// refuseCollectionGrant refuses to revoke by hand a grant a collection made (409, naming the collection): it goes when
// no collection of the person wants it any more.
func refuseCollectionGrant(ctx context.Context, tx pgx.Tx, g Grant) error {
	rows, err := tx.Query(ctx, `SELECT c.name FROM role_collection_grant r
		JOIN role_collection c ON c.tenant_id = r.tenant_id AND c.id = r.collection_id
		WHERE r.tenant_id = $1 AND r.grant_id = $2 ORDER BY lower(c.name)`, g.TenantID, g.ID)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(names) > 0 {
		return &CollectionGrantError{Collections: names}
	}
	return nil
}

// renameRoleInCollections records, for each collection that names it, that a role was renamed. The items themselves
// follow the rename (ON UPDATE CASCADE), as grants do; lockRenamedRows has locked them, and lockRenameChains the
// audit chains of their tenants. The collections' own rows are not written: the rename takes no lock it waits for.
func renameRoleInCollections(ctx context.Context, tx pgx.Tx, appID uuid.UUID, from, to string, v int64) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT c.tenant_id, c.id, c.name, a.slug FROM role_collection_item i
		JOIN role_collection c ON c.tenant_id = i.tenant_id AND c.id = i.collection_id
		JOIN app a ON a.id = i.app_id
		WHERE i.app_id = $1 AND i.role = $2 ORDER BY c.tenant_id, c.id`, appID, to)
	if err != nil {
		return err
	}
	type changed struct {
		tenant, id uuid.UUID
		name, app  string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (changed, error) {
		var c changed
		return c, r.Scan(&c.tenant, &c.id, &c.name, &c.app)
	})
	if err != nil {
		return err
	}
	for _, c := range list {
		if err := audit(ctx, tx, c.tenant, "role_collection.updated", collectionTarget(c.tenant, c.id),
			map[string]any{"id": c.id, "name": c.name, "role_renamed": map[string]any{"app": c.app, "from": from,
				"to": to}, "version": v}); err != nil {
			return err
		}
	}
	return nil
}

// removeRoleFromCollections takes a role that is being deleted out of every collection that names it, before the role
// itself goes (the items refer to it), and records the change per collection. deleteRole runs only when no active
// grant holds the role, so no grant is lost.
func removeRoleFromCollections(ctx context.Context, tx pgx.Tx, app App, role string, v int64) error {
	rows, err := tx.Query(ctx, `DELETE FROM role_collection_item i WHERE i.app_id = $1 AND i.role = $2
		RETURNING i.tenant_id, i.collection_id, i.workspace_id`, app.ID, role)
	if err != nil {
		return err
	}
	type removed struct {
		tenant, collection uuid.UUID
		workspace          *uuid.UUID
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (removed, error) {
		var x removed
		return x, r.Scan(&x.tenant, &x.collection, &x.workspace)
	})
	if err != nil {
		return err
	}
	slices.SortFunc(list, func(a, b removed) int {
		if c := strings.Compare(a.tenant.String(), b.tenant.String()); c != 0 {
			return c
		}
		return strings.Compare(a.collection.String(), b.collection.String())
	})
	for i, x := range list {
		if i > 0 && list[i-1].tenant == x.tenant && list[i-1].collection == x.collection {
			continue
		}
		var items []map[string]any
		for _, y := range list {
			if y.tenant == x.tenant && y.collection == x.collection {
				items = append(items, map[string]any{"app": app.Slug, "role": role, "workspace_id": y.workspace})
			}
		}
		if err := audit(ctx, tx, x.tenant, "role_collection.updated", collectionTarget(x.tenant, x.collection),
			map[string]any{"id": x.collection, "removed": items, "reason": "role_deleted", "version": v}); err != nil {
			return err
		}
	}
	return nil
}

// leaveCollections forgets what a person who has left a tenant held there: their own assignments ("a person's
// assignments go with their membership") and the records of the grants collections made for them, which the caller
// has revoked with the rest of their grants. Collections they held through a directory group stay the group's.
func leaveCollections(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM role_collection_grant WHERE tenant_id = $1 AND user_id = $2`,
		tenantID, userID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM role_collection_assignment WHERE tenant_id = $1 AND subject = 'user'
		AND user_id = $2`, tenantID, userID)
	return err
}

// --- joining (the interface of work package B2) ---------------------------------------------------------------------

// Join is what a person's joining gives besides the roles it names by app, for grantOnJoin.
type Join struct {
	// Source is how the collections are given: manual (added by hand, an owner recovered), invitation, signup_link,
	// directory (single sign-on, SCIM). Required.
	Source string
	// Collections are the collections the invitation or sign-up link names; one deleted since is skipped.
	Collections []uuid.UUID
	// By is who made the invitation or the link (the assignments' created_by); nil for none.
	By *uuid.UUID
	// Named are the apps the join gave roles in by name, which the earlier rule's default roles skip.
	Named map[string]bool
	// Defaults gives each enabled app's default role, as the rule before access only through roles did: a sign-up
	// link made then with grant_defaults. Before the organisation's change (access_v2_at) every join does, except
	// with NoDefaults.
	Defaults bool
	// NoDefaults: never the default roles, even before the organisation's change (a sign-up link made without
	// grant_defaults, which never gave them).
	NoDefaults bool
	// Member: the person was a member already (an invitation accepted by a member, say). They get the collections
	// the join names but not those given to everyone who joins: they did not join now.
	Member bool
}

// grantOnJoin is what every join path runs after addMember and the roles it names (work package B2): the collections
// the join names and those marked "everyone who joins" are given to the person (assignments with j.Source), the
// earlier rule's default roles when j.Defaults or the organisation has not changed yet, then the person's directory
// groups and collections are reconciled. The caller holds lockTenant, as addMember needs.
func grantOnJoin(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, j Join) error {
	var before bool
	if err := tx.QueryRow(ctx, `SELECT access_v2_at IS NULL FROM tenant WHERE id = $1`, tenantID).
		Scan(&before); err != nil {
		return mapErr(err)
	}
	if !j.NoDefaults && (j.Defaults || before) {
		if err := grantDefaultRoles(ctx, tx, tenantID, userID, j.Named, j.Source == "signup_link"); err != nil {
			return err
		}
	}
	if err := joinCollections(ctx, tx, tenantID, userID, j); err != nil {
		return err
	}
	return reconcileRejoined(ctx, tx, tenantID, userID)
}

// checkJoinCollections checks the collections an invitation or a sign-up link is to name (work package B2): each must
// be one of the tenant's; for a sign-up link (signup), none may hold an app's owner role or a role holding "*", as
// checkSignupRoles refuses such roles. Duplicates are refused.
func checkJoinCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, collections []uuid.UUID, signup bool) error {
	seen := map[uuid.UUID]bool{}
	for _, id := range collections {
		if seen[id] {
			return invalid("collection %s is named twice", id)
		}
		seen[id] = true
		c, err := getCollection(ctx, tx, tenantID, id, false)
		if errors.Is(err, ErrNotFound) {
			return invalid("role collection %s does not exist in this organisation", id)
		}
		if err != nil {
			return err
		}
		if signup && slices.ContainsFunc(c.Items, func(it RoleCollectionItem) bool { return it.FullAccess }) {
			return invalid("a sign-up link cannot give the role collection %q: it holds an app's owner role or a "+
				"role that holds every permission", c.Name)
		}
	}
	return nil
}

// collectionIDsByName finds the tenant's collections by name, ignoring case (the CSV column of invitations, work
// package B2); an unknown name is refused.
func collectionIDsByName(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, names []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(names))
	for _, name := range names {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM role_collection WHERE tenant_id = $1 AND lower(name) = lower($2)`,
			tenantID, strings.TrimSpace(name)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, invalid("there is no role collection named %q", strings.TrimSpace(name))
		}
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// collectionFullAccess is the condition, on role_collection c, that it holds an app's owner role or a role holding "*"
// (RoleCollectionItem.FullAccess).
const collectionFullAccess = `EXISTS (SELECT 1 FROM role_collection_item i JOIN app a ON a.id = i.app_id
	JOIN app_role r ON r.app_id = i.app_id AND r.name = i.role
	WHERE i.tenant_id = c.tenant_id AND i.collection_id = c.id
		AND ` + roleFullAccess + `)`

// auditJoinCollectionsRefused records the collections given to everyone who joins that a join by a sign-up link does
// not give, as signupCollections records those the link names.
func auditJoinCollectionsRefused(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT c.id, c.name FROM role_collection c
		WHERE c.tenant_id = $1 AND c.on_join AND `+collectionFullAccess+` ORDER BY c.id`, tenantID)
	if err != nil {
		return err
	}
	type refused struct {
		id   uuid.UUID
		name string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (refused, error) {
		var c refused
		return c, r.Scan(&c.id, &c.name)
	})
	if err != nil {
		return err
	}
	for _, c := range list {
		if err := audit(ctx, tx, tenantID, "authz.denied", collectionTarget(tenantID, c.id),
			map[string]any{"reason": "signup-collection-refused", "detail": fmt.Sprintf("a sign-up link does not give the "+
				"role collection %q, which everyone who joins gets: it holds an app's owner role or a role that holds "+
				"every permission", c.name)}); err != nil {
			return err
		}
	}
	return nil
}

// joinCollections gives a person who joins the collections the join names and those given to everyone who joins;
// by a sign-up link, not those of the latter that hold full access.
func joinCollections(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, j Join) error {
	switch j.Source {
	case "manual", "invitation", "signup_link", "directory":
	default:
		return fmt.Errorf("joinCollections: unknown source %q", j.Source)
	}
	named := j.Collections
	if named == nil {
		named = []uuid.UUID{}
	}
	// a sign-up link gives no full access, by the collections for everyone who joins either
	signup := j.Source == "signup_link"
	if signup && !j.Member {
		if err := auditJoinCollectionsRefused(ctx, tx, tenantID); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `INSERT INTO role_collection_assignment (id, tenant_id, collection_id, subject, user_id,
			source, created_by)
		SELECT gen_random_uuid(), $1, c.id, 'user', $2, $3, $4 FROM role_collection c
		WHERE c.tenant_id = $1 AND ((c.on_join AND NOT $6 AND NOT ($7 AND `+collectionFullAccess+`)) OR c.id = ANY($5))
		  AND EXISTS (SELECT 1 FROM membership m JOIN app_user u ON u.id = m.user_id
		              WHERE m.tenant_id = $1 AND m.user_id = $2 AND m.status <> 'removed' AND u.kind = 'human')
		ON CONFLICT (collection_id, user_id) WHERE subject = 'user' DO NOTHING
		RETURNING id, collection_id, (SELECT name FROM role_collection x WHERE x.id = collection_id)`,
		tenantID, userID, j.Source, j.By, named, j.Member, signup)
	if err != nil {
		return err
	}
	type given struct {
		id, collection uuid.UUID
		name           string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (given, error) {
		var g given
		return g, r.Scan(&g.id, &g.collection, &g.name)
	})
	if err != nil {
		return err
	}
	for _, g := range list {
		if err := audit(ctx, tx, tenantID, "role_collection.assigned", collectionTarget(tenantID, g.collection),
			map[string]any{"id": g.collection, "name": g.name, "assignment_id": g.id, "subject": "user",
				"user_id": userID, "source": j.Source}); err != nil {
			return err
		}
	}
	return nil
}

// --- reading --------------------------------------------------------------------------------------------------------

const collectionCols = `c.id, c.tenant_id, c.name, c.description, c.on_join, c.state, c.version, c.created_by,
	c.created_at, c.updated_at,
	(SELECT count(*) FROM role_collection_assignment x WHERE x.tenant_id = c.tenant_id AND x.collection_id = c.id
		AND x.subject = 'group')`

func scanCollection(row pgx.Row) (RoleCollection, error) {
	var c RoleCollection
	err := row.Scan(&c.ID, &c.TenantID, &c.Name, &c.Description, &c.OnJoin, &c.State, &c.Version, &c.CreatedBy,
		&c.CreatedAt, &c.UpdatedAt, &c.Groups)
	c.Items = []RoleCollectionItem{}
	return c, mapErr(err)
}

// loadCollections reads the tenant's collections (all of them when id is nil), with their roles and how many hold
// them. lock locks the one asked for.
func loadCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, id *uuid.UUID, lock bool) ([]RoleCollection, error) {
	q := `SELECT ` + collectionCols + ` FROM role_collection c WHERE c.tenant_id = $1 AND ($2::uuid IS NULL OR c.id = $2)
		ORDER BY lower(c.name), c.id`
	if lock {
		q += ` FOR UPDATE OF c`
	}
	rows, err := tx.Query(ctx, q, tenantID, id)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoleCollection, error) { return scanCollection(r) })
	if err != nil {
		return nil, err
	}
	at := map[uuid.UUID]int{}
	for i, c := range list {
		at[c.ID] = i
	}
	rows, err = tx.Query(ctx, `SELECT i.collection_id, a.slug, i.role, i.workspace_id,
			i.role = coalesce(a.manifest->>'owner_role', '') OR '*' = ANY(r.permissions)
		FROM role_collection_item i JOIN app a ON a.id = i.app_id
		JOIN app_role r ON r.app_id = i.app_id AND r.name = i.role
		WHERE i.tenant_id = $1 AND ($2::uuid IS NULL OR i.collection_id = $2)
		ORDER BY a.slug, i.role, i.workspace_id NULLS FIRST`, tenantID, id)
	if err != nil {
		return nil, err
	}
	var cid uuid.UUID
	var it RoleCollectionItem
	if _, err := pgx.ForEachRow(rows, []any{&cid, &it.App, &it.Role, &it.WorkspaceID, &it.FullAccess}, func() error {
		if i, ok := at[cid]; ok {
			list[i].Items = append(list[i].Items, it)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT h.collection_id, count(DISTINCT h.user_id) FROM (`+collectionHolders("")+`) h
		JOIN membership m ON m.tenant_id = $1 AND m.user_id = h.user_id AND m.status = 'active'
		WHERE $2::uuid IS NULL OR h.collection_id = $2 GROUP BY h.collection_id`, tenantID, id)
	if err != nil {
		return nil, err
	}
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&cid, &n}, func() error {
		if i, ok := at[cid]; ok {
			list[i].People = n
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return list, nil
}

func getCollection(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, lock bool) (RoleCollection, error) {
	list, err := loadCollections(ctx, tx, tenantID, &id, lock)
	if err != nil {
		return RoleCollection{}, err
	}
	if len(list) == 0 {
		return RoleCollection{}, ErrNotFound
	}
	return list[0], nil
}

// ListRoleCollections lists the tenant's collections by name.
func (s *Store) ListRoleCollections(ctx context.Context, sc Scope, tenantID uuid.UUID) ([]RoleCollection, error) {
	var out []RoleCollection
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = loadCollections(ctx, tx, tenantID, nil, false)
		return err
	})
	return nonNilSlice(out), err
}

// GetRoleCollection returns one collection.
func (s *Store) GetRoleCollection(ctx context.Context, sc Scope, tenantID, id uuid.UUID) (RoleCollection, error) {
	var out RoleCollection
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = getCollection(ctx, tx, tenantID, id, false)
		return err
	})
	return out, err
}

// exportRoleCollections is the tenant's collections, with their roles, for its export.
func exportRoleCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) ([]RoleCollection, error) {
	return loadCollections(ctx, tx, tenantID, nil, false)
}

// ListCollectionAssignments lists who holds a collection: members directly, directory groups, and the active members
// who hold it through those groups (ThroughGroup); people first, by email. A page at a time; next is "" on the last
// page.
func (s *Store) ListCollectionAssignments(ctx context.Context, sc Scope, tenantID, id uuid.UUID, p Page) (out []RoleCollectionAssignment, next string, err error) {
	after, err := p.after("assignments", "bbssuu")
	if err != nil {
		return nil, "", err
	}
	out = []RoleCollectionAssignment{}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if _, err := getCollection(ctx, tx, tenantID, id, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `WITH held AS (
				SELECT a.id, a.collection_id, a.subject, a.user_id, u.email, u.display_name,
					coalesce(a.group_name, '') AS group_name, a.source, false AS through_group, a.created_by, a.created_at
				FROM role_collection_assignment a LEFT JOIN app_user u ON u.id = a.user_id
				WHERE a.tenant_id = $1 AND a.collection_id = $2
				UNION ALL
				SELECT mp.id, mp.collection_id, 'user', gm.user_id, u.email, u.display_name, mp.group_name, 'directory', true,
					mp.created_by, mp.created_at
				FROM role_collection_assignment mp
				JOIN scim_group g ON g.tenant_id = mp.tenant_id AND `+scimGroupMatches+`
				JOIN scim_group_member gm ON gm.tenant_id = g.tenant_id AND gm.group_id = g.id
				JOIN membership m ON m.tenant_id = gm.tenant_id AND m.user_id = gm.user_id AND m.status = 'active'
				JOIN app_user u ON u.id = gm.user_id
				WHERE mp.tenant_id = $1 AND mp.collection_id = $2 AND mp.subject = 'group')
			SELECT id, collection_id, subject, user_id, email, display_name, group_name, source, through_group, created_by,
				created_at
			FROM held
			WHERE $3 OR (subject = 'group', email IS NULL, coalesce(email, ''), group_name,
				coalesce(user_id, '00000000-0000-0000-0000-000000000000'), id) > ($4::boolean, $5::boolean, $6, $7, $8::uuid, $9::uuid)
			ORDER BY subject = 'group', email IS NULL, coalesce(email, ''), group_name,
				coalesce(user_id, '00000000-0000-0000-0000-000000000000'), id
			LIMIT $10`, tenantID, id, after == nil, keyAt(after, 0) == "true", keyAt(after, 1) == "true",
			keyAt(after, 2), keyAt(after, 3), uuidOr(keyAt(after, 4)), uuidOr(keyAt(after, 5)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoleCollectionAssignment, error) {
			var a RoleCollectionAssignment
			err := r.Scan(&a.ID, &a.CollectionID, &a.Subject, &a.UserID, &a.Email, &a.DisplayName, &a.Group, &a.Source,
				&a.ThroughGroup, &a.CreatedBy, &a.CreatedAt)
			return a, err
		})
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "assignments", func(a RoleCollectionAssignment) []string {
		email, user := "", uuid.Nil
		if a.Email != nil {
			email = *a.Email
		}
		if a.UserID != nil {
			user = *a.UserID
		}
		return []string{strconv.FormatBool(a.Subject == "group"), strconv.FormatBool(a.Email == nil), email, a.Group,
			user.String(), a.ID.String()}
	})
	return nonNilSlice(out), next, nil
}

// --- changing ---------------------------------------------------------------------------------------------------

// checkedItem is a collection's role as the database stores it.
type checkedItem struct {
	RoleCollectionItem
	appID uuid.UUID
}

func (c checkedItem) key() string {
	ws := ""
	if c.WorkspaceID != nil {
		ws = c.WorkspaceID.String()
	}
	return c.appID.String() + "/" + c.Role + "/" + ws
}

// checkCollectionItems checks a collection's roles: at most MaxCollectionItems, each once, of an app enabled in the
// tenant, a role the app has (held until the transaction ends, so a rename waits) and an active workspace of the
// tenant.
func checkCollectionItems(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, items []RoleCollectionItem) ([]checkedItem, error) {
	if len(items) > MaxCollectionItems {
		return nil, invalid("a collection holds at most %d roles", MaxCollectionItems)
	}
	out := make([]checkedItem, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		app, err := getAppBySlug(ctx, tx, it.App)
		if err == ErrNotFound {
			return nil, invalid("app %q does not exist", it.App)
		}
		if err != nil {
			return nil, err
		}
		var enabled bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_app WHERE tenant_id = $1 AND app_id = $2
			AND status = 'enabled')`, tenantID, app.ID).Scan(&enabled); err != nil {
			return nil, err
		}
		if !enabled {
			return nil, invalid("%s is not enabled in this organisation", app.Slug)
		}
		known, err := holdRole(ctx, tx, app.ID, it.Role)
		if err != nil {
			return nil, err
		}
		if !known {
			return nil, invalid("%s has no role %q", app.Slug, it.Role)
		}
		if it.WorkspaceID != nil {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace WHERE tenant_id = $1 AND id = $2
				AND status = 'active')`, tenantID, *it.WorkspaceID).Scan(&ok); err != nil {
				return nil, err
			}
			if !ok {
				return nil, invalid("workspace does not exist in this organisation")
			}
		}
		var perms []string
		if err := tx.QueryRow(ctx, `SELECT permissions FROM app_role WHERE app_id = $1 AND name = $2`, app.ID, it.Role).
			Scan(&perms); err != nil {
			return nil, err
		}
		c := checkedItem{RoleCollectionItem: RoleCollectionItem{App: app.Slug, Role: it.Role, WorkspaceID: it.WorkspaceID,
			FullAccess: it.Role == app.Manifest.OwnerRole || slices.Contains(perms, "*")}, appID: app.ID}
		if seen[c.key()] {
			return nil, invalid("%s's role %q is in the collection twice", app.Slug, it.Role)
		}
		seen[c.key()] = true
		out = append(out, c)
	}
	return out, nil
}

func checkCollectionText(name, description string) (string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 100 {
		return "", "", invalid("name is required (at most 100 characters)")
	}
	if len([]rune(description)) > 500 {
		return "", "", invalid("description: at most 500 characters")
	}
	return name, description, nil
}

func insertItems(ctx context.Context, tx pgx.Tx, tenantID, collectionID uuid.UUID, items []checkedItem) error {
	for _, it := range items {
		if _, err := tx.Exec(ctx, `INSERT INTO role_collection_item (tenant_id, collection_id, app_id, role, workspace_id)
			VALUES ($1, $2, $3, $4, $5)`, tenantID, collectionID, it.appID, it.Role, it.WorkspaceID); err != nil {
			return mapErr(err)
		}
	}
	return nil
}

// nameTaken turns the unique name's violation into a message.
func nameTaken(err error, name string) error {
	if errors.Is(err, ErrConflict) {
		return conflictf("a role collection named %q already exists", name)
	}
	return err
}

// CreateRoleCollection makes a collection. Nobody holds it yet.
func (s *Store) CreateRoleCollection(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewRoleCollection) (RoleCollection, error) {
	name, description, err := checkCollectionText(in.Name, in.Description)
	if err != nil {
		return RoleCollection{}, err
	}
	var out RoleCollection
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil { // the count below
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM role_collection WHERE tenant_id = $1`, tenantID).
			Scan(&n); err != nil {
			return err
		}
		if n >= MaxRoleCollections {
			return invalid("an organisation has at most %d role collections", MaxRoleCollections)
		}
		items, err := checkCollectionItems(ctx, tx, tenantID, in.Items)
		if err != nil {
			return err
		}
		if in.OnJoin && slices.ContainsFunc(items, func(it checkedItem) bool { return it.FullAccess }) {
			if err := refuseWhileSignupLink(ctx, tx, tenantID); err != nil {
				return err
			}
		}
		id, err := createCollection(ctx, tx, tenantID, name, description, in.OnJoin, items, nilIfZero(ActorFrom(ctx).ID))
		if err != nil {
			return err
		}
		if out, err = getCollection(ctx, tx, tenantID, id, false); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "role_collection.created", collectionTarget(tenantID, id), collectionAudit(out))
	})
	return out, err
}

// createCollection writes a collection and its roles.
func createCollection(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, name, description string, onJoin bool,
	items []checkedItem, by *uuid.UUID) (uuid.UUID, error) {
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return uuid.Nil, err
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO role_collection (id, tenant_id, name, description, on_join, version, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, tenantID, name, description, onJoin, v, by); err != nil {
		return uuid.Nil, nameTaken(mapErr(err), name)
	}
	return id, insertItems(ctx, tx, tenantID, id, items)
}

func collectionAudit(c RoleCollection) map[string]any {
	return map[string]any{"id": c.ID, "name": c.Name, "description": c.Description, "on_join": c.OnJoin,
		"items": c.Items, "version": c.Version}
}

// usableSignupLinkNames says whether a sign-up link that still works names the collection.
func usableSignupLinkNames(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID) (bool, error) {
	var named bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM signup_link WHERE tenant_id = $1 AND state = 'active'
		AND expires_at > now() AND used < max_uses AND collections ? $2::text)`, tenantID, id).Scan(&named)
	return named, err
}

// refuseWhileSignupLink refuses a collection given to everyone who joins that holds full access while a sign-up link
// works: whoever comes by the link would not get it.
func refuseWhileSignupLink(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	var usable bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM signup_link WHERE tenant_id = $1 AND state = 'active'
		AND expires_at > now() AND used < max_uses)`, tenantID).Scan(&usable); err != nil || !usable {
		return err
	}
	return invalid("this organisation has a sign-up link that works: a collection given to everyone who joins cannot " +
		"hold an app's owner role or a role that holds every permission; give such roles to people one by one, or " +
		"revoke the link")
}

// UpdateRoleCollection changes a collection (ifVersion, when not 0, must be its version). New roles reach everyone
// who holds it and removed ones go from everyone that nothing else gives them, in this transaction for up to
// CollectionInRequest people and CollectionWorkInRequest roles in all; above that the answer's State is applying and the
// worker finishes. A sign-up link that
// works and names the collection refuses an added role that is an app's owner role or holds "*"; any that works refuses
// a change of the roles or of on_join that leaves such a role in a collection given to everyone who joins.
func (s *Store) UpdateRoleCollection(ctx context.Context, sc Scope, tenantID, id uuid.UUID, p RoleCollectionPatch,
	ifVersion int64) (RoleCollection, error) {
	var out RoleCollection
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		cur, err := getCollection(ctx, tx, tenantID, id, true)
		if err != nil {
			return err
		}
		if ifVersion != 0 && ifVersion != cur.Version {
			return ErrVersion
		}
		name, description := cur.Name, cur.Description
		if p.Name != nil {
			name = *p.Name
		}
		if p.Description != nil {
			description = *p.Description
		}
		if name, description, err = checkCollectionText(name, description); err != nil {
			return err
		}
		onJoin := cur.OnJoin
		if p.OnJoin != nil {
			onJoin = *p.OnJoin
		}
		change := map[string]any{}
		state := cur.State
		full := slices.ContainsFunc(cur.Items, func(it RoleCollectionItem) bool { return it.FullAccess })
		if p.OnJoin != nil && p.Items == nil && onJoin && full {
			if err := refuseWhileSignupLink(ctx, tx, tenantID); err != nil {
				return err
			}
		}
		if p.Items != nil {
			items, err := checkCollectionItems(ctx, tx, tenantID, *p.Items)
			if err != nil {
				return err
			}
			had := map[string]bool{}
			for _, it := range cur.Items {
				had[itemKey(it)] = true
			}
			has := map[string]bool{}
			var added, removed []RoleCollectionItem
			for _, it := range items {
				has[itemKey(it.RoleCollectionItem)] = true
				if !had[itemKey(it.RoleCollectionItem)] {
					added = append(added, it.RoleCollectionItem)
				}
			}
			for _, it := range cur.Items {
				if !has[itemKey(it)] {
					removed = append(removed, it)
				}
			}
			if slices.ContainsFunc(added, func(it RoleCollectionItem) bool { return it.FullAccess }) {
				named, err := usableSignupLinkNames(ctx, tx, tenantID, id)
				if err != nil {
					return err
				}
				if named {
					return invalid("a sign-up link gives this collection: it cannot hold an app's owner role or a " +
						"role that holds every permission; give such roles to people one by one")
				}
			}
			if onJoin && slices.ContainsFunc(items, func(it checkedItem) bool { return it.FullAccess }) {
				if err := refuseWhileSignupLink(ctx, tx, tenantID); err != nil {
					return err
				}
			}
			if len(added)+len(removed) > 0 {
				change["added"], change["removed"] = nonNilSlice(added), nonNilSlice(removed)
				if _, err := tx.Exec(ctx, `DELETE FROM role_collection_item WHERE tenant_id = $1 AND collection_id = $2`,
					tenantID, id); err != nil {
					return err
				}
				if err := insertItems(ctx, tx, tenantID, id, items); err != nil {
					return err
				}
				affected, err := collectionAffected(ctx, tx, tenantID, id)
				if err != nil {
					return err
				}
				change["people"] = len(affected)
				roles := len(added) + len(removed)
				if cur.State == "applying" {
					roles = MaxCollectionItems // and what the worker has left of earlier changes
				}
				if !inRequest(len(affected), roles) {
					state = "applying"
				} else {
					if err := reconcileCollections(ctx, tx, tenantID, affected); err != nil {
						return err
					}
					state = "ready" // everyone it concerns is in line now, whatever the worker had left
				}
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE role_collection SET name = $3, description = $4, on_join = $5, state = $6,
			version = $7, updated_at = now() WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, name, description, onJoin, state, v); err != nil {
			return nameTaken(mapErr(err), name)
		}
		if out, err = getCollection(ctx, tx, tenantID, id, false); err != nil {
			return err
		}
		data := collectionAudit(out)
		for k, v := range change {
			data[k] = v
		}
		return audit(ctx, tx, tenantID, "role_collection.updated", collectionTarget(tenantID, id), data)
	})
	return out, err
}

func itemKey(it RoleCollectionItem) string {
	ws := ""
	if it.WorkspaceID != nil {
		ws = it.WorkspaceID.String()
	}
	return it.App + "/" + it.Role + "/" + ws
}

// DeleteRoleCollection deletes a collection: everyone who held it loses the roles it gave that nothing else gives
// them. Refused (ErrConflict) while a pending invitation or a sign-up link that works names it. For more than one
// transaction handles (inRequest) it takes several transactions, CollectionBatch people each, within this call: the first
// takes the roles and holders out of the collection and marks it applying, so that if the call stops half way the
// worker finishes the revocations and an empty collection is left, to be deleted again.
func (s *Store) DeleteRoleCollection(ctx context.Context, sc Scope, tenantID, id uuid.UUID) error {
	sc = sc.InTenant(tenantID)
	var affected []uuid.UUID
	var name string
	done := false
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		cur, err := getCollection(ctx, tx, tenantID, id, true)
		if err != nil {
			return err
		}
		name = cur.Name
		var invited bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invitation WHERE tenant_id = $1 AND state = 'pending'
			AND expires_at > now() AND collections ? $2::text)`, tenantID, id).Scan(&invited); err != nil {
			return err
		}
		linked, err := usableSignupLinkNames(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		if invited || linked {
			return conflictf("a pending invitation or a sign-up link that works gives the role collection %q; "+
				"revoke it or take the collection out of it first", cur.Name)
		}
		if affected, err = collectionAffected(ctx, tx, tenantID, id); err != nil {
			return err
		}
		for _, q := range []string{`DELETE FROM role_collection_item WHERE tenant_id = $1 AND collection_id = $2`,
			`DELETE FROM role_collection_assignment WHERE tenant_id = $1 AND collection_id = $2`} {
			if _, err := tx.Exec(ctx, q, tenantID, id); err != nil {
				return err
			}
		}
		if inRequest(len(affected), len(cur.Items)) {
			if err := reconcileCollections(ctx, tx, tenantID, affected); err != nil {
				return err
			}
			done = true
			return finishDelete(ctx, tx, tenantID, id, name, len(affected))
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE role_collection SET state = 'applying', on_join = false, version = $3,
			updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenantID, id, v)
		return err
	})
	if err != nil || done {
		return err
	}
	if err := s.reconcileInBatches(ctx, sc, tenantID, affected); err != nil {
		return err
	}
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		// a grant made since by a holder reconciled in an earlier batch cannot exist (nothing is left to want one),
		// but records left by an interrupted run of the worker are reconciled here
		left, err := collectionAffected(ctx, tx, tenantID, id)
		if err != nil {
			return err
		}
		if err := reconcileCollections(ctx, tx, tenantID, left); err != nil {
			return err
		}
		return finishDelete(ctx, tx, tenantID, id, name, len(affected))
	})
}

func finishDelete(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, name string, people int) error {
	tag, err := tx.Exec(ctx, `DELETE FROM role_collection WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return audit(ctx, tx, tenantID, "role_collection.deleted", collectionTarget(tenantID, id),
		map[string]any{"id": id, "name": name, "people": people})
}

// reconcileInBatches reconciles people CollectionBatch at a time, one transaction each.
func (s *Store) reconcileInBatches(ctx context.Context, sc Scope, tenantID uuid.UUID, users []uuid.UUID) error {
	for len(users) > 0 {
		n := min(CollectionBatch, len(users))
		batch := users[:n]
		users = users[n:]
		if err := s.tx(ctx, sc, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, tenantID); err != nil {
				return err
			}
			return reconcileCollections(ctx, tx, tenantID, batch)
		}); err != nil {
			return err
		}
	}
	return nil
}

// AssignRoleCollection gives a collection to an active member (userID) or a directory group (group, named as group
// mappings name groups). source is manual from the API. applying is true when the group has more
// members than one transaction handles (inRequest): the worker makes their grants.
func (s *Store) AssignRoleCollection(ctx context.Context, sc Scope, tenantID, id, userID uuid.UUID, group, source string) (
	out RoleCollectionAssignment, applying bool, err error) {
	if (userID == uuid.Nil) == (group == "") {
		return out, false, invalid("give user_id or group")
	}
	if group != "" {
		if err := checkGroupName(group); err != nil {
			return out, false, invalid("group: at most 256 characters")
		}
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		c, err := getCollection(ctx, tx, tenantID, id, true)
		if err != nil {
			return err
		}
		var users []uuid.UUID
		subject := "group"
		var uid *uuid.UUID
		var groupName *string
		if userID != uuid.Nil {
			m, err := getMember(ctx, tx, tenantID, userID, false)
			if err != nil || m.Status != "active" || m.Kind != "human" {
				return invalid("the user is not an active member of this organisation")
			}
			subject, uid, users = "user", &userID, []uuid.UUID{userID}
		} else {
			groupName = &group
			if users, err = membersOfMappedGroups(ctx, tx, tenantID, group); err != nil {
				return err
			}
		}
		aid := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO role_collection_assignment (id, tenant_id, collection_id, subject, user_id,
			group_name, source, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			aid, tenantID, id, subject, uid, groupName, source, nilIfZero(ActorFrom(ctx).ID)); err != nil {
			if errors.Is(mapErr(err), ErrConflict) {
				return conflictf("the role collection %q is already given to them", c.Name)
			}
			return mapErr(err)
		}
		if applying, err = applyToPeople(ctx, tx, tenantID, c, users); err != nil {
			return err
		}
		if out, err = getAssignment(ctx, tx, tenantID, id, aid); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "role_collection.assigned", collectionTarget(tenantID, id),
			map[string]any{"id": id, "name": c.Name, "assignment_id": aid, "subject": subject, "user_id": uid,
				"group": groupName, "source": source, "people": len(users), "applying": applying})
	})
	return out, applying, err
}

// MaxAssignPeople is how many people AssignCollectionMany takes by id.
const MaxAssignPeople = 1000

// CollectionAssigned is what AssignCollectionMany did: how many people were given the collection, and how many had been
// given it already.
type CollectionAssigned struct {
	Assigned int `json:"assigned"`
	Already  int `json:"already"`
}

// AssignCollectionMany gives a collection to several active members in one transaction: to everyone or to no one. With
// all, to every active member there is. People who were given it already are left as they are, so that a request whose
// answer was lost can be sent again. applying as for AssignRoleCollection.
func (s *Store) AssignCollectionMany(ctx context.Context, sc Scope, tenantID, id uuid.UUID, users []uuid.UUID, all bool) (
	out CollectionAssigned, applying bool, err error) {
	if all == (len(users) > 0) || len(users) > MaxAssignPeople {
		return out, false, invalid("give user_ids (1 to %d people) or all_members", MaxAssignPeople)
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, applying, err = assignCollectionMany(ctx, tx, tenantID, id, users, all)
		return err
	})
	return out, applying, err
}

// assignCollectionMany is AssignCollectionMany in the caller's transaction, under the tenant's lock.
func assignCollectionMany(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, users []uuid.UUID, all bool) (
	out CollectionAssigned, applying bool, err error) {
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return out, applying, err
	}
	c, err := getCollection(ctx, tx, tenantID, id, true)
	if err != nil {
		return out, applying, err
	}
	rows, err := tx.Query(ctx, `SELECT m.user_id, EXISTS (SELECT 1 FROM role_collection_assignment a
			WHERE a.collection_id = $2 AND a.user_id = m.user_id AND a.subject = 'user')
		FROM membership m JOIN app_user u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.status = 'active' AND u.kind = 'human' AND ($3 OR m.user_id = ANY($4))
		ORDER BY m.user_id`, tenantID, id, all, users)
	if err != nil {
		return out, applying, err
	}
	var added, assignments []uuid.UUID
	var user uuid.UUID
	var has bool
	if _, err := pgx.ForEachRow(rows, []any{&user, &has}, func() error {
		if has {
			out.Already++
			return nil
		}
		added, assignments = append(added, user), append(assignments, ids.New())
		return nil
	}); err != nil {
		return out, applying, err
	}
	out.Assigned = len(added)
	if !all {
		asked := map[uuid.UUID]bool{}
		for _, u := range users {
			asked[u] = true
		}
		if missing := len(asked) - out.Assigned - out.Already; missing > 0 {
			return out, applying, invalid("%d of the people are not active members of this organisation; nobody was given the collection", missing)
		}
	}
	if len(added) == 0 {
		return out, applying, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO role_collection_assignment (id, tenant_id, collection_id, subject, user_id,
			source, created_by)
		SELECT x.id, $1, $2, 'user', x.user_id, 'manual', $3 FROM unnest($4::uuid[], $5::uuid[]) AS x(id, user_id)`,
		tenantID, id, nilIfZero(ActorFrom(ctx).ID), assignments, added); err != nil {
		return out, applying, mapErr(err)
	}
	if applying, err = applyToPeople(ctx, tx, tenantID, c, added); err != nil {
		return out, applying, err
	}
	data := map[string]any{"id": id, "name": c.Name, "subject": "user", "source": "manual", "people": len(added),
		"all_members": all, "applying": applying}
	if !all { // at most MaxAssignPeople; with all, the assignments say who
		data["user_ids"] = added
	}
	return out, applying, audit(ctx, tx, tenantID, "role_collection.assigned", collectionTarget(tenantID, id), data)
}

// applyToPeople reconciles the people a change of the collection concerns now, or marks the collection applying for
// the worker when that is more than one transaction handles (inRequest).
func applyToPeople(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, c RoleCollection, users []uuid.UUID) (bool, error) {
	if inRequest(len(users), len(c.Items)) {
		return false, reconcileCollections(ctx, tx, tenantID, users)
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE role_collection SET state = 'applying', version = $3, updated_at = now()
		WHERE tenant_id = $1 AND id = $2`, tenantID, c.ID, v)
	return true, err
}

func getAssignment(ctx context.Context, tx pgx.Tx, tenantID, collectionID, id uuid.UUID) (RoleCollectionAssignment, error) {
	var a RoleCollectionAssignment
	err := tx.QueryRow(ctx, `SELECT a.id, a.collection_id, a.subject, a.user_id, u.email, u.display_name,
			coalesce(a.group_name, ''), a.source, a.created_by, a.created_at
		FROM role_collection_assignment a LEFT JOIN app_user u ON u.id = a.user_id
		WHERE a.tenant_id = $1 AND a.collection_id = $2 AND a.id = $3`, tenantID, collectionID, id).
		Scan(&a.ID, &a.CollectionID, &a.Subject, &a.UserID, &a.Email, &a.DisplayName, &a.Group, &a.Source,
			&a.CreatedBy, &a.CreatedAt)
	return a, mapErr(err)
}

// UnassignRoleCollection takes a collection back from a member or a group: they lose the roles it gave that nothing
// else gives them. applying as for AssignRoleCollection.
func (s *Store) UnassignRoleCollection(ctx context.Context, sc Scope, tenantID, id, assignmentID uuid.UUID) (applying bool, err error) {
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		c, err := getCollection(ctx, tx, tenantID, id, true)
		if err != nil {
			return err
		}
		a, err := getAssignment(ctx, tx, tenantID, id, assignmentID)
		if err != nil {
			return err
		}
		var users []uuid.UUID
		if a.UserID != nil {
			users = []uuid.UUID{*a.UserID}
		} else if users, err = membersOfMappedGroups(ctx, tx, tenantID, a.Group); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM role_collection_assignment WHERE tenant_id = $1 AND id = $2`,
			tenantID, assignmentID); err != nil {
			return err
		}
		if applying, err = applyToPeople(ctx, tx, tenantID, c, users); err != nil {
			return err
		}
		var group *string
		if a.Group != "" {
			group = &a.Group
		}
		return audit(ctx, tx, tenantID, "role_collection.unassigned", collectionTarget(tenantID, id),
			map[string]any{"id": id, "name": c.Name, "assignment_id": a.ID, "subject": a.Subject, "user_id": a.UserID,
				"group": group, "people": len(users), "applying": applying})
	})
	return applying, err
}

// ApplyRoleCollections brings in line the grants of collections whose change went to the background (state applying),
// CollectionBatch people per transaction, and marks each ready once a whole pass ran without the collection changing
// again. It returns how many it finished. The worker that holds the leader lock calls it (internal/access).
func (s *Store) ApplyRoleCollections(ctx context.Context) (int, error) {
	type pending struct {
		tenant, id uuid.UUID
		version    int64
	}
	var list []pending
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT tenant_id, id, version FROM role_collection WHERE state = 'applying'
			ORDER BY updated_at LIMIT 20`)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
			var p pending
			return p, r.Scan(&p.tenant, &p.id, &p.version)
		})
		return err
	})
	if err != nil {
		return 0, err
	}
	ctx = WithActor(LongWork(ctx), Actor{Kind: "system", Email: "role-collections"})
	finished := 0
	var errs []error
	for _, p := range list {
		sc := Scope{Operator: true}.InTenant(p.tenant)
		version := p.version
		for pass := 0; pass < 5; pass++ {
			var users []uuid.UUID
			if err := s.tx(ctx, sc, func(tx pgx.Tx) error {
				var err error
				users, err = collectionAffected(ctx, tx, p.tenant, p.id)
				return err
			}); err != nil {
				errs = append(errs, err)
				break
			}
			if err := s.reconcileInBatches(ctx, sc, p.tenant, users); err != nil {
				errs = append(errs, fmt.Errorf("role collection %s of tenant %s: %w", p.id, p.tenant, err))
				break
			}
			var ready bool
			if err := s.tx(ctx, sc, func(tx pgx.Tx) error {
				err := tx.QueryRow(ctx, `UPDATE role_collection SET state = 'ready' WHERE tenant_id = $1 AND id = $2
					AND version = $3 AND state = 'applying' RETURNING true`, p.tenant, p.id, version).Scan(&ready)
				if errors.Is(err, pgx.ErrNoRows) {
					// changed meanwhile, or deleted: another pass on what it is now
					err = tx.QueryRow(ctx, `SELECT version FROM role_collection WHERE tenant_id = $1 AND id = $2
						AND state = 'applying'`, p.tenant, p.id).Scan(&version)
					if errors.Is(err, pgx.ErrNoRows) {
						ready, err = true, nil
					}
				}
				return err
			}); err != nil {
				errs = append(errs, err)
				break
			}
			if ready {
				finished++
				break
			}
		}
	}
	return finished, errors.Join(errs...)
}

// --- a member's access ------------------------------------------------------------------------------------------

// MemberAccess is a member's access to apps, and where each role comes from (screen R3).
type MemberAccess struct {
	UserID      uuid.UUID        `json:"user_id"`
	Collections []HeldCollection `json:"collections"`
	Apps        []AppAccess      `json:"apps"`
}

// HeldCollection is a collection a member holds: AssignmentID is their own assignment (absent when held through
// groups only); Groups are the directory groups it reaches them through.
type HeldCollection struct {
	ID           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	AssignmentID *uuid.UUID `json:"assignment_id,omitempty"`
	Groups       []string   `json:"groups"`
}

// AppAccess is a member's roles in one app.
type AppAccess struct {
	App   string       `json:"app"`
	Name  string       `json:"name"`
	Roles []RoleAccess `json:"roles"`
}

// RoleAccess is one role in effect: GrantID is absent for the owner role an owner holds without a grant.
type RoleAccess struct {
	Role        string        `json:"role"`
	WorkspaceID *uuid.UUID    `json:"workspace_id"`
	GrantID     *uuid.UUID    `json:"grant_id,omitempty"`
	Sources     []GrantSource `json:"sources"`
}

// GetMemberAccess returns a member's collections and, per app enabled in the tenant, the roles in effect with their
// sources.
func (s *Store) GetMemberAccess(ctx context.Context, sc Scope, tenantID, userID uuid.UUID) (MemberAccess, error) {
	out := MemberAccess{UserID: userID, Collections: []HeldCollection{}, Apps: []AppAccess{}}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		m, err := getMember(ctx, tx, tenantID, userID, false)
		if err != nil {
			return err
		}
		if m.Status == "removed" {
			return ErrNotFound
		}
		// the collections, and how they reach the person
		rows, err := tx.Query(ctx, `SELECT c.id, c.name,
				(SELECT a.id FROM role_collection_assignment a WHERE a.tenant_id = c.tenant_id AND a.collection_id = c.id
					AND a.subject = 'user' AND a.user_id = $2),
				coalesce((SELECT array_agg(DISTINCT mp.group_name ORDER BY mp.group_name)
					FROM role_collection_assignment mp
					JOIN scim_group g ON g.tenant_id = mp.tenant_id AND `+scimGroupMatches+`
					JOIN scim_group_member gm ON gm.tenant_id = g.tenant_id AND gm.group_id = g.id AND gm.user_id = $2
					WHERE mp.tenant_id = c.tenant_id AND mp.collection_id = c.id AND mp.subject = 'group'), '{}')
			FROM role_collection c
			WHERE c.tenant_id = $1 AND c.id IN (SELECT h.collection_id FROM (`+collectionHolders("= $2")+`) h)
			ORDER BY lower(c.name), c.id`, tenantID, userID)
		if err != nil {
			return err
		}
		if out.Collections, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (HeldCollection, error) {
			var h HeldCollection
			return h, r.Scan(&h.ID, &h.Name, &h.AssignmentID, &h.Groups)
		}); err != nil {
			return err
		}
		viaGroup := map[uuid.UUID]string{} // collections held through a group only: the first group
		for _, h := range out.Collections {
			if h.AssignmentID == nil && len(h.Groups) > 0 {
				viaGroup[h.ID] = h.Groups[0]
			}
		}
		implicit, err := implicitRole(ctx, tx, tenantID, m.TenantRole)
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT a.slug, a.name, coalesce(a.manifest->>'owner_role', '') FROM tenant_app ta
			JOIN app a ON a.id = ta.app_id AND a.status = 'active'
			WHERE ta.tenant_id = $1 AND ta.status = 'enabled' ORDER BY lower(a.name), a.slug`, tenantID)
		if err != nil {
			return err
		}
		type app struct{ slug, name, owner string }
		apps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (app, error) {
			var a app
			return a, r.Scan(&a.slug, &a.name, &a.owner)
		})
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT `+grantCols+` FROM role_grant g JOIN app a ON a.id = g.app_id
			WHERE g.tenant_id = $1 AND g.subject_type = 'user' AND g.subject_id = $2 AND g.status = 'active'
			ORDER BY a.slug, g.role, g.workspace_id NULLS FIRST`, tenantID, userID)
		if err != nil {
			return err
		}
		grants, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Grant, error) { return scanGrant(r) })
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(grants)) // never nil, which would ask for the whole organisation's
		for i, g := range grants {
			ids[i] = g.ID
		}
		sources, err := grantSources(ctx, tx, tenantID, ids)
		if err != nil {
			return err
		}
		for _, a := range apps {
			acc := AppAccess{App: a.slug, Name: a.name, Roles: []RoleAccess{}}
			ownerHeld := false
			for _, g := range grants {
				if g.AppSlug != a.slug {
					continue
				}
				id := g.ID
				ra := RoleAccess{Role: g.Role, WorkspaceID: g.WorkspaceID, GrantID: &id, Sources: sources.of(g.ID)}
				for i, src := range ra.Sources {
					if src.Kind == "collection" && src.CollectionID != nil {
						ra.Sources[i].Group = viaGroup[*src.CollectionID]
					}
				}
				if implicit && g.Role == a.owner && g.WorkspaceID == nil {
					ownerHeld = true
					ra.Sources = append(ra.Sources, GrantSource{Kind: "owner"})
				}
				acc.Roles = append(acc.Roles, ra)
			}
			if implicit && a.owner != "" && !ownerHeld {
				acc.Roles = append(acc.Roles, RoleAccess{Role: a.owner, Sources: []GrantSource{{Kind: "owner"}}})
			}
			if len(acc.Roles) > 0 {
				out.Apps = append(out.Apps, acc)
			}
		}
		return nil
	})
	return out, err
}
