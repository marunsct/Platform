// SPDX-License-Identifier: Apache-2.0

package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// SCIMGroup is a group the tenant's identity provider pushed. Members are provisioned users of the tenant.
type SCIMGroup struct {
	ID          uuid.UUID
	TenantID    uuid.UUID
	DisplayName string
	ExternalID  *string
	Members     []SCIMRef // nil when not loaded
	Version     int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const scimGroupCols = `g.id, g.tenant_id, g.display_name, g.external_id, g.version, g.created_at, g.updated_at`

func scanSCIMGroup(row pgx.Row) (SCIMGroup, error) {
	var g SCIMGroup
	err := row.Scan(&g.ID, &g.TenantID, &g.DisplayName, &g.ExternalID, &g.Version, &g.CreatedAt, &g.UpdatedAt)
	return g, mapErr(err)
}

func scimGroupTarget(tenantID, id uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/scim/groups/" + id.String()
}

func scimMembersOf(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, groups []SCIMGroup) error {
	if len(groups) == 0 {
		return nil
	}
	idx := map[uuid.UUID]int{}
	gids := make([]uuid.UUID, len(groups))
	for i, g := range groups {
		idx[g.ID], gids[i] = i, g.ID
		groups[i].Members = []SCIMRef{}
	}
	rows, err := tx.Query(ctx, `SELECT m.group_id, u.user_id, coalesce(u.display_name, u.user_name)
		FROM scim_group_member m JOIN scim_user u ON u.tenant_id = m.tenant_id AND u.user_id = m.user_id
		WHERE m.tenant_id = $1 AND m.group_id = ANY($2) ORDER BY lower(u.user_name)`, tenantID, gids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var gid uuid.UUID
		var ref SCIMRef
		if err := rows.Scan(&gid, &ref.ID, &ref.Display); err != nil {
			return err
		}
		groups[idx[gid]].Members = append(groups[idx[gid]].Members, ref)
	}
	return rows.Err()
}

func getSCIMGroup(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, members, lock bool) (SCIMGroup, error) {
	q := `SELECT ` + scimGroupCols + ` FROM scim_group g WHERE g.tenant_id = $1 AND g.id = $2`
	if lock {
		q += ` FOR UPDATE`
	}
	g, err := scanSCIMGroup(tx.QueryRow(ctx, q, tenantID, id))
	if err != nil || !members {
		return g, err
	}
	list := []SCIMGroup{g}
	err = scimMembersOf(ctx, tx, tenantID, list)
	return list[0], err
}

// GetSCIMGroup reads a group, with its members when members is set.
func (s *Store) GetSCIMGroup(ctx context.Context, tenantID, id uuid.UUID, members bool) (SCIMGroup, error) {
	var out SCIMGroup
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) (err error) {
		out, err = getSCIMGroup(ctx, tx, tenantID, id, members, false)
		return err
	})
	return out, err
}

var scimGroupFilterCols = map[string]string{
	"id":          `g.id = $%d`,
	"displayname": `lower(g.display_name) = lower($%d)`,
	"externalid":  `g.external_id = $%d`,
}

// ListSCIMGroups returns one page of the tenant's groups matching q, oldest first, and how many match.
func (s *Store) ListSCIMGroups(ctx context.Context, tenantID uuid.UUID, q SCIMQuery, members bool) ([]SCIMGroup, int, error) {
	args := []any{tenantID}
	where, err := whereSCIM(q.Conds, scimGroupFilterCols, &args)
	if err != nil {
		return nil, 0, err
	}
	var out []SCIMGroup
	var total int
	err = s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM scim_group g WHERE g.tenant_id = $1 AND `+where, args...).
			Scan(&total); err != nil {
			return err
		}
		if q.Limit <= 0 {
			out = []SCIMGroup{}
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT `+scimGroupCols+` FROM scim_group g WHERE g.tenant_id = $1 AND `+where+
			fmt.Sprintf(` ORDER BY g.created_at, g.id OFFSET %d LIMIT %d`, q.Offset, q.Limit), args...)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SCIMGroup, error) { return scanSCIMGroup(r) }); err != nil {
			return err
		}
		if members {
			return scimMembersOf(ctx, tx, tenantID, out)
		}
		return nil
	})
	return out, total, err
}

func checkGroupName(name string) error {
	if strings.TrimSpace(name) == "" || len(name) > 256 {
		return invalid("displayName is required (at most 256 characters)")
	}
	return nil
}

// checkSCIMMembers makes sure every member is a provisioned user of the tenant.
func checkSCIMMembers(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, members []uuid.UUID) error {
	if len(members) == 0 {
		return nil
	}
	var missing []string
	rows, err := tx.Query(ctx, `SELECT x::text FROM unnest($2::uuid[]) x WHERE NOT EXISTS
		(SELECT 1 FROM scim_user u WHERE u.tenant_id = $1 AND u.user_id = x)`, tenantID, members)
	if err != nil {
		return err
	}
	if missing, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	if len(missing) > 0 {
		return invalid("members must be users provisioned in this tenant; unknown: %s", strings.Join(missing, ", "))
	}
	return nil
}

// SCIMGroupMember is one person in a SCIM group, as the change event `matura.scim_group.member_added` (or
// `_removed`) carries it. These events are for the OpenFGA syncer (group#member tuples); apps do not get them.
type SCIMGroupMember struct {
	TenantID uuid.UUID `json:"tenant_id"`
	GroupID  uuid.UUID `json:"group_id"`
	UserID   uuid.UUID `json:"user_id"`
}

// emitGroupMembers records membership changes in the outbox.
func emitGroupMembers(ctx context.Context, tx pgx.Tx, tenantID, groupID uuid.UUID, users []uuid.UUID, added bool) error {
	typ := "scim_group.member_removed"
	if added {
		typ = "scim_group.member_added"
	}
	for _, uid := range users {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if err := emit(ctx, tx, v, tenantID, typ, scimGroupTarget(tenantID, groupID)+"/members/"+uid.String(),
			SCIMGroupMember{TenantID: tenantID, GroupID: groupID, UserID: uid}); err != nil {
			return err
		}
	}
	return nil
}

func memberIDs(refs []SCIMRef) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(refs))
	seen := map[uuid.UUID]bool{}
	for _, r := range refs {
		if !seen[r.ID] {
			seen[r.ID] = true
			out = append(out, r.ID)
		}
	}
	return out
}

// CreateSCIMGroup adds a group with its members and grants the roles mapped to its name.
func (s *Store) CreateSCIMGroup(ctx context.Context, in SCIMGroup) (SCIMGroup, error) {
	if err := checkGroupName(in.DisplayName); err != nil {
		return SCIMGroup{}, err
	}
	tid := in.TenantID
	var out SCIMGroup
	err := s.tx(ctx, Scope{TenantID: tid}, func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tid); err != nil { // the reconciler's lock, before any row
			return err
		}
		members := memberIDs(in.Members)
		if err := checkSCIMMembers(ctx, tx, tid, members); err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO scim_group (id, tenant_id, display_name, external_id, version)
			VALUES ($1, $2, $3, $4, $5)`, id, tid, in.DisplayName, in.ExternalID, v); err != nil {
			return mapErr(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO scim_group_member (tenant_id, group_id, user_id)
			SELECT $1, $2, unnest($3::uuid[])`, tid, id, members); err != nil {
			return mapErr(err)
		}
		if err := emitGroupMembers(ctx, tx, tid, id, members, true); err != nil {
			return err
		}
		if err := reconcileGroupGrants(ctx, tx, tid, members); err != nil {
			return err
		}
		if out, err = getSCIMGroup(ctx, tx, tid, id, true, false); err != nil {
			return err
		}
		return audit(ctx, tx, tid, "scim.group_created", scimGroupTarget(tid, id), map[string]any{
			"display_name": out.DisplayName, "external_id": out.ExternalID, "members": len(members)})
	})
	return out, err
}

// ReplaceSCIMGroup sets a group's name, external id and members (PUT, or PATCH after it is applied) and grants or
// revokes mapped roles for the people affected. A replacement that changes nothing keeps the version.
func (s *Store) ReplaceSCIMGroup(ctx context.Context, in SCIMGroup, ifVersion int64) (SCIMGroup, error) {
	if err := checkGroupName(in.DisplayName); err != nil {
		return SCIMGroup{}, err
	}
	tid := in.TenantID
	var out SCIMGroup
	err := s.tx(ctx, Scope{TenantID: tid}, func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tid); err != nil { // the reconciler's lock, before the group's row
			return err
		}
		cur, err := getSCIMGroup(ctx, tx, tid, in.ID, true, true)
		if err != nil {
			return err
		}
		if ifVersion != 0 && cur.Version != ifVersion {
			return ErrVersion
		}
		want := memberIDs(in.Members)
		if err := checkSCIMMembers(ctx, tx, tid, want); err != nil {
			return err
		}
		had := map[uuid.UUID]bool{}
		for _, m := range cur.Members {
			had[m.ID] = true
		}
		keep := map[uuid.UUID]bool{}
		var added, removed []uuid.UUID
		for _, id := range want {
			keep[id] = true
			if !had[id] {
				added = append(added, id)
			}
		}
		for id := range had {
			if !keep[id] {
				removed = append(removed, id)
			}
		}
		renamed := cur.DisplayName != in.DisplayName
		rekeyed := !eqPtr(cur.ExternalID, in.ExternalID)
		if !renamed && !rekeyed && len(added) == 0 && len(removed) == 0 {
			out = cur
			return nil
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE scim_group SET display_name = $3, external_id = $4, version = $5,
			updated_at = now() WHERE tenant_id = $1 AND id = $2`, tid, in.ID, in.DisplayName, in.ExternalID, v); err != nil {
			return mapErr(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM scim_group_member WHERE tenant_id = $1 AND group_id = $2
			AND user_id = ANY($3)`, tid, in.ID, removed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO scim_group_member (tenant_id, group_id, user_id)
			SELECT $1, $2, unnest($3::uuid[])`, tid, in.ID, added); err != nil {
			return mapErr(err)
		}
		if err := emitGroupMembers(ctx, tx, tid, in.ID, added, true); err != nil {
			return err
		}
		if err := emitGroupMembers(ctx, tx, tid, in.ID, removed, false); err != nil {
			return err
		}
		affected := append(append([]uuid.UUID{}, added...), removed...)
		if renamed || rekeyed { // a mapping may name either
			affected = append(affected, want...)
		}
		if err := reconcileGroupGrants(ctx, tx, tid, affected); err != nil {
			return err
		}
		if out, err = getSCIMGroup(ctx, tx, tid, in.ID, true, false); err != nil {
			return err
		}
		return audit(ctx, tx, tid, "scim.group_updated", scimGroupTarget(tid, in.ID), map[string]any{
			"display_name": out.DisplayName, "external_id": out.ExternalID, "added": added, "removed": removed})
	})
	return out, err
}

// ChangeSCIMGroupMembers adds people to a group and removes others, whatever the group's other members are, and grants
// or revokes mapped roles for those whose membership changed. Adding a member again, or removing someone who is not
// one, is nothing; a change of nothing keeps the version. The group is returned without its members.
func (s *Store) ChangeSCIMGroupMembers(ctx context.Context, tenantID, id uuid.UUID, add, remove []uuid.UUID, ifVersion int64) (SCIMGroup, error) {
	var out SCIMGroup
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before the group's row
			return err
		}
		var err error
		if out, err = getSCIMGroup(ctx, tx, tenantID, id, false, true); err != nil {
			return err
		}
		if ifVersion != 0 && out.Version != ifVersion {
			return ErrVersion
		}
		if err := checkSCIMMembers(ctx, tx, tenantID, add); err != nil {
			return err
		}
		changed := func(q string, users []uuid.UUID) ([]uuid.UUID, error) {
			if len(users) == 0 {
				return nil, nil
			}
			rows, err := tx.Query(ctx, q, tenantID, id, users)
			if err != nil {
				return nil, err
			}
			list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			return list, mapErr(err)
		}
		added, err := changed(`INSERT INTO scim_group_member (tenant_id, group_id, user_id)
			SELECT $1, $2, unnest($3::uuid[]) ON CONFLICT DO NOTHING RETURNING user_id`, add)
		if err != nil {
			return err
		}
		removed, err := changed(`DELETE FROM scim_group_member WHERE tenant_id = $1 AND group_id = $2
			AND user_id = ANY($3) RETURNING user_id`, remove)
		if err != nil || len(added)+len(removed) == 0 {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE scim_group SET version = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2`,
			tenantID, id, v); err != nil {
			return err
		}
		if err := emitGroupMembers(ctx, tx, tenantID, id, added, true); err != nil {
			return err
		}
		if err := emitGroupMembers(ctx, tx, tenantID, id, removed, false); err != nil {
			return err
		}
		if err := reconcileGroupGrants(ctx, tx, tenantID, slices.Concat(added, removed)); err != nil {
			return err
		}
		if out, err = getSCIMGroup(ctx, tx, tenantID, id, false, false); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "scim.group_updated", scimGroupTarget(tenantID, id), map[string]any{
			"display_name": out.DisplayName, "external_id": out.ExternalID, "added": added, "removed": removed})
	})
	return out, err
}

// DeleteSCIMGroup removes a group; its members lose the roles it gave them.
func (s *Store) DeleteSCIMGroup(ctx context.Context, tenantID, id uuid.UUID, ifVersion int64) error {
	return s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before the group's row
			return err
		}
		cur, err := getSCIMGroup(ctx, tx, tenantID, id, true, true)
		if err != nil {
			return err
		}
		if ifVersion != 0 && cur.Version != ifVersion {
			return ErrVersion
		}
		if _, err := tx.Exec(ctx, `DELETE FROM scim_group WHERE tenant_id = $1 AND id = $2`, tenantID, id); err != nil {
			return err
		}
		if err := emitGroupMembers(ctx, tx, tenantID, id, memberIDs(cur.Members), false); err != nil {
			return err
		}
		if err := reconcileGroupGrants(ctx, tx, tenantID, memberIDs(cur.Members)); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "scim.group_deleted", scimGroupTarget(tenantID, id), map[string]any{
			"display_name": cur.DisplayName, "members": len(cur.Members)})
	})
}

// --- group-to-role mappings ---------------------------------------------------------------------------------------

// SCIMGroupMapping gives members of a SCIM group the app role Role for the whole tenant. Group names it by display
// name (ignoring case), or by its externalId or id, which stay when the identity provider renames the group
// (scimGroupMatches).
//
// A group may be mapped to a role collection instead (CollectionID, Collection: its name; App and Role empty): that is
// the collection's assignment to the group (role_collection_assignment, subject group, source directory), whose id is
// the mapping's, made and removed through these routes or the collection's.
type SCIMGroupMapping struct {
	ID           uuid.UUID  `json:"id"`
	TenantID     uuid.UUID  `json:"tenant_id"`
	Group        string     `json:"group"`
	App          string     `json:"app,omitempty"`
	Role         string     `json:"role,omitempty"`
	CollectionID *uuid.UUID `json:"collection_id,omitempty"`
	Collection   string     `json:"collection,omitempty"`
	Version      int64      `json:"version"`
	CreatedAt    time.Time  `json:"created_at"`
}

const scimMappingCols = `mp.id, mp.tenant_id, mp.group_name, a.slug, mp.role, mp.version, mp.created_at`

func scanSCIMMapping(row pgx.Row) (SCIMGroupMapping, error) {
	var m SCIMGroupMapping
	err := row.Scan(&m.ID, &m.TenantID, &m.Group, &m.App, &m.Role, &m.Version, &m.CreatedAt)
	return m, mapErr(err)
}

func scimMappingTarget(m SCIMGroupMapping) string {
	return "tenants/" + m.TenantID.String() + "/scim/group-mappings/" + m.ID.String()
}

// ListSCIMGroupMappings lists the tenant's mappings by group name: to app roles, then to role collections.
func (s *Store) ListSCIMGroupMappings(ctx context.Context, sc Scope, tenantID uuid.UUID) ([]SCIMGroupMapping, error) {
	var out []SCIMGroupMapping
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+scimMappingCols+`, NULL::uuid, '' FROM scim_group_mapping mp
				JOIN app a ON a.id = mp.app_id WHERE mp.tenant_id = $1
			UNION ALL
			SELECT x.id, x.tenant_id, x.group_name, '', '', 0, x.created_at, c.id, c.name
			FROM role_collection_assignment x
			JOIN role_collection c ON c.tenant_id = x.tenant_id AND c.id = x.collection_id
			WHERE x.tenant_id = $1 AND x.subject = 'group'
			ORDER BY 4, 5, 9, 1`, tenantID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SCIMGroupMapping, error) {
			var m SCIMGroupMapping
			err := r.Scan(&m.ID, &m.TenantID, &m.Group, &m.App, &m.Role, &m.Version, &m.CreatedAt, &m.CollectionID,
				&m.Collection)
			return m, err
		})
		return err
	})
	slices.SortStableFunc(out, func(a, b SCIMGroupMapping) int {
		if c := strings.Compare(strings.ToLower(a.Group), strings.ToLower(b.Group)); c != 0 {
			return c
		}
		return cmp.Compare(boolInt(a.CollectionID != nil), boolInt(b.CollectionID != nil))
	})
	return out, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SCIMMappingOfCollection is a group's role collection as a mapping, for the answer of the route that made it.
func SCIMMappingOfCollection(a RoleCollectionAssignment, tenantID uuid.UUID, name string) SCIMGroupMapping {
	id := a.CollectionID
	return SCIMGroupMapping{ID: a.ID, TenantID: tenantID, Group: a.Group, CollectionID: &id, Collection: name,
		CreatedAt: a.CreatedAt}
}

// GroupCollectionOf finds the role collection whose assignment to a directory group has the id given, for removing
// a mapping to a collection; ErrNotFound when there is none.
func (s *Store) GroupCollectionOf(ctx context.Context, sc Scope, tenantID, assignmentID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT collection_id FROM role_collection_assignment WHERE tenant_id = $1
			AND id = $2 AND subject = 'group'`, tenantID, assignmentID).Scan(&id))
	})
	return id, err
}

// directoryGroups has a row for each person and group they are in: provisioned by SCIM, or sent at their last sign-in
// through the organisation's identity provider (ssogroups.go), which has a name only.
const directoryGroups = `(SELECT gm.tenant_id, gm.user_id, sg.display_name, sg.external_id, sg.id::text AS id
		FROM scim_group_member gm JOIN scim_group sg ON sg.tenant_id = gm.tenant_id AND sg.id = gm.group_id
	UNION ALL
	SELECT sm.tenant_id, sm.user_id, sm.group_name, NULL::text, NULL::text FROM sso_group_member sm)`

// scimGroupMatches is the condition that the mapping mp names the group g, a row of directoryGroups: its display name
// (ignoring case), its externalId (as sent) or its id.
const scimGroupMatches = `(lower(mp.group_name) = lower(g.display_name) OR mp.group_name = g.external_id
	OR lower(mp.group_name) = g.id)`

// membersOfMappedGroups lists the people in the groups a mapping's group value names.
func membersOfMappedGroups(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, group string) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT g.user_id FROM (SELECT $2::text AS group_name) mp
		JOIN `+directoryGroups+` g ON g.tenant_id = $1 AND `+scimGroupMatches, tenantID, group)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// CreateSCIMGroupMapping maps a group (its name, externalId or id) to an app role and grants it to the group's
// current members.
func (s *Store) CreateSCIMGroupMapping(ctx context.Context, sc Scope, tenantID uuid.UUID, group, app, role string) (SCIMGroupMapping, error) {
	if err := checkGroupName(group); err != nil {
		return SCIMGroupMapping{}, invalid("group is required (at most 256 characters)")
	}
	var out SCIMGroupMapping
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before any row
			return err
		}
		a, err := getAppBySlug(ctx, tx, app)
		if err == ErrNotFound {
			return invalid("app %q does not exist", app)
		}
		if err != nil {
			return err
		}
		known, err := holdRole(ctx, tx, a.ID, role)
		if err != nil {
			return err
		}
		if !known {
			return invalid("%s has no role %q", a.Slug, role)
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO scim_group_mapping (id, tenant_id, group_name, app_id, role, version,
			created_by) VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, tenantID, group, a.ID, role, v,
			uuidOrNil(sc.UserID)); err != nil {
			return mapErr(err)
		}
		if out, err = scanSCIMMapping(tx.QueryRow(ctx, `SELECT `+scimMappingCols+` FROM scim_group_mapping mp
			JOIN app a ON a.id = mp.app_id WHERE mp.tenant_id = $1 AND mp.id = $2`, tenantID, id)); err != nil {
			return err
		}
		users, err := membersOfMappedGroups(ctx, tx, tenantID, group)
		if err != nil {
			return err
		}
		if err := reconcileGroupGrants(ctx, tx, tenantID, users); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "scim.mapping_created", scimMappingTarget(out), out)
	})
	return out, err
}

// DeleteSCIMGroupMapping removes a mapping; the grants it made are revoked.
func (s *Store) DeleteSCIMGroupMapping(ctx context.Context, sc Scope, tenantID, id uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before any row
			return err
		}
		m, err := scanSCIMMapping(tx.QueryRow(ctx, `SELECT `+scimMappingCols+` FROM scim_group_mapping mp
			JOIN app a ON a.id = mp.app_id WHERE mp.tenant_id = $1 AND mp.id = $2`, tenantID, id))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM scim_group_mapping WHERE tenant_id = $1 AND id = $2`, tenantID, id); err != nil {
			return err
		}
		users, err := membersOfMappedGroups(ctx, tx, tenantID, m.Group)
		if err != nil {
			return err
		}
		if err := reconcileGroupGrants(ctx, tx, tenantID, users); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "scim.mapping_deleted", scimMappingTarget(m), m)
	})
}

// renameRoleInSCIMMappings moves mappings to a role's new name, as its grants move: a mapping left behind would make
// the next reconciliation revoke the grants it made. A mapping of the same group that already has the new name is one
// a deleted role of that name left behind; it is removed, so that the two do not collide.
func renameRoleInSCIMMappings(ctx context.Context, tx pgx.Tx, appID uuid.UUID, from, to string, v int64) error {
	change := func(action, query string, args ...any) error {
		rows, err := tx.Query(ctx, `WITH changed AS (`+query+` RETURNING mp.*)
			SELECT `+scimMappingCols+` FROM changed mp JOIN app a ON a.id = mp.app_id
			ORDER BY mp.tenant_id, mp.id`, args...)
		if err != nil {
			return err
		}
		mappings, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SCIMGroupMapping, error) { return scanSCIMMapping(r) })
		if err != nil {
			return err
		}
		for _, m := range mappings {
			if err := audit(ctx, tx, m.TenantID, action, scimMappingTarget(m), m); err != nil {
				return err
			}
		}
		return nil
	}
	if err := change("scim.mapping_deleted", `DELETE FROM scim_group_mapping mp WHERE mp.app_id = $1 AND mp.role = $3
		AND EXISTS (SELECT 1 FROM scim_group_mapping o WHERE o.tenant_id = mp.tenant_id AND o.app_id = mp.app_id
			AND lower(o.group_name) = lower(mp.group_name) AND o.role = $2)`, appID, from, to); err != nil {
		return err
	}
	return change("scim.mapping_updated", `UPDATE scim_group_mapping mp SET role = $3, version = $4
		WHERE mp.app_id = $1 AND mp.role = $2 AND `+liveTenant("mp"), appID, from, to, v)
}

// reconcileGroupGrants makes each user's group-made grants match the mappings of the groups they are in: a missing
// tenant-wide grant is created (unless the person already has that role some other way) and remembered as
// group-made; a group-made grant no longer backed by a group is revoked. Only active members of the tenant get
// grants, and only for enabled apps. Grants made by hand are never touched.
func reconcileGroupGrants(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, users []uuid.UUID) error {
	type pair struct{ app, role string }
	done := map[uuid.UUID]bool{}
	for _, uid := range users {
		if done[uid] {
			continue
		}
		done[uid] = true
		rows, err := tx.Query(ctx, `SELECT DISTINCT a.slug, mp.role FROM `+directoryGroups+` g
			JOIN scim_group_mapping mp ON mp.tenant_id = g.tenant_id AND `+scimGroupMatches+`
			JOIN app a ON a.id = mp.app_id AND a.status = 'active'
			JOIN tenant_app ta ON ta.tenant_id = mp.tenant_id AND ta.app_id = a.id AND ta.status = 'enabled'
			JOIN app_role r ON r.app_id = a.id AND r.name = mp.role
			JOIN membership m ON m.tenant_id = g.tenant_id AND m.user_id = g.user_id AND m.status = 'active'
			WHERE g.tenant_id = $1 AND g.user_id = $2`, tenantID, uid)
		if err != nil {
			return err
		}
		desired, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pair, error) {
			var p pair
			return p, r.Scan(&p.app, &p.role)
		})
		if err != nil {
			return err
		}
		want := map[pair]bool{}
		for _, p := range desired {
			want[p] = true
		}
		rows, err = tx.Query(ctx, `SELECT `+grantCols+` FROM scim_managed_grant mg
			JOIN role_grant g ON g.tenant_id = mg.tenant_id AND g.id = mg.grant_id JOIN app a ON a.id = g.app_id
			WHERE mg.tenant_id = $1 AND mg.user_id = $2`, tenantID, uid)
		if err != nil {
			return err
		}
		managed, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Grant, error) { return scanGrant(r) })
		if err != nil {
			return err
		}
		have := map[pair]bool{}
		for _, g := range managed {
			p := pair{g.AppSlug, g.Role}
			if g.Status == "active" && want[p] && !have[p] {
				have[p] = true
				continue
			}
			if g.Status == "active" {
				if err := revokeGrant(ctx, tx, g); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `DELETE FROM scim_managed_grant WHERE tenant_id = $1 AND grant_id = $2`,
				tenantID, g.ID); err != nil {
				return err
			}
		}
		for _, p := range desired {
			if have[p] {
				continue
			}
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role_grant g JOIN app a ON a.id = g.app_id
				WHERE g.tenant_id = $1 AND g.subject_type = 'user' AND g.subject_id = $2 AND a.slug = $3
				AND g.role = $4 AND g.workspace_id IS NULL AND g.status = 'active')`, tenantID, uid, p.app, p.role).
				Scan(&exists); err != nil {
				return err
			}
			if exists {
				continue
			}
			g, err := createGrant(ctx, tx, tenantID, NewGrant{App: p.app, UserID: uid, Role: p.role})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO scim_managed_grant (tenant_id, grant_id, user_id) VALUES ($1, $2, $3)`,
				tenantID, g.ID, uid); err != nil {
				return err
			}
		}
	}
	// the same people's role collections, which their groups may hold, and which may want a role a group no longer
	// gives (collections.go)
	return reconcileCollections(ctx, tx, tenantID, users)
}

// reconcileRejoined gives a person who has just joined, or become active again, the roles their groups are
// mapped to and those of their role collections (collections.go). It costs one query for anyone in no group, or in a
// tenant without mappings, besides the collections'.
func reconcileRejoined(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error {
	var grouped bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM scim_group_mapping WHERE tenant_id = $1)
		AND EXISTS (SELECT 1 FROM `+directoryGroups+` g WHERE g.tenant_id = $1 AND g.user_id = $2)`, tenantID, userID).
		Scan(&grouped); err != nil {
		return err
	}
	if !grouped {
		return reconcileCollections(ctx, tx, tenantID, []uuid.UUID{userID})
	}
	return reconcileGroupGrants(ctx, tx, tenantID, []uuid.UUID{userID}) // which reconciles the collections too
}

// reconcileEnabledApp grants an app's mapped roles to the group members who lack them, once the app is enabled.
// Only those are reconciled, so enabling an app again costs one query.
func reconcileEnabledApp(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT g.user_id FROM scim_group_mapping mp
		JOIN `+directoryGroups+` g ON g.tenant_id = mp.tenant_id AND `+scimGroupMatches+`
		JOIN app_role r ON r.app_id = mp.app_id AND r.name = mp.role
		JOIN membership m ON m.tenant_id = g.tenant_id AND m.user_id = g.user_id AND m.status = 'active'
		WHERE mp.tenant_id = $1 AND mp.app_id = $2 AND NOT EXISTS (SELECT 1 FROM role_grant x
			WHERE x.tenant_id = mp.tenant_id AND x.subject_type = 'user' AND x.subject_id = g.user_id
			AND x.app_id = mp.app_id AND x.role = mp.role AND x.workspace_id IS NULL AND x.status = 'active')
		ORDER BY g.user_id`, tenantID, appID)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	return reconcileGroupGrants(ctx, tx, tenantID, users)
}
