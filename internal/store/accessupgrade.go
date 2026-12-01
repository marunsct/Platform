// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The one-time change of an organisation to access only through roles (docs/review/2026-11-30-portals-roles-linking.md
// §2.5), for organisations made before that rule: a new one is created with access_v2_at set (createTenant) and has
// no change, audit record or mail. It is run by the worker that holds the leader lock after migration 0073
// (internal/access), one organisation per transaction, which ends by setting tenant.access_v2_at. Until then
// implicitRole still counts the organisation's admins, so there is no moment in which someone has lost access.
// Nothing is revoked:
//
//   - every admin (active or deactivated) gets, as a grant, the owner role of every enabled app they do not hold yet;
//     the grants are made in the transaction that sets access_v2_at, so their created_at equals it (the review tells
//     them apart that way);
//   - every pending invitation gets, in its app_roles, the default role of every enabled app it does not name, and an
//     admin's invitation the owner role of each, as the earlier rules would have given at acceptance;
//   - an organisation with single sign-on or a SCIM token gets a collection "New members (as before <date>)" with each
//     enabled app's default role, given to everyone who joins, since its people arrive with nobody choosing roles;
//   - sign-up links keep the grant_defaults they were made with;
//   - an audit record tenant.access.changed, and a mail to the owners when anything changed for them.

// AccessChange is what the change did in one organisation.
type AccessChange struct {
	TenantID             uuid.UUID  `json:"tenant_id"`
	TenantName           string     `json:"-"`
	Admins               int        `json:"admins"`         // admins given at least one role
	AdminsGranted        int        `json:"admins_granted"` // grants made for them
	InvitationsCompleted int        `json:"invitations_completed"`
	Collection           *uuid.UUID `json:"collection_id,omitempty"`
	CollectionName       string     `json:"collection,omitempty"`
	ToReview             int        `json:"to_review"` // grants the default rule probably made
}

// AccessMail writes the owners' mail about the change; the worker supplies it, since it knows the portal's address.
type AccessMail func(AccessChange) Email

// TenantAccess is how access to apps works in an organisation, for its owners and admins: ChangedAt is when it moved
// to access only through roles (nil before); AdminsGranted the grants the change made for admins; ToReview the active
// grants the earlier rules probably made (GrantListing.EarlierRule), still to keep or revoke: 0 once an owner or admin
// chose to keep them all (ReviewedAt, KeepTenantAccess).
type TenantAccess struct {
	ChangedAt     *time.Time `json:"changed_at"`
	AdminsGranted int        `json:"admins_granted"`
	ToReview      int        `json:"to_review"`
	ReviewedAt    *time.Time `json:"reviewed_at"`
}

// GetTenantAccess reads the organisation's TenantAccess.
func (s *Store) GetTenantAccess(ctx context.Context, sc Scope, tenantID uuid.UUID) (TenantAccess, error) {
	var out TenantAccess
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = tenantAccessOf(ctx, tx, tenantID)
		return err
	})
	return out, err
}

func tenantAccessOf(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (TenantAccess, error) {
	var out TenantAccess
	err := tx.QueryRow(ctx, `SELECT t.access_v2_at,
			CASE WHEN t.access_v2_at IS NULL THEN 0 ELSE (SELECT count(*) FROM role_grant g WHERE g.tenant_id = t.id
				AND g.subject_type = 'user' AND g.created_at = t.access_v2_at) END,
			CASE WHEN t.access_v2_at IS NULL OR t.access_reviewed_at IS NOT NULL THEN 0
				ELSE (SELECT count(*) FROM role_grant g WHERE g.tenant_id = t.id
				AND g.status = 'active' AND (`+earlierRuleGrants+`) IS NOT NULL) END,
			t.access_reviewed_at
		FROM tenant t WHERE t.id = $1`, tenantID).Scan(&out.ChangedAt, &out.AdminsGranted, &out.ToReview,
		&out.ReviewedAt)
	return out, mapErr(err)
}

// KeepTenantAccess records that an owner or admin keeps every grant the earlier rules probably made ("Keep all" on the
// review, screen R4): the organisation has nothing left to review (ToReview 0) and the notice goes. The grants stay
// listed with their earlier_rule. Refused (ErrConflict) before the organisation's change; once kept, again changes
// nothing.
func (s *Store) KeepTenantAccess(ctx context.Context, sc Scope, tenantID uuid.UUID) (TenantAccess, error) {
	var out TenantAccess
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		before, err := tenantAccessOf(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if before.ChangedAt == nil {
			return conflictf("access to apps has not changed in this organisation yet: there is nothing to review")
		}
		if before.ReviewedAt != nil {
			out = before
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE tenant SET access_reviewed_at = now() WHERE id = $1`, tenantID); err != nil {
			return err
		}
		if out, err = tenantAccessOf(ctx, tx, tenantID); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "tenant.access.reviewed", "tenants/"+tenantID.String(),
			map[string]any{"kept": before.ToReview, "admins_granted": before.AdminsGranted, "decision": "keep_all"})
	})
	return out, err
}

// AccessChangesPending counts the organisations whose change has not run (for matura check and the worker's log).
func (s *Store) AccessChangesPending(ctx context.Context) (int, error) {
	var n int
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM tenant WHERE access_v2_at IS NULL AND status <> 'deleted'`).Scan(&n)
	})
	return n, err
}

// ChangeAccessModel runs the change for up to limit organisations that have not had it, oldest first, each in its
// own transaction, and returns how many it changed. One that fails is reported in the joined error; the others go on.
// Running it again changes nothing.
func (s *Store) ChangeAccessModel(ctx context.Context, mail AccessMail, limit int) (int, error) {
	var list []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM tenant WHERE access_v2_at IS NULL ORDER BY created_at, id LIMIT $1`,
			limit)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return 0, err
	}
	ctx = WithActor(ctx, Actor{Kind: "system", Email: "access-change"})
	n := 0
	var errs []error
	for _, id := range list {
		changed, err := s.changeTenantAccess(ctx, id, mail)
		if err != nil {
			errs = append(errs, fmt.Errorf("access change of tenant %s: %w", id, err))
			continue
		}
		if changed {
			n++
		}
	}
	return n, errors.Join(errs...)
}

// changeTenantAccess is the change for one organisation; false when it had already run.
func (s *Store) changeTenantAccess(ctx context.Context, tenantID uuid.UUID, mail AccessMail) (bool, error) {
	changed := false
	err := s.tx(ctx, Scope{Operator: true}.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var done bool
		var status string
		out := AccessChange{TenantID: tenantID}
		if err := tx.QueryRow(ctx, `SELECT access_v2_at IS NOT NULL, status, name FROM tenant WHERE id = $1`, tenantID).
			Scan(&done, &status, &out.TenantName); err != nil {
			return mapErr(err)
		}
		if done {
			return nil
		}
		changed = true
		if status == "deleting" || status == "deleted" { // nothing of it will be used again
			_, err := tx.Exec(ctx, `UPDATE tenant SET access_v2_at = now() WHERE id = $1`, tenantID)
			return err
		}
		if err := grantAdminsOwnerRoles(ctx, tx, tenantID, &out); err != nil {
			return err
		}
		if err := completeInvitations(ctx, tx, tenantID, &out); err != nil {
			return err
		}
		if err := collectionForNewcomers(ctx, tx, tenantID, &out); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tenant SET access_v2_at = now() WHERE id = $1`, tenantID); err != nil {
			return err
		}
		state, err := tenantAccessOf(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		out.ToReview = state.ToReview - out.AdminsGranted // the admins' grants are listed apart
		if err := audit(ctx, tx, tenantID, "tenant.access.changed", "tenants/"+tenantID.String(), out); err != nil {
			return err
		}
		if mail == nil || (out.AdminsGranted == 0 && out.InvitationsCompleted == 0 && out.Collection == nil &&
			out.ToReview == 0) {
			return nil // an organisation with nobody the change concerns: nothing to tell
		}
		return emailOwners(ctx, tx, tenantID, mail(out))
	})
	return changed, err
}

// grantAdminsOwnerRoles gives every admin, as a grant, the owner role of each enabled app they do not hold for the
// whole organisation.
func grantAdminsOwnerRoles(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, out *AccessChange) error {
	rows, err := tx.Query(ctx, `SELECT m.user_id, a.id, a.slug, r.name FROM membership m
		JOIN tenant_app ta ON ta.tenant_id = m.tenant_id AND ta.status = 'enabled'
		JOIN app a ON a.id = ta.app_id
		JOIN app_role r ON r.app_id = a.id AND r.name = a.manifest->>'owner_role'
		WHERE m.tenant_id = $1 AND m.tenant_role = 'admin' AND m.status IN ('active', 'deactivated')
		  AND NOT EXISTS (SELECT 1 FROM role_grant g WHERE g.tenant_id = m.tenant_id AND g.app_id = a.id
		                  AND g.subject_type = 'user' AND g.subject_id = m.user_id AND g.role = r.name
		                  AND g.workspace_id IS NULL AND g.status = 'active')
		ORDER BY m.user_id, a.slug`, tenantID)
	if err != nil {
		return err
	}
	type owed struct {
		user, app  uuid.UUID
		slug, role string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (owed, error) {
		var o owed
		return o, r.Scan(&o.user, &o.app, &o.slug, &o.role)
	})
	if err != nil {
		return err
	}
	admins := map[uuid.UUID]bool{}
	for _, o := range list {
		if _, err := insertGrant(ctx, tx, tenantID, o.app, NewGrant{App: o.slug, UserID: o.user, Role: o.role},
			map[string]any{"reason": "access_change"}); err != nil {
			return err
		}
		admins[o.user] = true
	}
	out.Admins, out.AdminsGranted = len(admins), len(list)
	return nil
}

// completeInvitations writes into each pending invitation what the earlier rules would have given at acceptance.
func completeInvitations(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, out *AccessChange) error {
	rows, err := tx.Query(ctx, `SELECT a.slug, coalesce((SELECT r.name FROM app_role r WHERE r.app_id = a.id
			AND r.is_default ORDER BY r.name LIMIT 1), ''),
			coalesce((SELECT r.name FROM app_role r WHERE r.app_id = a.id AND r.name = a.manifest->>'owner_role'), '')
		FROM tenant_app ta JOIN app a ON a.id = ta.app_id AND a.status = 'active'
		WHERE ta.tenant_id = $1 AND ta.status = 'enabled' ORDER BY a.slug`, tenantID)
	if err != nil {
		return err
	}
	type appRoles struct{ slug, def, owner string }
	apps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (appRoles, error) {
		var a appRoles
		return a, r.Scan(&a.slug, &a.def, &a.owner)
	})
	if err != nil || len(apps) == 0 {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT `+invitationCols+` FROM invitation WHERE tenant_id = $1 AND state = 'pending'
		ORDER BY id FOR UPDATE`, tenantID)
	if err != nil {
		return err
	}
	invs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invitation, error) { return scanInvitation(r) })
	if err != nil {
		return err
	}
	for _, inv := range invs {
		roles := slices.Clone(inv.AppRoles)
		named := map[string]bool{}
		for _, r := range inv.AppRoles {
			named[r.App] = true
		}
		has := func(app, role string) bool {
			return slices.ContainsFunc(roles, func(r InvitedRole) bool {
				return r.App == app && r.Role == role && r.WorkspaceID == nil
			})
		}
		for _, a := range apps {
			if a.def != "" && !named[a.slug] {
				roles = append(roles, InvitedRole{App: a.slug, Role: a.def})
			}
			if inv.TenantRole == "admin" && a.owner != "" && !has(a.slug, a.owner) {
				roles = append(roles, InvitedRole{App: a.slug, Role: a.owner})
			}
		}
		if len(roles) == len(inv.AppRoles) {
			continue
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE invitation SET app_roles = $3, version = $4 WHERE tenant_id = $1 AND id = $2`,
			tenantID, inv.ID, roles, v); err != nil {
			return err
		}
		out.InvitationsCompleted++
	}
	return nil
}

// collectionForNewcomers makes, for an organisation with single sign-on or a working SCIM token, the collection that
// gives everyone who joins each enabled app's default role, as the earlier rule did.
func collectionForNewcomers(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, out *AccessChange) error {
	var directory bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_sso WHERE tenant_id = $1)
		OR EXISTS (SELECT 1 FROM scim_token WHERE tenant_id = $1 AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > now()))`, tenantID).Scan(&directory); err != nil || !directory {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT a.id, a.slug, r.name,
			r.name = coalesce(a.manifest->>'owner_role', '') OR '*' = ANY(r.permissions)
		FROM tenant_app ta JOIN app a ON a.id = ta.app_id AND a.status = 'active'
		JOIN app_role r ON r.app_id = a.id AND r.is_default
		WHERE ta.tenant_id = $1 AND ta.status = 'enabled' ORDER BY a.slug, r.name LIMIT $2`, tenantID, MaxCollectionItems)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (checkedItem, error) {
		var c checkedItem
		return c, r.Scan(&c.appID, &c.App, &c.Role, &c.FullAccess)
	})
	if err != nil || len(items) == 0 {
		return err
	}
	base := "New members (as before " + time.Now().UTC().Format("2 Jan 2006") + ")"
	name := base
	for i := 2; ; i++ {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role_collection WHERE tenant_id = $1
			AND lower(name) = lower($2))`, tenantID, name).Scan(&taken); err != nil {
			return err
		}
		if !taken {
			break
		}
		name = fmt.Sprintf("%s %d", base, i)
	}
	id, err := createCollection(ctx, tx, tenantID, name, "The default roles every new member got before access "+
		"became only through roles. Given to everyone who joins; change it, or turn that off, as you like.", true,
		items, nil)
	if err != nil {
		return err
	}
	c, err := getCollection(ctx, tx, tenantID, id, false)
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, tenantID, "role_collection.created", collectionTarget(tenantID, id),
		collectionAudit(c)); err != nil {
		return err
	}
	out.Collection, out.CollectionName = &id, name
	return nil
}
