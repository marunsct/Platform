// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var tenantRoles = map[string]bool{"owner": true, "admin": true, "billing": true, "member": true}

const memberCols = `m.tenant_id, m.user_id, m.tenant_role, m.status, m.joined_at, m.version, m.updated_at,
	u.email, u.display_name, u.kind`

func scanMember(row pgx.Row) (Membership, error) {
	var m Membership
	err := row.Scan(&m.TenantID, &m.UserID, &m.TenantRole, &m.Status, &m.JoinedAt, &m.Version, &m.UpdatedAt,
		&m.Email, &m.DisplayName, &m.Kind)
	return m, mapErr(err)
}

func memberSubject(tenantID, userID uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/members/" + userID.String()
}

func getMember(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, lock bool) (Membership, error) {
	q := `SELECT ` + memberCols + ` FROM membership m JOIN app_user u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND m.user_id = $2`
	if lock {
		q += ` FOR UPDATE OF m`
	}
	return scanMember(tx.QueryRow(ctx, q, tenantID, userID))
}

// Where a membership came from (membership.source).
const (
	SourceOther  = "other"
	SourceSignup = "signup" // a sign-up link (signup.go)
)

// addMember adds a user, or brings back a removed one with the new role. With enforce, the plan's member limit
// applies (not when a tenant is created with its owner).
func addMember(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, role string, enforce bool) (Membership, error) {
	return addMemberFrom(ctx, tx, tenantID, userID, role, enforce, SourceOther, nil)
}

// addMemberFrom is addMember recording where the membership came from: a sign-up link (source signup, with its id)
// or anything else.
func addMemberFrom(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, role string, enforce bool, source string,
	link *uuid.UUID) (Membership, error) {
	if !tenantRoles[role] {
		return Membership{}, invalid("tenant role must be owner, admin, billing or member")
	}
	cur, err := getMember(ctx, tx, tenantID, userID, true)
	switch {
	case err == nil && cur.Kind != "human":
		return cur, errAgentMember
	case err == nil && cur.Status != "removed":
		return cur, ErrConflict
	case err != nil && err != ErrNotFound:
		return cur, err
	}
	if enforce {
		if err := checkMemberLimit(ctx, tx, tenantID); err != nil {
			return Membership{}, err
		}
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return Membership{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO membership (tenant_id, user_id, tenant_role, status, version, source,
			signup_link_id)
		VALUES ($1, $2, $3, 'active', $4, $5, $6)
		ON CONFLICT (tenant_id, user_id) DO UPDATE SET tenant_role = EXCLUDED.tenant_role, status = 'active',
			joined_at = now(), version = EXCLUDED.version, updated_at = now(), source = EXCLUDED.source,
			signup_link_id = EXCLUDED.signup_link_id`,
		tenantID, userID, role, v, source, link); err != nil {
		return Membership{}, mapErr(err)
	}
	m, err := getMember(ctx, tx, tenantID, userID, false)
	if err != nil {
		return m, err
	}
	if role == "owner" {
		if err := ownerArrived(ctx, tx, tenantID); err != nil {
			return m, err
		}
	}
	if err := emit(ctx, tx, v, tenantID, "membership.added", memberSubject(tenantID, userID), m); err != nil {
		return m, err
	}
	if cur.Status == "removed" {
		return m, sendProfile(ctx, tx, userID)
	}
	return m, nil
}

// sendProfile tells apps a person's profile as it is, for one who comes back: while they were away its changes were
// not sent (appChangeFilter). It carries the profile's own version, so an app that is up to date ignores it. Nothing
// changed, so nothing is audited.
func sendProfile(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	u, err := scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM app_user WHERE id = $1`, userID))
	if err != nil {
		return err
	}
	_, err = queueEvent(ctx, tx, u.Version, uuid.Nil, "user.updated", "users/"+userID.String(), u)
	return err
}

// AddMember adds a user with an account. They get the role collections given to everyone who joins and their
// directory groups' roles (grantOnJoin); no app's default role, once the organisation has moved to access only
// through roles (docs/review/2026-11-30-portals-roles-linking.md §2.2).
func (s *Store) AddMember(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, role string) (Membership, error) {
	var out Membership
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil { // grantOnJoin's lock, before the membership's row
			return err
		}
		var err error
		if out, err = addMember(ctx, tx, tenantID, userID, role, true); err != nil {
			return err
		}
		return grantOnJoin(ctx, tx, tenantID, userID, Join{Source: "manual", By: nilIfZero(ActorFrom(ctx).ID)})
	})
	return out, err
}

// GiveRoleCollections gives an active member the tenant's collections named (ignoring case), as a user import asks
// (source manual): one they hold already is left as it is; an unknown name is refused, and nothing is given.
func (s *Store) GiveRoleCollections(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, names []string) error {
	if len(names) == 0 {
		return nil
	}
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		ids, err := collectionIDsByName(ctx, tx, tenantID, names)
		if err != nil {
			return err
		}
		m, err := getMember(ctx, tx, tenantID, userID, false)
		if err != nil || m.Status != "active" || m.Kind != "human" {
			return invalid("the user is not an active member of this organisation")
		}
		if err := joinCollections(ctx, tx, tenantID, userID, Join{Source: "manual", Collections: distinctIDs(ids),
			By: nilIfZero(ActorFrom(ctx).ID), Member: true}); err != nil {
			return err
		}
		return reconcileCollections(ctx, tx, tenantID, []uuid.UUID{userID})
	})
}

// Why ImportOwners leaves a person without the owner role.
const (
	OwnerRefusedHasOwner    = "this organisation already has an owner; only its owners make owners"
	OwnerRefusedDeactivated = "this organisation has no active owner, but a deactivated account cannot become one"
)

// ImportOwners applies the owner role a user import asks for in a tenant that already exists (§5.1.1). Only the
// tenant's owners make owners, or an operator could make themself one and then allow support access (§5.3). So an
// import assigns the role only where there is no active owner, which is how an operator recovers such a tenant;
// each recovery is audited as tenant.owner_recovered. People who are active owners already are left alone. The
// result names those refused, with the reason; each refusal is audited too.
func (s *Store) ImportOwners(ctx context.Context, sc Scope, tenantID uuid.UUID,
	userIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	var refused map[uuid.UUID]string
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		refused = map[uuid.UUID]string{}
		// the lock membership changes take, so the count stays true until commit
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var owners int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM membership WHERE tenant_id = $1 AND tenant_role = 'owner'
			AND status = 'active'`, tenantID).Scan(&owners); err != nil {
			return err
		}
		for _, uid := range userIDs {
			cur, err := getMember(ctx, tx, tenantID, uid, true)
			if err != nil && err != ErrNotFound {
				return err
			}
			member := err == nil && cur.Status != "removed"
			if member && cur.TenantRole == "owner" && cur.Status == "active" {
				continue
			}
			reason := ""
			if owners > 0 {
				reason = OwnerRefusedHasOwner
			} else {
				var status string
				if err := tx.QueryRow(ctx, `SELECT status FROM app_user WHERE id = $1`, uid).Scan(&status); err != nil {
					return mapErr(err)
				}
				if status != "active" {
					reason = OwnerRefusedDeactivated
				}
			}
			if reason != "" {
				refused[uid] = reason
				if err := audit(ctx, tx, tenantID, "authz.denied", memberSubject(tenantID, uid),
					map[string]any{"reason": "owner-import-refused", "detail": reason, "user_id": uid}); err != nil {
					return err
				}
				continue
			}
			if err := recoverOwner(ctx, tx, tenantID, uid, cur, member); err != nil {
				return err
			}
		}
		return nil
	})
	return refused, err
}

// SelfImportRefused is why an import leaves the operator who runs it without a membership or app role.
const SelfImportRefused = "an import changes your own access only in organisations you own; ask one of its owners " +
	"to add you"

// ImportSelf says whether a user import may give its own operator a membership or app roles in the tenant: only if
// they are an active owner of it (which the same import may have made them, §5.4). Otherwise an operator could add
// themself to a customer's organisation without the support access its owners allow (§5.3). A refusal is audited.
func (s *Store) ImportSelf(ctx context.Context, sc Scope, tenantID, userID uuid.UUID) (bool, error) {
	var allowed bool
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		cur, err := getMember(ctx, tx, tenantID, userID, false)
		if err != nil && err != ErrNotFound {
			return err
		}
		if allowed = err == nil && cur.TenantRole == "owner" && cur.Status == "active"; allowed {
			return nil
		}
		return audit(ctx, tx, tenantID, "authz.denied", memberSubject(tenantID, userID),
			map[string]any{"reason": "self-import-refused", "detail": SelfImportRefused, "user_id": userID})
	})
	return allowed, err
}

// recoverOwner makes the user an active owner of a tenant that has none, in tx.
func recoverOwner(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, cur Membership, member bool) error {
	previous := map[string]any{"user_id": userID, "previous_role": nil, "previous_status": nil}
	if !member {
		if _, err := addMember(ctx, tx, tenantID, userID, "owner", false); err != nil {
			return err
		}
		if err := grantOnJoin(ctx, tx, tenantID, userID, Join{Source: "manual",
			By: nilIfZero(ActorFrom(ctx).ID)}); err != nil {
			return err
		}
	} else {
		if cur.Kind != "human" {
			return errAgentMember
		}
		previous["previous_role"], previous["previous_status"] = cur.TenantRole, cur.Status
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE membership SET tenant_role = 'owner', status = 'active', version = $3,
			updated_at = now() WHERE tenant_id = $1 AND user_id = $2`, tenantID, userID, v); err != nil {
			return mapErr(err)
		}
		if err := ownerArrived(ctx, tx, tenantID); err != nil {
			return err
		}
		m, err := getMember(ctx, tx, tenantID, userID, false)
		if err != nil {
			return err
		}
		if err := emit(ctx, tx, v, tenantID, "membership.updated", memberSubject(tenantID, userID), m); err != nil {
			return err
		}
		if err := reconcileRejoined(ctx, tx, tenantID, userID); err != nil {
			return err
		}
	}
	return audit(ctx, tx, tenantID, "tenant.owner_recovered", memberSubject(tenantID, userID), previous)
}

// MembershipOf returns the user's membership in the tenant; ErrNotFound when there is none or it is not active.
func (s *Store) MembershipOf(ctx context.Context, tenantID, userID uuid.UUID) (Membership, error) {
	var out Membership
	err := s.tx(ctx, Scope{TenantID: tenantID, UserID: userID}, func(tx pgx.Tx) error {
		var err error
		out, err = getMember(ctx, tx, tenantID, userID, false)
		if err == nil && out.Status != "active" {
			err = ErrNotFound
		}
		return err
	})
	return out, err
}

// MemberListing is a member as the organisation's member list shows it: with where the membership came from. Events,
// snapshots and exports carry Membership alone.
type MemberListing struct {
	Membership
	Source       string     `json:"source"`         // other, or signup: joined through a sign-up link
	SignupLinkID *uuid.UUID `json:"signup_link_id"` // the link, for source signup

	sortKey string // lower(email), as PostgreSQL lowers it: the page's key
}

// MemberQuery is a page of the member list, narrowed by every filter that is set. Count asks for how many match in all.
type MemberQuery struct {
	Page
	Q      string // part of the email or display name, in any case
	Role   string
	Status string
	Source string
	Users  []uuid.UUID // only these people
	Count  bool
}

// memberFilter is MemberQuery's filters, on membership m and app_user u, as parameters $1 to $7 (args).
const memberFilter = `m.tenant_id = $1 AND m.status <> 'removed' AND u.kind = 'human'
	AND ($2 = '' OR u.email ILIKE $3 OR u.display_name ILIKE $3)
	AND ($4 = '' OR m.tenant_role = $4) AND ($5 = '' OR m.status = $5) AND ($6 = '' OR m.source = $6)
	AND ($7::uuid[] IS NULL OR m.user_id = ANY($7))`

func (q MemberQuery) args(tenantID uuid.UUID) []any {
	return []any{tenantID, q.Q, likePattern(q.Q), q.Role, q.Status, q.Source, q.Users}
}

// ListMembers lists the tenant's people (not removed; service accounts and agents have their own list) by email, a
// page at a time; next is "" on the last page. count is how many the filters match, when q.Count asks for it.
func (s *Store) ListMembers(ctx context.Context, sc Scope, tenantID uuid.UUID, q MemberQuery) (out []MemberListing, next string, count int, err error) {
	after, err := q.after("members", "su")
	if err != nil {
		return nil, "", 0, err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if q.Count {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM membership m JOIN app_user u ON u.id = m.user_id
				WHERE `+memberFilter, q.args(tenantID)...).Scan(&count); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT `+memberListingCols+`, coalesce(lower(u.email), '')
			FROM membership m JOIN app_user u ON u.id = m.user_id
			WHERE `+memberFilter+`
				AND ($8 OR (coalesce(lower(u.email), ''), m.user_id) > ($9, $10::uuid))
			ORDER BY coalesce(lower(u.email), ''), m.user_id LIMIT $11`,
			append(q.args(tenantID), after == nil, keyAt(after, 0), uuidOr(keyAt(after, 1)), q.Size()+1)...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (MemberListing, error) {
			var l MemberListing
			m := &l.Membership
			err := r.Scan(&m.TenantID, &m.UserID, &m.TenantRole, &m.Status, &m.JoinedAt, &m.Version, &m.UpdatedAt,
				&m.Email, &m.DisplayName, &m.Kind, &l.Source, &l.SignupLinkID, &l.sortKey)
			return l, err
		})
		return err
	})
	if err != nil {
		return nil, "", 0, err
	}
	out, next = cut(out, q.Page, "members", func(l MemberListing) []string { return []string{l.sortKey, l.UserID.String()} })
	return out, next, count, nil
}

// GetMember is one of the people ListMembers lists.
func (s *Store) GetMember(ctx context.Context, sc Scope, tenantID, userID uuid.UUID) (MemberListing, error) {
	var out MemberListing
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = scanMemberListing(tx.QueryRow(ctx, `SELECT `+memberListingCols+`
			FROM membership m JOIN app_user u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.user_id = $2 AND m.status <> 'removed' AND u.kind = 'human'`, tenantID, userID))
		return err
	})
	return out, err
}

const memberListingCols = memberCols + `, m.source, m.signup_link_id`

func scanMemberListing(row pgx.Row) (MemberListing, error) {
	var l MemberListing
	m := &l.Membership
	err := row.Scan(&m.TenantID, &m.UserID, &m.TenantRole, &m.Status, &m.JoinedAt, &m.Version, &m.UpdatedAt,
		&m.Email, &m.DisplayName, &m.Kind, &l.Source, &l.SignupLinkID)
	return l, mapErr(err)
}

type MemberPatch struct {
	TenantRole *string
	Status     *string // active or deactivated
	IfVersion  int64   // when non-zero, must equal the stored version (If-Match)
}

// changeOwners is what requireOwner refuses to others than owners about membership.
const changeOwners = "make, change or remove an owner"

// errAgentMember refuses member changes to a service account or agent: they have their own endpoints (TS15).
var errAgentMember = &InvalidError{Msg: "this is a service account or agent; change it under /v1/tenants/{tid}/agents"}

// errLastOwner explains UM-4: a tenant always keeps at least one active owner.
var errLastOwner = &InvalidError{Msg: "an organisation needs at least one active owner; make someone else owner first"}

func checkNotLastOwner(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, cur Membership) error {
	if cur.TenantRole != "owner" || cur.Status != "active" {
		return nil
	}
	var owners int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM membership WHERE tenant_id = $1 AND tenant_role = 'owner'
		AND status = 'active'`, tenantID).Scan(&owners); err != nil {
		return err
	}
	if owners <= 1 {
		return errLastOwner
	}
	return nil
}

// lockTenant serialises membership changes per tenant so two admins cannot each demote "the other" last owner.
func lockTenant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	var id uuid.UUID
	return mapErr(tx.QueryRow(ctx, `SELECT id FROM tenant WHERE id = $1 FOR UPDATE`, tenantID).Scan(&id))
}

func (s *Store) UpdateMember(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, p MemberPatch) (Membership, error) {
	var out Membership
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		cur, err := getMember(ctx, tx, tenantID, userID, true)
		if err != nil || cur.Status == "removed" {
			return ErrNotFound
		}
		if cur.Kind != "human" {
			return errAgentMember
		}
		if p.IfVersion != 0 && p.IfVersion != cur.Version {
			return ErrVersion
		}
		if p.TenantRole != nil && !tenantRoles[*p.TenantRole] {
			return invalid("tenant role must be owner, admin, billing or member")
		}
		if p.Status != nil && *p.Status != "active" && *p.Status != "deactivated" {
			return invalid("status can be active or deactivated")
		}
		// deactivated owners included
		if cur.TenantRole == "owner" || p.TenantRole != nil && *p.TenantRole == "owner" {
			if err := requireOwner(ctx, tx, sc, tenantID, changeOwners); err != nil {
				return err
			}
		}
		losesOwner := (p.TenantRole != nil && *p.TenantRole != "owner") || (p.Status != nil && *p.Status != "active")
		if losesOwner {
			if err := checkNotLastOwner(ctx, tx, tenantID, cur); err != nil {
				return err
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE membership SET tenant_role = coalesce($3, tenant_role),
			status = coalesce($4, status), version = $5, updated_at = now() WHERE tenant_id = $1 AND user_id = $2`,
			tenantID, userID, p.TenantRole, p.Status, v); err != nil {
			return mapErr(err)
		}
		if out, err = getMember(ctx, tx, tenantID, userID, false); err != nil {
			return err
		}
		if err := emit(ctx, tx, v, tenantID, "membership.updated", memberSubject(tenantID, userID), out); err != nil {
			return err
		}
		if p.Status != nil && *p.Status == "active" { // their SCIM groups' roles come back with them
			return reconcileRejoined(ctx, tx, tenantID, userID)
		}
		return nil
	})
	return out, err
}

// markRemoved ends a membership's row and returns when, for the event that tells apps.
func markRemoved(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, v int64) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx, `UPDATE membership SET status = 'removed', version = $3, updated_at = now()
		WHERE tenant_id = $1 AND user_id = $2 RETURNING updated_at`, tenantID, userID, v).Scan(&at)
	if err != nil {
		return at, mapErr(err)
	}
	// so do the groups of their last sign-in: the next one brings them, should they come back (ssogroups.go)
	if _, err := tx.Exec(ctx, `DELETE FROM sso_group_member WHERE tenant_id = $1 AND user_id = $2`, tenantID,
		userID); err != nil {
		return at, err
	}
	// the role collections they held here go with the membership (collections.go)
	return at, leaveCollections(ctx, tx, tenantID, userID)
}

// RemoveMember ends the membership and revokes the user's app role grants in the tenant.
func (s *Store) RemoveMember(ctx context.Context, sc Scope, tenantID, userID uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		return removeMember(ctx, tx, sc, tenantID, userID)
	})
}

// removeMember is RemoveMember in tx, which holds lockTenant.
func removeMember(ctx context.Context, tx pgx.Tx, sc Scope, tenantID, userID uuid.UUID) error {
	cur, err := getMember(ctx, tx, tenantID, userID, true)
	if err != nil || cur.Status == "removed" {
		return ErrNotFound
	}
	if cur.Kind != "human" {
		return errAgentMember
	}
	// anyone may leave; removing another owner is an owner's decision
	if cur.TenantRole == "owner" && userID != sc.UserID {
		if err := requireOwner(ctx, tx, sc, tenantID, changeOwners); err != nil {
			return err
		}
	}
	if err := checkNotLastOwner(ctx, tx, tenantID, cur); err != nil {
		return err
	}
	if err := revokeGrantsOf(ctx, tx, tenantID, userID); err != nil {
		return err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return err
	}
	if cur.UpdatedAt, err = markRemoved(ctx, tx, tenantID, userID, v); err != nil {
		return err
	}
	cur.Status, cur.Version = "removed", v
	return emit(ctx, tx, v, tenantID, "membership.removed", memberSubject(tenantID, userID), cur)
}
