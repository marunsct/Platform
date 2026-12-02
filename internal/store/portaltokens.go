// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// portalTokenContext works out the claims of a token for an organisation's own portal client (matura-portal-<tenant
// id>, docs/review/2026-11-30-portals-roles-linking.md §1.3): the organisation is the client's whatever matura_tenant
// says; the person must be an active member of it (not_a_member otherwise, so that no token at all, not even an ID
// token, is made for anyone else), the organisation open, its session limits and second-factor rule met. Claims:
// tid, the organisation's name claims and tenant roles; the audience is the portal client itself, never maturad's.
//
// ok is false when req.ClientID is no portal client maturad registered, and TokenContextFor goes on as before.
func (s *Store) portalTokenContext(ctx context.Context, req TokenRequest) (out TokenContext, ok bool, err error) {
	if !strings.HasPrefix(req.ClientID, PortalClientPrefix) {
		return out, false, nil
	}
	pc, err := s.PortalOfClient(ctx, req.ClientID)
	switch {
	case errors.Is(err, ErrNotFound):
		return out, false, nil // a client maturad did not register as a portal: whatever it is, not a portal
	case err != nil:
		return out, true, err
	}
	if !pc.Connected || !pc.PlanAllows || !s.externalPortalsAllowed() {
		return out, true, refuse("portal_disconnected", "this organisation's portal is not connected to Matura")
	}
	u, err := s.UpsertUser(ctx, req.User)
	if err != nil {
		return out, true, err
	}
	if u.Status != "active" {
		return out, true, refuse("user_inactive", "this account is deactivated")
	}
	if u.Kind != "human" {
		return out, true, refuse("not_a_member", "you are not a member of this organisation")
	}
	// an account made for a temporary-password invitation joins its tenant at its first sign-in (TS6), here too
	if err := s.AcceptTempPasswordInvitations(ctx, u.ID); err != nil {
		return out, true, err
	}
	out = TokenContext{TenantRoles: []string{}, Roles: []string{}, Versions: map[string]int64{"u": u.Version},
		Kind: u.Kind, Audience: pc.ClientID}
	err = s.tx(ctx, Scope{UserID: u.ID, TenantID: pc.TenantID}, func(tx pgx.Tx) error {
		// membership first: a person who is not a member learns nothing about the organisation, not even its state
		m, err := getMember(ctx, tx, pc.TenantID, u.ID, false)
		if errors.Is(err, ErrNotFound) || (err == nil && m.Status != "active") {
			return refuse("not_a_member", "you are not a member of this organisation")
		}
		if err != nil {
			return err
		}
		t, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1`, pc.TenantID))
		if err != nil {
			return err
		}
		if err := tenantRefusal(t); err != nil {
			return err
		}
		if err := checkSessionLimits(ctx, tx, t.ID, req); err != nil {
			return err
		}
		if err := checkSecondFactor(ctx, tx, t.ID, req); err != nil {
			return err
		}
		out.TenantID, out.TenantSlug, out.TenantRoles = &t.ID, t.Slug, []string{m.TenantRole}
		out.Versions["m"], out.Versions["t"] = m.Version, t.Version
		return nil
	})
	if err != nil {
		return TokenContext{}, true, err
	}
	return out, true, nil
}
