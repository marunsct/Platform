// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A tenant an operator creates for a customer has no member: its first owner is whoever accepts the owner invitation
// (spec §5.3). While it waits (awaiting_owner, and no membership with the owner role in any state) operators may send
// that invitation again, also to another address. They reach no other invitation, and no tenant that has had an owner:
// otherwise an operator could invite themselves into a customer's organisation without its support access.

// errHasOwner refuses an owner invitation by an operator to a tenant that is not waiting for its first owner.
var errHasOwner = fmt.Errorf("%w: this organisation is not waiting for its first owner; only its owners invite owners", ErrConflict)

// CreateTenantAwaitingOwner creates a tenant with its default workspace and no member, and invites email to be its
// owner, in one transaction. compose writes the email.
func (s *Store) CreateTenantAwaitingOwner(ctx context.Context, sc Scope, in NewTenant, owner NewInvitation,
	compose func(Tenant, Invitation) Email) (Tenant, error) {
	if err := in.check(); err != nil {
		return Tenant{}, err
	}
	owner.TenantRole = "owner"
	if err := owner.check(); err != nil {
		return Tenant{}, err
	}
	var out Tenant
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var err error
		if out, err = createTenant(ctx, tx, in, true); err != nil {
			return err
		}
		if _, err = createInvitation(ctx, tx, out.ID, owner, func(inv Invitation) Email { return compose(out, inv) }); err != nil {
			return err
		}
		return auditOperator(ctx, tx, sc, out.ID, "tenant.created", createdByOperator(out))
	})
	return out, err
}

// awaitingOwner reports whether the tenant still waits for its first owner.
func awaitingOwner(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (bool, error) {
	var waiting bool
	err := tx.QueryRow(ctx, `SELECT awaiting_owner AND NOT EXISTS (SELECT 1 FROM membership m
		WHERE m.tenant_id = t.id AND m.tenant_role = 'owner') FROM tenant t WHERE id = $1`, tenantID).Scan(&waiting)
	return waiting, mapErr(err)
}

// ownerArrived ends the wait: an invitation still open to make someone else the first owner stops working, so that a
// tenant that got its owner another way (a user import) does not get a second one from it.
func ownerArrived(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `UPDATE tenant SET awaiting_owner = false WHERE id = $1 AND awaiting_owner`, tenantID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return revokeOwnerInvitations(ctx, tx, tenantID)
}

func revokeOwnerInvitations(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE invitation SET state = 'revoked' WHERE tenant_id = $1 AND tenant_role = 'owner'
		AND state = 'pending'`, tenantID)
	return err
}

// latestOwnerInvitation is the newest owner invitation of a tenant.
func latestOwnerInvitation(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (Invitation, error) {
	return scanInvitation(tx.QueryRow(ctx, `SELECT `+invitationCols+` FROM invitation
		WHERE tenant_id = $1 AND tenant_role = 'owner' ORDER BY created_at DESC, id DESC LIMIT 1`, tenantID))
}

// OwnerInvitation is the owner invitation of a tenant waiting for its first owner (operators). ErrNotFound when the
// tenant is not waiting.
func (s *Store) OwnerInvitation(ctx context.Context, sc Scope, tenantID uuid.UUID) (Invitation, error) {
	var out Invitation
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		waiting, err := awaitingOwner(ctx, tx, tenantID)
		if err == nil && !waiting {
			err = ErrNotFound
		}
		if err != nil {
			return err
		}
		out, err = latestOwnerInvitation(ctx, tx, tenantID)
		return err
	})
	return out, err
}

// SendOwnerInvitation invites the first owner of a tenant that waits for one again, with a new link, to email or
// (empty) to the address invited last. Earlier links stop working.
func (s *Store) SendOwnerInvitation(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewInvitation,
	compose func(Tenant, Invitation) Email) (Invitation, error) {
	in.TenantRole = "owner"
	var out Invitation
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// the order an acceptance locks in: the invitation, then the tenant
		if _, err := tx.Exec(ctx, `SELECT 1 FROM invitation WHERE tenant_id = $1 AND tenant_role = 'owner'
			AND state = 'pending' FOR UPDATE`, tenantID); err != nil {
			return err
		}
		t, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1 FOR UPDATE`, tenantID))
		if err != nil {
			return err
		}
		waiting, err := awaitingOwner(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if !waiting {
			return errHasOwner
		}
		if t.Status != "active" {
			return fmt.Errorf("%w: the tenant is %s; its owner can be invited while it is active", ErrConflict, t.Status)
		}
		if strings.TrimSpace(in.Email) == "" {
			last, err := latestOwnerInvitation(ctx, tx, tenantID)
			if errors.Is(err, ErrNotFound) {
				return invalid("email is required")
			}
			if err != nil {
				return err
			}
			in.Email = last.Email
		}
		if err := in.check(); err != nil {
			return err
		}
		if err := revokeOwnerInvitations(ctx, tx, tenantID); err != nil {
			return err
		}
		if out, err = createInvitation(ctx, tx, tenantID, in, func(inv Invitation) Email { return compose(t, inv) }); err != nil {
			return err
		}
		// without the address: it is a person's, and the tenant's log has it
		return auditOperator(ctx, tx, sc, tenantID, "owner_invitation.sent", map[string]any{"invitation_id": out.ID})
	})
	return out, err
}
