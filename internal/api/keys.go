// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// Keys (TS17, technical specification §9): tenant keys, customer-managed keys, data keys for apps, and rewrapping
// stored secrets after a key-encryption key rotation.

// EnableTenantKeys turns on per-tenant keys over ring; customer (may be nil) allows tenants to bring their own key.
func (s *Server) EnableTenantKeys(ring *secrets.Ring, customer *secrets.CustomerKeys) {
	s.EnableTenantKeysTTL(ring, customer, 0)
}

// EnableTenantKeysTTL is EnableTenantKeys with how long unwrapped tenant keys are cached (default one minute; a
// tenant's revoked own key stops working within it).
func (s *Server) EnableTenantKeysTTL(ring *secrets.Ring, customer *secrets.CustomerKeys, ttl time.Duration) {
	s.ring = ring
	var cw store.CustomerWrapper
	if customer != nil && len(customer.Providers) > 0 {
		cw = customer.Wrapper
	}
	s.store.EnableTenantKeys(ring, cw, ttl).SetLogger(s.log)
}

// OpenTenantKeys is for a server with tenant keys turned off: what was sealed under them while they were on still
// opens, but no key is created, rotated or moved, and nothing new is sealed under one.
func (s *Server) OpenTenantKeys(ring *secrets.Ring, customer *secrets.CustomerKeys) {
	s.EnableTenantKeys(ring, customer)
	s.store.TenantKeys().OpenOnly()
}

// tenantKeys is the store's tenant keys for a request that manages or makes them; nil, with the answer written, when
// they are off.
func (s *Server) tenantKeys(w http.ResponseWriter) *store.TenantKeys {
	tk := s.store.TenantKeys()
	if !tk.Sealing() {
		problem(w, http.StatusNotImplemented, "tenant-keys-off", store.ErrTenantKeysOff.Error())
		return nil
	}
	return tk
}

// GET /v1/tenants/{tid}/keys: owners see the tenant key versions and whether their own key seals them.
func (s *Server) getTenantKeys(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	tk := s.tenantKeys(w)
	if tk == nil {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := tk.Info(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /v1/tenants/{tid}/keys:rotate: owners start a new tenant key version.
func (s *Server) rotateTenantKey(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	tk := s.tenantKeys(w)
	if tk == nil {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v, err := tk.Rotate(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": v})
}

// PUT /v1/tenants/{tid}/keys/provider {provider, config}: owners make their own key seal the tenant keys (BYOK).
func (s *Server) putKeyProvider(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	tk := s.tenantKeys(w)
	if tk == nil {
		return
	}
	var in struct {
		Provider string            `json:"provider"`
		Config   map[string]string `json:"config"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tk.SetProvider(r.Context(), sc, tid, in.Provider, secrets.KeyRef(in.Provider, in.Config), in.Config); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := tk.Info(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// DELETE /v1/tenants/{tid}/keys/provider: owners go back to the installation's key (their own key must still work).
func (s *Server) deleteKeyProvider(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	tk := s.tenantKeys(w)
	if tk == nil {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := tk.ClearProvider(r.Context(), sc, tid); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /v1/apps/{app}/tenants/{tid}/data-keys: a fresh data key for field encryption, plain and sealed under the
// tenant key. The app keeps the sealed form next to the data.
func (s *Server) newDataKey(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	tk := s.tenantKeys(w)
	if tk == nil {
		return
	}
	dk, err := tk.NewDataKey(r.Context(), app, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, dk)
}

// POST /v1/apps/{app}/tenants/{tid}/data-keys:unwrap {wrapped}: the plain data key again. 410 once the tenant is
// deleted and its keys destroyed; 503 when the tenant's own key refuses.
func (s *Server) unwrapDataKey(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	tk := s.store.TenantKeys() // opening keeps working when tenant keys are turned off
	if tk == nil {
		s.tenantKeys(w)
		return
	}
	var in struct {
		Wrapped []byte `json:"wrapped"`
	}
	if !decode(w, r, &in) {
		return
	}
	key, err := tk.UnwrapDataKey(r.Context(), app, tid, in.Wrapped)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"plaintext": key})
}

// GET /admin/v1/keys: which key-encryption keys the stored secrets need, so operators know when an earlier key can
// be removed.
func (s *Server) getKeys(w http.ResponseWriter, r *http.Request) {
	if s.ring == nil {
		problem(w, http.StatusNotImplemented, "keys-not-a-ring", "this server's keys cannot be rewrapped")
		return
	}
	res, err := s.store.KeyStatus(r.Context(), s.ring)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

// POST /admin/v1/keys:rewrap: operators re-seal every stored secret under the current key-encryption key, after
// which earlier keys can be dropped from the configuration. With "Prefer: respond-async" it answers 202 with a job
// that does the work (jobs.go).
func (s *Server) rewrapKeys(w http.ResponseWriter, r *http.Request) {
	if s.ring == nil {
		problem(w, http.StatusNotImplemented, "keys-not-a-ring", "this server's keys cannot be rewrapped")
		return
	}
	if respondAsync(r) {
		s.startJob(w, r, store.JobKeysRewrap, struct{}{})
		return
	}
	res, err := s.runRewrap(r.Context(), nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// runRewrap re-seals every stored secret; progress, when not nil, is told how many of them are done.
func (s *Server) runRewrap(ctx context.Context, progress func(done, total int)) (store.RewrapResult, error) {
	res, err := s.store.RewrapSecrets(ctx, s.ring, progress)
	for _, e := range res.Errors {
		s.log.WarnContext(ctx, "secret not rewrapped", "err", e)
	}
	return res, err
}
