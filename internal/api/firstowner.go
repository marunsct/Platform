// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"

	"github.com/marunsct/Platform/internal/store"
)

// A tenant an operator creates for a customer (spec §5.3): it has no member until the invited owner accepts. The
// operator never joins it.

// createdTenant is a tenant just made, with the link of its owner's invitation when it awaits one: without a mail
// server the operator passes the link on. The link is not stored.
type createdTenant struct {
	store.Tenant
	AcceptURL string `json:"accept_url,omitempty"`
}

// createTenantAwaitingOwner is POST /v1/tenants with owner_email (operators; the caller checks).
func (s *Server) createTenantAwaitingOwner(w http.ResponseWriter, r *http.Request, in store.NewTenant, email string) {
	token, err := newInvitationToken()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	t, err := s.store.CreateTenantAwaitingOwner(r.Context(), operatorScope(r), in,
		store.NewInvitation{Email: email, InvitedBy: principalFrom(r.Context()).UserID, Token: token},
		s.composeOwner(r, token))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // the link is a secret
	writeJSON(w, http.StatusCreated, createdTenant{t, s.acceptLink(token)})
}

// composeOwner writes the owner invitation, in the same words as any invitation.
func (s *Server) composeOwner(r *http.Request, token string) func(store.Tenant, store.Invitation) store.Email {
	return func(t store.Tenant, inv store.Invitation) store.Email {
		return s.composeFor(r, t.Name, token)(inv)
	}
}

// getOwnerInvitation is GET /admin/v1/tenants/{tid}/owner-invitation: 404 unless the tenant waits for its first owner.
func (s *Server) getOwnerInvitation(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	inv, err := s.store.OwnerInvitation(r.Context(), operatorScope(r), tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// sendOwnerInvitation is POST /admin/v1/tenants/{tid}/owner-invitation {email?}: send it again, or to another address.
func (s *Server) sendOwnerInvitation(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Email string `json:"email"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	token, err := newInvitationToken()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	inv, err := s.store.SendOwnerInvitation(r.Context(), operatorScope(r), tid,
		store.NewInvitation{Email: in.Email, InvitedBy: principalFrom(r.Context()).UserID, Token: token},
		s.composeOwner(r, token))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // the link is a secret
	writeJSON(w, http.StatusOK, invitationOut{inv, s.acceptLink(token)})
}
