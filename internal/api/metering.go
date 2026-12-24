// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Metering, quotas and billing links (TS18, technical specification §22).

func (s *Server) appTenant(w http.ResponseWriter, r *http.Request) (store.App, uuid.UUID, bool) {
	app, ok := ownApp(w, r)
	if !ok {
		return app, uuid.Nil, false
	}
	tid, ok := pathUUID(w, r, "tid")
	return app, tid, ok
}

// POST /v1/apps/{app}/tenants/{tid}/usage {events: [{id, meter, quantity, time}]}: report usage (idempotent by id).
func (s *Server) recordUsage(w http.ResponseWriter, r *http.Request) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	var in struct {
		Events []store.UsageEvent `json:"events"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.RecordUsage(r.Context(), app, tid, in.Events)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

// POST /v1/apps/{app}/tenants/{tid}/quota:consume {id, meter, quantity}: take quantity of a meter if the plan
// allows it, atomically. 200 with allowed true or false; a retry with the same id gets the first answer.
func (s *Server) consumeQuota(w http.ResponseWriter, r *http.Request) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	var in store.UsageEvent
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.ConsumeQuota(r.Context(), app, tid, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/apps/{app}/tenants/{tid}/entitlements: features, and this app's meters with their use, for SDK caches.
func (s *Server) appEntitlements(w http.ResponseWriter, r *http.Request) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	out, err := s.store.AppEntitlementsFor(r.Context(), app, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(out.Version, 10)+`"`)
	writeJSON(w, http.StatusOK, out)
}

// GET and PUT /admin/v1/tenants/{tid}/billing: operators link a tenant to its billing customer.
func (s *Server) getBillingCustomer(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	out, err := s.store.GetBillingCustomer(r.Context(), store.Scope{Operator: true}, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) putBillingCustomer(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Provider       string `json:"provider"`
		CustomerID     string `json:"customer_id"`
		SubscriptionID string `json:"subscription_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.SetBillingCustomer(r.Context(), store.Scope{Operator: true}, tid, in.Provider, in.CustomerID, in.SubscriptionID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /admin/v1/billing/exports: how far usage reached each billing provider.
func (s *Server) billingExports(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.BillingExports(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// POST /admin/v1/billing/exports/{provider}:rewind {from}: send usage from that time on that no provider was handed.
func (s *Server) billingExportAction(w http.ResponseWriter, r *http.Request) {
	provider, found := strings.CutSuffix(r.PathValue("provider"), ":rewind")
	if !found {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	if !personalOperator(w, r) {
		return
	}
	var in struct {
		From time.Time `json:"from"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.RewindBillingExport(r.Context(), operatorScope(r), provider, in.From)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /admin/v1/billing/dead-letters?cursor=&limit=: usage the billing provider refused, oldest first.
func (s *Server) listDeadLetters(w http.ResponseWriter, r *http.Request) {
	var after int64
	if v := r.URL.Query().Get("cursor"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			problem(w, http.StatusBadRequest, "bad-request", "cursor is not one this server returned")
			return
		}
		after = n
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			problem(w, http.StatusBadRequest, "bad-request", "limit is 1 to 1000")
			return
		}
		limit = n
	}
	items, err := s.store.DeadLetters(r.Context(), after, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var next *string
	if len(items) == limit {
		c := strconv.FormatInt(items[len(items)-1].ID, 10)
		next = &c
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(items), "next_cursor": next})
}

// POST /admin/v1/billing/dead-letters:replay: send all dead letters again, but those the provider may
// have counted.
func (s *Server) replayDeadLetters(w http.ResponseWriter, r *http.Request) { s.replay(w, r, 0) }

// POST /admin/v1/billing/dead-letters/{id}:replay: send one dead letter again.
func (s *Server) deadLetterAction(w http.ResponseWriter, r *http.Request) {
	raw, found := strings.CutSuffix(r.PathValue("id"), ":replay")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !found || err != nil || id < 1 {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	s.replay(w, r, id)
}

func (s *Server) replay(w http.ResponseWriter, r *http.Request, id int64) {
	n, err := s.store.ReplayDeadLetters(r.Context(), operatorScope(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"replayed": n})
}

// POST /v1/apps/{app}/tenants/{tid}/oversight: a person approved, rejected, overrode, interrupted or stopped what an
// agent did (§20.6). 201 when recorded, 200 for a retry of the same id.
func (s *Server) recordOversight(w http.ResponseWriter, r *http.Request) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	var in store.OversightEvent
	if !decode(w, r, &in) {
		return
	}
	created, err := s.store.RecordOversight(r.Context(), app, tid, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"id": in.ID, "recorded": created})
}
