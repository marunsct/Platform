// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Audit log (TS9, technical specification §13): tenant owners and admins read, export and verify their tenant's
// chain; operators read every chain.

// maxAuditActions is how many action prefixes one request may give.
const maxAuditActions = 10

// auditQuery reads ?actor, ?action (prefixes, any of which matches: given again, or separated by commas), ?via
// (assistant: only changes made through the assistant), ?outcome (refused: only what was refused), ?from and ?to (RFC 3339).
func auditQuery(w http.ResponseWriter, r *http.Request) (store.AuditQuery, bool) {
	q := r.URL.Query()
	out := store.AuditQuery{Actor: q.Get("actor"), Via: q.Get("via")}
	for _, a := range strings.Split(strings.Join(q["action"], ","), ",") {
		if a != "" {
			out.Actions = append(out.Actions, a)
		}
	}
	if len(out.Actions) > maxAuditActions {
		problem(w, http.StatusBadRequest, "bad-request", "action can be given at most "+strconv.Itoa(maxAuditActions)+" times")
		return out, false
	}
	if out.Via != "" && out.Via != store.ViaAssistant {
		problem(w, http.StatusBadRequest, "bad-request", "via must be "+store.ViaAssistant)
		return out, false
	}
	switch q.Get("outcome") {
	case "":
	case "refused":
		out.Refused = true
	default:
		problem(w, http.StatusBadRequest, "bad-request", "outcome must be refused")
		return out, false
	}
	for name, dst := range map[string]**time.Time{"from": &out.From, "to": &out.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				problem(w, http.StatusBadRequest, "bad-request", name+" must be an RFC 3339 time")
				return out, false
			}
			*dst = &t
		}
	}
	return out, true
}

// writeAuditPage answers a page of the log. Its next_cursor is always there: null on the last page. ?include=names
// adds what the ids in it are called, as far as sc sees them; an operator token, which reads no accounts, gets no
// people's names.
func (s *Server) writeAuditPage(w http.ResponseWriter, r *http.Request, sc store.Scope, q store.AuditQuery,
	page store.Page) {
	include, ok := includeNames(w, r)
	if !ok {
		return
	}
	q.Limit = page.Size() + 1
	items, err := s.store.ListAudit(r.Context(), sc, q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items, next := cutPage(items, page, auditCursor)
	out := listPage(items, next)
	if next == "" {
		out["next_cursor"] = nil
	}
	if include {
		people := principalFrom(r.Context()).OperatorTokenID == uuid.Nil
		if out["names"], err = s.store.AuditNames(r.Context(), sc, items, people); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// includeNames reads ?include=names.
func includeNames(w http.ResponseWriter, r *http.Request) (include, ok bool) {
	switch r.URL.Query().Get("include") {
	case "":
		return false, true
	case "names":
		return true, true
	}
	problem(w, http.StatusBadRequest, "bad-request", "include must be names")
	return false, false
}

func auditCursor(e store.AuditEvent) string { return strconv.FormatInt(e.ID, 10) }

// auditPage reads what auditQuery does, and ?cursor= and ?limit=.
func auditPage(w http.ResponseWriter, r *http.Request) (store.AuditQuery, store.Page, bool) {
	page, ok := pageOf(w, r)
	if !ok {
		return store.AuditQuery{}, page, false
	}
	q, ok := auditQuery(w, r)
	if !ok {
		return q, page, false
	}
	q.Before, ok = idCursor(w, page)
	return q, page, ok
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	q, page, ok := auditPage(w, r)
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q.Tenant = &tid
	s.writeAuditPage(w, r, sc, q, page)
}

// exportAudit streams the tenant's chain oldest first as NDJSON, one event per line with its hashes, so the
// receiver can check the chain itself. ?from and ?to narrow it by time.
func (s *Server) exportAudit(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	q, ok := auditQuery(w, r)
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.auditExports.enter(w, tid, exportRetry) {
		return
	}
	defer s.auditExports.leave(tid)
	if err := s.store.RecordAudit(r.Context(), sc, tid, "audit.exported", "tenants/"+tid.String()+"/audit",
		map[string]any{"from": q.From, "to": q.To}); err != nil {
		s.fail(w, r, err)
		return
	}
	s.streamChain(w, r, sc, tid, q)
}

// streamChain writes the chain as NDJSON. A file cut short must not read as the whole log: a failure before the
// first byte answers an error, and a later one drops the connection.
func (s *Server) streamChain(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID, q store.AuditQuery) {
	enc := json.NewEncoder(w)
	flusher, _ := w.(http.Flusher)
	rc := http.NewResponseController(w)
	var after int64
	for {
		page, err := s.store.AuditChain(r.Context(), sc, tid, after, 1000, q.From, q.To)
		if err != nil {
			if after == 0 {
				s.fail(w, r, err)
				return
			}
			// the status line has gone; a cut-off stream is how the client learns
			s.log.ErrorContext(r.Context(), "audit export failed", "err", err)
			panic(http.ErrAbortHandler)
		}
		if after == 0 {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Content-Disposition", `attachment; filename="audit.ndjson"`)
			w.Header().Set("Cache-Control", "no-store")
		}
		for _, e := range page {
			if err := enc.Encode(e); err != nil {
				return
			}
			after = e.Seq
		}
		if flusher != nil {
			flusher.Flush()
		}
		if len(page) < 1000 {
			return
		}
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	}
}

func (s *Server) verifyAudit(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	full, ok := fullParam(w, r)
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeVerification(w, r, sc, tid, full)
}

// How long a check made for a request may take: it stops after fullCheckBudget with what it has, and
// fullCheckTimeout ends a read that hangs.
const (
	fullCheckBudget  = 20 * time.Second
	fullCheckTimeout = 25 * time.Second
)

func fullParam(w http.ResponseWriter, r *http.Request) (full, ok bool) {
	v := r.URL.Query().Get("full")
	if v == "" {
		return false, true
	}
	full, err := strconv.ParseBool(v)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "full must be true or false")
		return false, false
	}
	return full, true
}

// writeVerification answers audit:verify: from what the background verification stored, or, with full or when it has
// not taken the chain yet, by checking the chain now for as long as a request may. An answer that does not cover the
// chain up to a head or a break is 202 with "complete": false and the position reached.
func (s *Server) writeVerification(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID, full bool) {
	var out store.AuditVerification
	var found bool
	var err error
	if full {
		if !s.auditChecks.enter(w, tid, verifyRetry) {
			return
		}
		defer s.auditChecks.leave(tid)
	} else {
		if out, found, err = s.store.StoredAuditVerification(r.Context(), sc, tid); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if !found {
		ctx, cancel := context.WithTimeout(r.Context(), fullCheckTimeout)
		defer cancel()
		if out, err = s.store.VerifyAuditFrom(ctx, sc, tid, 0, "", fullCheckBudget); err != nil {
			s.fail(w, r, err)
			return
		}
		if out.FirstBreak != nil {
			s.log.ErrorContext(ctx, "audit chain is broken: history was changed outside maturad", "chain", tid,
				"seq", out.FirstBreak.Seq, "reason", out.FirstBreak.Reason)
			// only a full check asked for is kept: a first look leaves the chain to the background verification
			if full {
				if _, err := s.store.RecordAuditBreak(ctx, tid, out); err != nil {
					s.log.WarnContext(ctx, "audit break not recorded", "chain", tid, "err", err)
				}
			}
		}
	}
	status := http.StatusOK
	if !out.Complete {
		status = http.StatusAccepted
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, out)
}

// adminTenant reads ?tenant: a tenant id, "installation" for events with no tenant, or nothing for every event.
func adminTenant(w http.ResponseWriter, r *http.Request, q *store.AuditQuery) bool {
	switch v := r.URL.Query().Get("tenant"); v {
	case "":
	case "installation":
		q.Installation = true
	default:
		id, err := uuid.Parse(v)
		if err != nil {
			problem(w, http.StatusBadRequest, "bad-request", "tenant must be a tenant id or installation")
			return false
		}
		q.Tenant = &id
	}
	return true
}

func (s *Server) adminListAudit(w http.ResponseWriter, r *http.Request) {
	q, page, ok := auditPage(w, r)
	if !ok || !adminTenant(w, r, &q) {
		return
	}
	s.writeAuditPage(w, r, operatorScope(r), q, page)
}

// adminVerifyAudit verifies one chain: ?tenant=<id>, or the installation chain without it.
func (s *Server) adminVerifyAudit(w http.ResponseWriter, r *http.Request) {
	var q store.AuditQuery
	if !adminTenant(w, r, &q) {
		return
	}
	tid := uuid.Nil
	if q.Tenant != nil {
		tid = *q.Tenant
	}
	full, ok := fullParam(w, r)
	if !ok {
		return
	}
	s.writeVerification(w, r, operatorScope(r), tid, full)
}

// --- streaming destinations ---------------------------------------------------------------------------------------

func (s *Server) listAuditSinks(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.ListAuditSinks(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) createAuditSink(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Kind     string `json:"kind"`
		URL      string `json:"url"`
		Backfill bool   `json:"backfill"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Kind != "" && in.Kind != "webhook" {
		problem(w, http.StatusUnprocessableEntity, "invalid", "kind must be webhook")
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.CreateAuditSink(r.Context(), sc, s.keys, tid, in.URL, in.Backfill)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchAuditSink(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var in struct {
		URL    *string `json:"url"`
		Status *string `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.UpdateAuditSink(r.Context(), sc, tid, id, store.WebhookPatch{URL: in.URL, Status: in.Status})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteAuditSink(w http.ResponseWriter, r *http.Request) {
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
	if err := s.store.DeleteAuditSink(r.Context(), sc, tid, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
