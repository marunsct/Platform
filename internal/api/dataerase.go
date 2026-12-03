// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
)

// Erasing a person inside apps by the data map (ADR 0012 §23, package W11): what operators see of it and may say,
// what `matura data agent` runs and reports, and what an app that erases with its own code may report.

// agentErasureLimit caps one listing of an app's due erasures.
const agentErasureLimit = 100

// userDataErasures lists the erase runs of an erased person: the report per app kept with the erasure. Runs name the
// person by pseudonym only.
func (s *Server) userDataErasures(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	if _, err := s.store.GetUser(r.Context(), id); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.UserDataErasures(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// dataRunAction is {id}:vouch, an operator's word for a held erasure, from their own sign-in, with a reason.
func (s *Server) dataRunAction(w http.ResponseWriter, r *http.Request) {
	raw, ok := strings.CutSuffix(r.PathValue("id"), ":vouch")
	id, err := uuid.Parse(raw)
	if !ok || err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	if !personalOperator(w, r) {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.VouchErasure(r.Context(), operatorScope(r), id, in.Reason)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// appErasures lists the app's erase runs that `matura data agent` is to run now (delete.by: agent).
func (s *Server) appErasures(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	out, err := s.store.AgentErasures(r.Context(), app, agentErasureLimit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// appErasureReport is {run}:report: the engine's report of a turn of an erasure the agent ran.
func (s *Server) appErasureReport(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	raw, ok := strings.CutSuffix(r.PathValue("run"), ":report")
	id, err := uuid.Parse(raw)
	if !ok || err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		Report json.RawMessage `json:"report"`
	}
	if !decode(w, r, &in) {
		return
	}
	var rep datamap.Report
	if len(in.Report) == 0 || json.Unmarshal(in.Report, &rep) != nil {
		problem(w, http.StatusUnprocessableEntity, "invalid", "report is required: the engine's report of the erasure")
		return
	}
	out, err := s.store.AgentErasureReport(r.Context(), app, id, rep)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out.HideInstallation()
	writeJSON(w, http.StatusOK, out)
}

// appUserAction is {uid}:erased: an app that erases a person with its own code (delete.by: app) says what it erased.
// The counts are its own words, kept with the erasure.
func (s *Server) appUserAction(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	raw, ok := strings.CutSuffix(r.PathValue("uid"), ":erased")
	id, err := uuid.Parse(raw)
	if !ok || err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		Report json.RawMessage `json:"report"`
	}
	if !decode(w, r, &in) {
		return
	}
	report, err := store.ParseAppDataReport(in.Report)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	n, err := s.store.AppErasureClaim(r.Context(), app, id, report)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": n})
}
