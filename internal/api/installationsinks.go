// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// The installation's own audit log: its streaming destinations and its export, for operators
// (docs/review/2026-11-29-backend.md E6). They work as a tenant's do (audit.go), on the installation chain: the events
// with no tenant, which are what operators, apps' registrations and people's accounts did. A tenant's events never
// reach them. The /admin/v1 prefix already admits operators only; the destinations' rows are operators' only in the
// database too.

func (s *Server) listInstallationSinks(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.ListAuditSinks(r.Context(), operatorScope(r), uuid.Nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) createInstallationSink(w http.ResponseWriter, r *http.Request) {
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
	out, err := s.store.CreateAuditSink(r.Context(), operatorScope(r), s.keys, uuid.Nil, in.URL, in.Backfill)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // the signing secret is shown once
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchInstallationSink(w http.ResponseWriter, r *http.Request) {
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
	out, err := s.store.UpdateAuditSink(r.Context(), operatorScope(r), uuid.Nil, id,
		store.WebhookPatch{URL: in.URL, Status: in.Status})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteInstallationSink(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteAuditSink(r.Context(), operatorScope(r), uuid.Nil, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// exportInstallationAudit streams the installation chain oldest first as NDJSON, as a tenant's export does; ?from and
// ?to narrow it by time. The export is itself recorded.
func (s *Server) exportInstallationAudit(w http.ResponseWriter, r *http.Request) {
	q, ok := auditQuery(w, r)
	if !ok {
		return
	}
	if !s.auditExports.enter(w, uuid.Nil, exportRetry) {
		return
	}
	defer s.auditExports.leave(uuid.Nil)
	sc := operatorScope(r)
	if err := s.store.RecordAudit(r.Context(), sc, uuid.Nil, "audit.exported", "installation/audit",
		map[string]any{"from": q.From, "to": q.To}); err != nil {
		s.fail(w, r, err)
		return
	}
	s.streamChain(w, r, sc, uuid.Nil, q)
}
