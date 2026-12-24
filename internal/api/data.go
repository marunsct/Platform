// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// The app data map's lifecycle (ADR 0012 §7.2, package W6): an app's declared map, the read-only logins an operator
// registers for counting, the approval of a map, the runs that count an organisation's rows, and what an organisation
// is shown. Routes that approve what a deletion removes, or register a login that can delete, are never reachable
// with an operator token (operatortokens.go).

// operatorActorID is who an operator's entry is recorded for: the person, or the token that did it.
func operatorActorID(r *http.Request) uuid.UUID {
	p := principalFrom(r.Context())
	if p.UserID != uuid.Nil {
		return p.UserID
	}
	return p.OperatorTokenID
}

func (s *Server) adminAppData(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.AppDataInfo(r.Context(), operatorScope(r), r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// adminDataGrants prints the statements that make a least-privilege login for the map (technical specification
// §7.9.7): the operator or the app's developer runs them; Matura never does.
func (s *Server) adminDataGrants(w http.ResponseWriter, r *http.Request) {
	purpose, role := r.URL.Query().Get("purpose"), r.URL.Query().Get("role")
	if purpose == "" {
		purpose = store.DataLoginCheck
	}
	if purpose != store.DataLoginCheck && purpose != store.DataLoginDelete {
		problem(w, http.StatusUnprocessableEntity, "invalid", "purpose must be check or delete")
		return
	}
	if !store.ValidDataRole(role) {
		problem(w, http.StatusUnprocessableEntity, "invalid", "role is required: a plain role name of up to 63 characters")
		return
	}
	m, err := s.store.DataMapOf(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("service"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	text, err := datamap.Grants(m, purpose, role)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// adminDataAction handles POST /admin/v1/apps/{slug}/data/{service}:approve, a person's own decision.
func (s *Server) adminDataAction(w http.ResponseWriter, r *http.Request) {
	service, ok := strings.CutSuffix(r.PathValue("service"), ":approve")
	if !ok || service == "" {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	if !personalOperator(w, r) {
		return
	}
	var in struct {
		MapHash string `json:"map_hash"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.MapHash == "" {
		problem(w, http.StatusUnprocessableEntity, "invalid", "map_hash is required: the hash of the map you saw")
		return
	}
	out, err := s.store.ApproveDataMap(r.Context(), operatorScope(r), r.PathValue("slug"), service, in.MapHash,
		principalFrom(r.Context()).UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// dataLoginPurpose gives a handler the purpose its route names; the delete and export logins are a person's own decision.
func (s *Server) dataLogin(purpose string, h func(w http.ResponseWriter, r *http.Request, purpose string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if purpose != store.DataLoginCheck && !personalOperator(w, r) {
			return
		}
		h(w, r, purpose)
	}
}

func (s *Server) putDataLogin(w http.ResponseWriter, r *http.Request, purpose string) {
	var in struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Database string `json:"database"`
		Username string `json:"username"`
		Password string `json:"password"`
		SSLMode  string `json:"sslmode"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.PutDataLogin(r.Context(), operatorScope(r), s.keys, r.PathValue("slug"), r.PathValue("service"),
		purpose, operatorActorID(r), store.NewDataLogin{Host: in.Host, Port: in.Port, Database: in.Database,
			Username: in.Username, Password: in.Password, SSLMode: in.SSLMode})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// deleteDataLogin removes a login. While organisations' deletions depend on the check login, only a person may remove
// it, with a reason (?reason=, or {"reason": …} in the body), recorded with held: true (review H4, M7).
func (s *Server) deleteDataLogin(w http.ResponseWriter, r *http.Request, purpose string) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	if in.Reason == "" {
		in.Reason = r.URL.Query().Get("reason")
	}
	p := principalFrom(r.Context())
	err := s.store.RemoveDataLoginWith(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("service"),
		purpose, store.DataLoginRemoval{Person: p.Operator && p.isPerson() && !p.ServiceAccount, Reason: in.Reason})
	var inUse *store.LoginInUseError
	if errors.As(err, &inUse) {
		problemWith(w, http.StatusConflict, "data-held", inUse.Error(), map[string]any{"deletions": inUse.Deletions})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dataLoginTestEvery is how often one login may be tested: the test opens a connection to the registered address and
// says whether something answered there, which must not become a way to look over a network quickly (review M7).
const dataLoginTestEvery = 30 * time.Second

// testDataLogin connects with the registered login and says, by codes, whether Matura may use it.
func (s *Server) testDataLogin(w http.ResponseWriter, r *http.Request, purpose string) {
	key := r.PathValue("slug") + "/" + r.PathValue("service") + "/" + purpose
	if wait := s.dataLoginTests.take(key, time.Now()); wait > 0 {
		rateLimited(w, "data-login-test", wait)
		return
	}
	t := &placement.DataLogins{Store: s.store, Keys: s.keys}
	login, res, err := t.Test(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("service"), purpose)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"login": login, "result": res})
}

// queueDataRun asks the provisioner for a plan or a check of a binding.
func (s *Server) queueDataRun(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Kind string `json:"kind"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.QueueDataRun(r.Context(), operatorScope(r), tid, r.PathValue("app"), r.PathValue("service"),
		in.Kind)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

// queueIsolationRun asks the provisioner for an isolation check of an app's service (ADR 0012 §8).
func (s *Server) queueIsolationRun(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.QueueIsolationRun(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("service"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

// appIsolation is the latest isolation result of each of the app's services, with the evidence's age.
func (s *Server) appIsolation(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.AppIsolation(r.Context(), operatorScope(r), r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listBindingDataRuns(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	q := store.DataRunQuery{TenantID: tid, App: r.PathValue("app"), Service: r.PathValue("service"),
		Kind: r.URL.Query().Get("kind"), State: r.URL.Query().Get("state")}
	out, next, err := s.store.ListDataRuns(r.Context(), operatorScope(r), q, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out), "next_cursor": next})
}

func (s *Server) listDataRuns(w http.ResponseWriter, r *http.Request) {
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	qs := r.URL.Query()
	q := store.DataRunQuery{App: qs.Get("app"), Kind: qs.Get("kind"), State: qs.Get("state"), Held: qs.Get("held") == "true"}
	out, next, err := s.store.ListDataRuns(r.Context(), operatorScope(r), q, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out), "next_cursor": next})
}

func (s *Server) getDataRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	out, err := s.store.GetDataRun(r.Context(), operatorScope(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// tenantAppData is what an organisation's admins are shown about what an app holds and who deletes it (ADR 0012 §9).
func (s *Server) tenantAppData(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.TenantAppData(r.Context(), sc, tid, r.PathValue("app"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// how the app keeps organisations apart: information, so a failure to read it leaves it out
	if lv, err := s.levels.get(r.Context(), tid, []string{out.App}, s.store.PublicLevels); err != nil {
		s.log.WarnContext(r.Context(), "reading an app's isolation level", "err", err)
	} else if l, ok := lv[out.App]; ok {
		out.Isolation = &l
	}
	writeJSON(w, http.StatusOK, out)
}

// tenantDataRun is one report of the organisation's own, without what names the installation's servers.
func (s *Server) tenantDataRun(w http.ResponseWriter, r *http.Request) {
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
	out, err := s.store.TenantDataRun(r.Context(), sc, tid, r.PathValue("app"), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// appData is the calling app's maps with their hashes and approvals: what the agent beside the app runs.
func (s *Server) appData(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	out, err := s.store.AppMaps(r.Context(), app)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": out})
}

// loginTests spaces the connection tests of each registered login.
type loginTests struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// take says how long the caller must wait before testing this login again, and records the test when it may go on.
func (l *loginTests) take(key string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	if at, ok := l.last[key]; ok && now.Sub(at) < dataLoginTestEvery {
		return dataLoginTestEvery - now.Sub(at)
	}
	for k, at := range l.last { // a short map: logins are few
		if now.Sub(at) >= dataLoginTestEvery {
			delete(l.last, k)
		}
	}
	l.last[key] = now
	return 0
}

// dataHeld answers a vouch the latest check disagrees with.
func dataHeld(w http.ResponseWriter, err error) bool {
	var held *store.DataHeldError
	if !errors.As(err, &held) {
		return false
	}
	problemWith(w, http.StatusConflict, "data-held", held.Error(), map[string]any{"run_id": held.RunID,
		"result": held.Result, "totals": held.Totals, "tables_with_rows": held.TablesWithRows})
	return true
}
