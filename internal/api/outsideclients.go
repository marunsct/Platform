// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Outside MCP clients (docs/guide/mcp-clients.md): Keycloak's extension asks, in the sign-in of one, what to show the
// person, and records what they allow. People, and owners and admins, see and end what is allowed.

// SetMCPClientHosts names the hosts outside MCP clients may come from (MATURA_MCP_CLIENT_HOSTS); none: they get nothing.
// Call it before Handler.
func (s *Server) SetMCPClientHosts(hosts []string) { s.store.SetMCPClientHosts(hosts) }

type outsideIn struct {
	UserID   uuid.UUID `json:"user_id"`
	ClientID string    `json:"client_id"`
	Resource string    `json:"resource"`
}

func (in outsideIn) request() store.OutsideRequest {
	return store.OutsideRequest{UserID: in.UserID, ClientID: in.ClientID, Resource: in.Resource}
}

func (in outsideIn) complete(w http.ResponseWriter) bool {
	if in.UserID == uuid.Nil || in.ClientID == "" {
		problem(w, http.StatusBadRequest, "bad-request", "user_id and client_id are required")
		return false
	}
	return true
}

// outsideClient answers what to ask the person, refused as token-context refuses (403 access_denied).
func (s *Server) outsideClient(w http.ResponseWriter, r *http.Request) {
	var in outsideIn
	if !decode(w, r, &in) || !in.complete(w) {
		return
	}
	out, err := s.store.OutsideClientRequest(r.Context(), in.request())
	if refusal(w, err) {
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// outsideConsent records what the person allowed on the page.
func (s *Server) outsideConsent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		outsideIn
		ClientName  string    `json:"client_name"`
		TenantID    uuid.UUID `json:"tenant_id"`
		Permissions []string  `json:"permissions"`
		Days        int       `json:"days"`
	}
	if !decode(w, r, &in) || !in.complete(w) {
		return
	}
	out, err := s.store.GrantOutsideConsent(r.Context(), store.NewOutsideConsent{OutsideRequest: in.request(),
		ClientName: in.ClientName, TenantID: in.TenantID, Permissions: in.Permissions, Days: in.Days})
	if refusal(w, err) {
		return
	}
	var wrong *store.InvalidError
	if errors.As(err, &wrong) { // the page's answer, which the extension shows it again for
		refusal(w, &store.TokenRefusal{Code: "invalid_answer", Msg: wrong.Msg})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/me/client-consents: the outside programs I let in. The route is personOnly, as the next.
func (s *Server) myClientConsents(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.MyOutsideConsents(r.Context(), principalFrom(r.Context()).UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(out, ""))
}

// DELETE /v1/me/client-consents/{id}
func (s *Server) withdrawMyClientConsent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.WithdrawMyOutsideConsent(r.Context(), principalFrom(r.Context()).UserID, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /v1/tenants/{tid}/client-consents: owners and admins.
func (s *Server) clientConsents(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	out, next, err := s.store.TenantOutsideConsents(r.Context(), sc, tid, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(out, next))
}

// DELETE /v1/tenants/{tid}/client-consents/{id}: owners and admins.
func (s *Server) withdrawClientConsent(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.WithdrawOutsideConsent(r.Context(), sc, tid, id, principalFrom(r.Context()).UserID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
