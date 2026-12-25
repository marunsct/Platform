// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Approvals: an app asks a person whether an agent may do something, and acts once (technical specification §20.6).

// How many requests for approval one app may make in one organisation: a burst, and then twelve a minute (per replica).
const (
	approvalRate  = 12.0 / 60
	approvalBurst = 24
)

// appApproval is an approval as its app sees it: id is the app's own.
type appApproval struct {
	ID         string     `json:"id"`
	State      string     `json:"state"`
	PersonID   uuid.UUID  `json:"person_id"`
	AgentID    uuid.UUID  `json:"agent_id"`
	Permission string     `json:"permission"`
	Summary    string     `json:"summary"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	DecidedAt  *time.Time `json:"decided_at"`
	UsedAt     *time.Time `json:"used_at"`
	URL        string     `json:"url"` // where the person answers
}

func (s *Server) appApprovalOut(a store.Approval) appApproval {
	return appApproval{ID: a.RequestID, State: a.State, PersonID: a.PersonID, AgentID: a.AgentID, Permission: a.Permission,
		Summary: a.Summary, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt, DecidedAt: a.DecidedAt, UsedAt: a.UsedAt,
		URL: s.approvalURL(a)}
}

func (s *Server) approvalURL(a store.Approval) string {
	return s.publicBase() + "/portal/account?approval=" + url.QueryEscape(a.ID.String())
}

// failApproval is fail, and 409 with the approval's state for what it does not allow now.
func (s *Server) failApproval(w http.ResponseWriter, r *http.Request, err error) {
	var ap *store.ApprovalError
	if !errors.As(err, &ap) {
		s.fail(w, r, err)
		return
	}
	var ext map[string]any
	if ap.State != "" {
		ext = map[string]any{"state": ap.State}
	}
	problemWith(w, http.StatusConflict, ap.Type, ap.Msg, ext)
}

// POST /v1/apps/{app}/tenants/{tid}/approvals {id, person_id, agent_id, permission, summary, expires_in?}: ask a person
// to approve what an agent wants to do. 201 when new, 200 with the approval as it is now for the same id again.
func (s *Server) requestApproval(w http.ResponseWriter, r *http.Request) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	if ok, retry := s.approvals.Take(app.ID.String() + " " + tid.String()); !ok {
		rateLimited(w, "app", retry)
		return
	}
	var in store.NewApproval
	if !decode(w, r, &in) {
		return
	}
	var compose func(store.Approval) store.Email
	if s.install.SMTPConfigured {
		compose = s.composeApproval
	}
	out, created, err := s.store.RequestApproval(r.Context(), app, tid, in, compose)
	if err != nil {
		s.failApproval(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, s.appApprovalOut(out))
}

// GET /v1/apps/{app}/tenants/{tid}/approvals/{id}: how a request stands.
func (s *Server) getApproval(w http.ResponseWriter, r *http.Request) {
	s.serveApproval(w, r, r.PathValue("id"), s.store.AppApproval)
}

// POST /v1/apps/{app}/tenants/{tid}/approvals/{id}:use: go on, once.
func (s *Server) approvalAction(w http.ResponseWriter, r *http.Request) {
	id, found := strings.CutSuffix(r.PathValue("id"), ":use")
	if !found {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	s.serveApproval(w, r, id, s.store.UseApproval)
}

func (s *Server) serveApproval(w http.ResponseWriter, r *http.Request, id string,
	do func(context.Context, store.App, uuid.UUID, string) (store.Approval, error)) {
	app, tid, ok := s.appTenant(w, r)
	if !ok {
		return
	}
	out, err := do(r.Context(), app, tid, id)
	if err != nil {
		s.failApproval(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.appApprovalOut(out))
}

// GET /v1/me/approvals?state=pending: what waits for my answer, and what I answered in the last 7 days.
func (s *Server) myApprovals(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state != "" && state != "pending" {
		problem(w, http.StatusBadRequest, "bad-request", "state can only be pending")
		return
	}
	out, err := s.store.MyApprovals(r.Context(), principalFrom(r.Context()).UserID, state == "pending")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// POST /v1/me/approvals/{id}:approve and {id}:refuse: my answer. It is an act in the organisation, so what the
// organisation asks of its members' requests (its allowed addresses, a session it has not ended) applies.
func (s *Server) decideApproval(w http.ResponseWriter, r *http.Request) {
	raw, answer, _ := strings.Cut(r.PathValue("id"), ":")
	id, err := uuid.Parse(raw)
	if err != nil || (answer != "approve" && answer != "refuse") {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	me := principalFrom(r.Context()).UserID
	tid, err := s.store.ApprovalTenant(r.Context(), me, id) // somebody else's is not found, whoever asks
	if err != nil {
		s.fail(w, r, err)
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.DecideApproval(r.Context(), sc, tid, me, id, answer == "approve")
	if err != nil {
		s.failApproval(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// inWord is a dot, or what is read as one, between two characters, where a mail program sees an address. One written
// "[.]" is not one any more.
var inWord = regexp.MustCompile(`([^\s\[])[.。．｡](\S)`)

// notALink writes an app's words so that no mail program makes a link of them.
func notALink(s string) string {
	s = strings.ReplaceAll(s, "://", "[:]//")
	for { // more than once for "a.b.c", whose dots share a character
		next := inWord.ReplaceAllString(s, "$1[.]$2")
		if next == s {
			return s
		}
		s = next
	}
}

// composeApproval writes the message to the person who is asked. Every sentence but the summary is Matura's own.
func (s *Server) composeApproval(a store.Approval) store.Email {
	// no header or line of its own, and no link either
	line := func(name string) string { return notALink(strings.Join(strings.Fields(name), " ")) }
	app, agent := line(a.AppName), line(a.AgentName)
	kind := "an agent"
	if a.AgentKind == "service" {
		kind = "a service account"
	}
	minutes := int(a.ExpiresAt.Sub(a.CreatedAt) / time.Minute)
	return store.Email{Subject: app + " asks for your approval", Body: fmt.Sprintf("Hello,\n\n"+
		"%s (%s in %s) wants to use %s in %s.\n\n    %s says: %s\n\n"+
		"Approve or refuse within %s:\n%s\n\n"+
		"If you did not expect this, refuse it or ignore this message.\n",
		agent, kind, line(a.TenantName), a.Permission, app, app, notALink(a.Summary), spoken(minutes), s.approvalURL(a))}
}
