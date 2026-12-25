// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// API keys for scripts (docs/guide/api-keys.md): people make their own, owners and admins those of service accounts,
// and the app a key is for asks here what it may do.

// failAPIKey is fail, with the refusals of a new key.
func (s *Server) failAPIKey(w http.ResponseWriter, r *http.Request, err error) {
	var refused *store.APIKeyError
	switch {
	case errors.Is(err, store.ErrNotServiceAccount):
		problem(w, http.StatusNotFound, "not-found", "no active service account of this organisation has this id; "+
			"keys are for people and service accounts")
	case !errors.As(err, &refused):
		s.fail(w, r, err)
	case refused.Code == store.APIKeySecondFactor:
		needSecondFactor(w, s.bearerChallenge(), "This organisation requires a second factor, and an API key works "+
			"without one. Sign in again with your second factor (acr_values=2) to make a key.")
	case refused.Code == store.APIKeysOff:
		problem(w, http.StatusForbidden, "api-keys-off", refused.Msg)
	case refused.Code == store.APIKeyLimit:
		problem(w, http.StatusConflict, "api-key-limit", refused.Msg)
	default:
		problem(w, http.StatusUnprocessableEntity, "api-key-wider", refused.Msg)
	}
}

type newAPIKeyIn struct {
	App           string   `json:"app"`
	Name          string   `json:"name"`
	Permissions   []string `json:"permissions"`
	ExpiresInDays *int     `json:"expires_in_days"`
}

func (in newAPIKeyIn) key() store.NewAPIKey {
	return store.NewAPIKey{App: in.App, Name: in.Name, Permissions: in.Permissions, ExpiresInDays: in.ExpiresInDays}
}

// makeAPIKey answers a request for a key with the key, this once.
func (s *Server) makeAPIKey(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID, in store.NewAPIKey) {
	out, err := s.store.CreateAPIKey(r.Context(), sc, tid, in)
	if err != nil {
		s.failAPIKey(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, out)
}

// GET /v1/me/api-keys: the person's keys in every organisation. The route is personOnly, as the two below.
func (s *Server) myAPIKeys(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.MyAPIKeys(r.Context(), principalFrom(r.Context()).UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(out, ""))
}

// POST /v1/me/api-keys
func (s *Server) createMyAPIKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TenantID uuid.UUID `json:"tenant_id"`
		newAPIKeyIn
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, in.TenantID, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := principalFrom(r.Context())
	key := in.key()
	key.Holder, key.SecondFactor = p.UserID, p.SecondFactor
	s.makeAPIKey(w, r, sc, in.TenantID, key)
}

// DELETE /v1/me/api-keys/{id}: also in an organisation that is suspended or that they were removed from.
func (s *Server) revokeMyAPIKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.RevokeMyAPIKey(r.Context(), principalFrom(r.Context()).UserID, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// holderParam reads the query parameter holder; nil when it is not given.
func holderParam(w http.ResponseWriter, r *http.Request) (*uuid.UUID, bool) {
	raw := r.URL.Query().Get("holder")
	if raw == "" {
		return nil, true
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "holder must be an id")
		return nil, false
	}
	return &id, true
}

// GET /v1/tenants/{tid}/api-keys?holder=
func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	holder, ok := holderParam(w, r)
	if !ok {
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	out, next, err := s.store.TenantAPIKeys(r.Context(), sc, tid, holder, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(out, next))
}

// GET /v1/tenants/{tid}/api-key-options?holder=: what a key of the caller could carry, or, for owners and admins, one
// of the service account holder names.
func (s *Server) apiKeyOptions(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	holder, ok := holderParam(w, r)
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, holder != nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := principalFrom(r.Context()).UserID
	if holder != nil {
		id = *holder
	} else if _, ok := person(w, r); !ok {
		return
	}
	out, err := s.store.APIKeyOptions(r.Context(), sc, tid, id, holder != nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /v1/tenants/{tid}/agents/{id}/api-keys: a key for a service account.
func (s *Server) createAgentAPIKey(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in newAPIKeyIn
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	key := in.key()
	key.Holder, key.Service = id, true
	s.makeAPIKey(w, r, sc, tid, key)
}

// DELETE /v1/tenants/{tid}/api-keys/{id}: anyone's key in the organisation.
func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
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
	if err := s.store.RevokeAPIKey(r.Context(), sc, tid, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type apiKeyAnswer struct {
	Active    bool                   `json:"active"`
	TTL       int                    `json:"ttl,omitempty"` // seconds the app may keep this answer
	Principal *store.APIKeyPrincipal `json:"principal,omitempty"`
}

// POST /v1/apps/{app}/api-keys:verify: whom a key the app was sent acts as, and what it may do there now. Why a key
// is not active is not said.
func (s *Server) verifyAPIKey(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	var in struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &in) {
		return
	}
	// also keeps the answer from being stored and replayed under an Idempotency-Key, which would outlive a revocation
	w.Header().Set("Cache-Control", "no-store")
	p, err := s.store.VerifyAPIKey(r.Context(), app, in.Key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// Looked up first, counted after: a working key is served however many wrong ones an app was sent, since
		// whoever sends those need not know any secret.
		if ok, retry := s.limits.failures.Take("apikey " + app.ID.String()); !ok {
			rateLimited(w, "auth", retry)
			return
		}
		writeJSON(w, http.StatusOK, apiKeyAnswer{})
	case err != nil:
		s.fail(w, r, err)
	default:
		// never past the key's own end
		left := min(store.APIKeyTTL, time.Until(p.APIKey.ExpiresAt))
		writeJSON(w, http.StatusOK, apiKeyAnswer{Active: true, TTL: max(1, int(math.Floor(left.Seconds()))), Principal: &p})
	}
}
