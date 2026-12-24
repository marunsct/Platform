// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant"
	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/providers"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/store"
)

// The in-product assistant's routes (docs/review/2026-11-29-assistant.md §11.4, §12.1). The orchestrator is package
// assistant; this file gives it the HTTP routes, the model configuration and its switch, and (assistant_dispatch.go)
// the Dispatcher that makes its API calls through this server's own handler as the request's user.
//
// Off means off (§11.3): without EnableAssistant (MATURA_ASSISTANT=off) only GET /v1/assistant is served, answering
// {"enabled": false}; every other assistant route answers 404 like any unknown route, and no provider is built.

// AssistantConfig turns the assistant's routes on. The model itself is configured on Installation › Assistant and
// stored (assistant_settings); it starts disabled, so a new installation still makes no connection.
type AssistantConfig struct {
	Limits assistant.Limits
	// Development allows the fake provider (MATURA_ENV=development).
	Development bool
	// Build makes a provider from a configuration; nil is providers.New. Tests give a fake.
	Build provider.Builder
	// FakeScript is what the development model "fake" answers (MATURA_ASSISTANT_FAKE_SCRIPT), from its first reply
	// again each time the configuration is applied. Only with Development.
	FakeScript *provider.Script
	// DocBase is where citations link: the guides at the running release's tag.
	DocBase string
	// Poll is how often the stored configuration's version is read, so that every replica follows a change; 0 is
	// 10 seconds.
	Poll time.Duration
	// KeepAlive is how often a quiet answer's stream sends a comment line; 0 is 15 seconds.
	KeepAlive time.Duration
	Now       func() time.Time
}

// assistantPoll is how often RunAssistant reads the stored configuration's version.
const assistantPoll = 10 * time.Second

type assistantState struct {
	svc   *assistant.Service
	cat   *catalogue.Catalogue
	sw    *provider.Switch
	build provider.Builder
	opts  provider.ValidateOptions
	fake  *provider.Script
	poll  time.Duration
	alive time.Duration
	now   func() time.Time

	mu       sync.Mutex // serialises apply
	settings atomic.Pointer[provider.Settings]
	local    atomic.Bool
	lastErr  atomic.Pointer[string]
	tests    *ratelimit.Limiter // connection tests per operator
	budget   int64
}

// EnableAssistant builds the assistant and applies the stored model configuration. Without it the assistant does
// not exist on this installation (MATURA_ASSISTANT=off). RunAssistant keeps the configuration in step afterwards.
func (s *Server) EnableAssistant(ctx context.Context, c AssistantConfig) error {
	cat, err := catalogue.Default()
	if err != nil {
		return err
	}
	ix, err := knowledge.Default()
	if err != nil {
		return err
	}
	// the task registry is checked against the catalogue and the API's schema here: a bad one stops the start
	forms, err := assistant.DefaultTasks(cat)
	if err != nil {
		return err
	}
	build := c.Build
	if build == nil {
		build = providers.New
	}
	a := &assistantState{cat: cat, build: build, opts: provider.ValidateOptions{Development: c.Development},
		fake: c.FakeScript,
		poll: c.Poll, alive: c.KeepAlive, now: c.Now, budget: c.Limits.DailyTokenBudget,
		tests: ratelimit.New(ratelimit.Limit{Rate: 6.0 / 60, Burst: 6})}
	if a.poll <= 0 {
		a.poll = assistantPoll
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.alive <= 0 {
		a.alive = assistantKeepAlive
	}
	a.sw = provider.NewSwitch(build, a.opts)
	a.settings.Store(&provider.Settings{})
	a.svc, err = assistant.New(assistant.Options{Catalogue: cat, Knowledge: ix, Models: a.sw,
		Settings: func(context.Context) (provider.Settings, error) { return *a.settings.Load(), nil },
		Store:    assistant.NewStore(s.store, s.keys), Limits: c.Limits, ModelIsLocal: a.local.Load,
		DocBase: c.DocBase, Forms: forms, Now: c.Now, Log: s.log})
	if err != nil {
		return err
	}
	s.assistant = a
	st, err := s.store.AssistantSettings(ctx)
	if err != nil {
		return err
	}
	s.applyAssistant(st)
	return nil
}

// RunAssistant reads the stored configuration's version every 10 seconds and applies a change, so that a change made
// on another replica takes effect here without a restart. It returns when ctx ends.
func (s *Server) RunAssistant(ctx context.Context) {
	a := s.assistant
	if a == nil {
		return
	}
	t := time.NewTicker(a.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.syncAssistant(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("assistant: reading the model configuration failed", "err", err)
			}
		}
	}
}

// syncAssistant applies the stored configuration when its version is not the one in use.
func (s *Server) syncAssistant(ctx context.Context) error {
	a := s.assistant
	v, err := s.store.AssistantSettingsVersion(ctx)
	if err != nil || v == a.settings.Load().Version {
		return err
	}
	st, err := s.store.AssistantSettings(ctx)
	if err != nil {
		return err
	}
	s.applyAssistant(st)
	return nil
}

// applyAssistant makes st the configuration in use: the switch gets its provider, or none when it is disabled or
// cannot be built (the reason is kept for the operator's page).
func (s *Server) applyAssistant(st provider.Settings) {
	a := s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if cur := a.settings.Load(); cur.Version > st.Version || cur.Version == st.Version && st.Version > 0 {
		return // this one or a newer one was applied meanwhile: the poll and a change can both bring it
	}
	a.settings.Store(&st)
	none := ""
	if !st.Enabled {
		a.sw.Off()
		a.local.Store(false)
		a.lastErr.Store(&none)
		return
	}
	cfg, err := st.Config(s.keys)
	if err == nil && cfg.Kind == provider.Fake && a.opts.Development {
		cfg.Script = a.fake
	}
	if err == nil {
		err = a.sw.Set(cfg)
	}
	if err != nil {
		a.sw.Off()
		msg := provider.Clean(err.Error(), cfg.APIKey)
		a.lastErr.Store(&msg)
		s.log.Warn("assistant: the stored model configuration cannot be used", "version", st.Version, "err", msg)
		return
	}
	a.lastErr.Store(&none)
	local := false
	// only an address the operator gave can be on their own network; the providers' public endpoints are not
	if cfg.BaseURL != "" && cfg.Kind != provider.Fake {
		rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		local, _ = provider.Reach(rctx, cfg, nil)
		cancel()
	}
	a.local.Store(local)
	s.log.Info("assistant model configuration in use", "version", st.Version, "provider", cfg.Kind, "model", cfg.Model,
		"level", st.Level, "local", local)
}

// assistantRoutes are the routes that exist only while the assistant does (GET /v1/assistant always exists).
func (s *Server) assistantRoutes() []route {
	return []route{
		{"GET /v1/tenants/{tid}/assistant/conversations", personOnly(s.listAssistantConversations)},
		{"POST /v1/tenants/{tid}/assistant/conversations", personOnly(s.startAssistantConversation)},
		{"DELETE /v1/tenants/{tid}/assistant/conversations", personOnly(s.deleteAssistantConversations)},
		{"GET /v1/tenants/{tid}/assistant/conversations/{id}", personOnly(s.getAssistantConversation)},
		{"DELETE /v1/tenants/{tid}/assistant/conversations/{id}", personOnly(s.deleteAssistantConversation)},
		{assistantTurnPattern, personOnly(s.assistantTurn)},
		{"POST /v1/tenants/{tid}/assistant/conversations/{id}/turn:stop", personOnly(s.stopAssistantTurn)},
		{"GET /v1/tenants/{tid}/assistant/conversations/{id}/options", personOnly(s.listAssistantOptions)},
		{"POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks", personOnly(s.startAssistantTask)},
		// {form_id}:submit, {form_id}:cancel
		{"POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks/{form_id}", personOnly(s.assistantTask)},
		{"POST /v1/tenants/{tid}/assistant/actions/{id}", personOnly(s.assistantAction)}, // {id}:confirm, {id}:cancel
		{"POST /v1/tenants/{tid}/assistant/actions:confirm", personOnly(s.confirmAssistantActions)},
		{"GET /admin/v1/assistant", s.getAssistantSettings},
		{"PATCH /admin/v1/assistant", s.updateAssistantSettings},
		{"POST /admin/v1/assistant:test", s.testAssistantSettings},
	}
}

// assistantTurnPattern streams; it is exempt from the idempotency recorder and from the request deadline.
const assistantTurnPattern = "POST /v1/tenants/{tid}/assistant/conversations/{id}/turns"

// assistantTurnPath says whether path is the turn route's.
func assistantTurnPath(path string) bool {
	parts := strings.Split(path, "/") // "", v1, tenants, {tid}, assistant, conversations, {id}, turns
	return len(parts) == 8 && parts[1] == "v1" && parts[2] == "tenants" && parts[4] == "assistant" &&
		parts[5] == "conversations" && parts[7] == "turns"
}

// registerAssistant puts the assistant's routes on the API's router.
func (s *Server) registerAssistant(api *http.ServeMux) {
	s.handle(api, "GET /v1/assistant", personOnly(s.getAssistant))
	if s.assistant == nil {
		return
	}
	for _, rt := range s.assistantRoutes() {
		s.handle(api, rt.pattern, rt.handler)
	}
}

// --- helpers ------------------------------------------------------------------------------------------------------

// assistantFail answers err: a refusal of the assistant as its problem, anything else as fail does.
func (s *Server) assistantFail(w http.ResponseWriter, r *http.Request, err error) {
	if p, ok := assistant.AsProblem(err); ok {
		if p.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int((p.RetryAfter+time.Second-1)/time.Second)))
		}
		if len(p.Fields) > 0 { // a task form's errors, at their fields
			problemWith(w, p.Status, p.Code, p.Detail, map[string]any{"fields": p.Fields})
			return
		}
		problem(w, p.Status, p.Code, p.Detail)
		return
	}
	if errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "conflict", "the form changed meanwhile; read the conversation again")
		return
	}
	s.fail(w, r, err)
}

// assistantPrincipal is who the request acts for in the path's organisation: any member (support access, which is
// read-only, included). The API decides again on every call the assistant makes.
func (s *Server) assistantPrincipal(w http.ResponseWriter, r *http.Request) (assistant.Principal, bool) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return assistant.Principal{}, false
	}
	return s.assistantPrincipalIn(w, r, tid)
}

func (s *Server) assistantPrincipalIn(w http.ResponseWriter, r *http.Request, tid uuid.UUID) (assistant.Principal, bool) {
	_, m, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return assistant.Principal{}, false
	}
	return assistantPrincipalOf(r, tid, m), true
}

// assistantPrincipalOf is who the request acts for as m in the organisation tid.
func assistantPrincipalOf(r *http.Request, tid uuid.UUID, m store.Membership) assistant.Principal {
	p := principalFrom(r.Context())
	role := m.TenantRole
	if role == "support" || role == "operator" {
		role = ""
	}
	return assistant.Principal{UserID: p.UserID, TenantID: tid, Email: p.Email, TenantRole: role,
		Operator: p.Operator}
}

// noStore marks a response that must not be kept by the browser or a proxy.
func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

// --- availability -------------------------------------------------------------------------------------------------

// assistantAvailability is GET /v1/assistant: whether the caller may use the assistant, with ?tenant= in that
// organisation. Owners and admins also see the organisation's own setting and this month's usage.
type assistantAvailability struct {
	assistant.Availability
	Organisation *assistantOrganisation `json:"organisation,omitempty"`
}

type assistantOrganisation struct {
	// Setting is the organisation's own choice: on, off, or default (the installation's default applies).
	Setting string `json:"setting"`
	// CanChange: only owners change it (PATCH /v1/tenants/{tid} with "assistant").
	CanChange       bool   `json:"can_change"`
	MonthTokens     int64  `json:"month_tokens"`
	MonthTokenLimit *int64 `json:"month_token_limit"`
}

func (s *Server) getAssistant(w http.ResponseWriter, r *http.Request) {
	a := s.assistant
	off := assistantAvailability{Availability: assistant.Availability{Reason: assistant.ReasonInstallation}}
	if a == nil {
		writeJSON(w, http.StatusOK, off)
		return
	}
	pr := assistant.Principal{UserID: principalFrom(r.Context()).UserID, Operator: principalFrom(r.Context()).Operator}
	inactive := false
	if raw := r.URL.Query().Get("tenant"); raw != "" {
		tid, err := uuid.Parse(raw)
		if err != nil {
			problem(w, http.StatusNotFound, "not-found", "not found")
			return
		}
		_, m, err := s.tenantAccess(r, tid, false)
		switch {
		// its members are told that a suspended organisation, or one being deleted, has no assistant (reason
		// inactive) rather than refused: the portal asks on every page it shows them
		case errors.Is(err, errTenantSuspended) || errors.Is(err, errTenantPendingDeletion):
			inactive = true
		case err != nil:
			s.fail(w, r, err)
			return
		default:
			pr = assistantPrincipalOf(r, tid, m)
		}
	}
	av, err := a.svc.Available(r.Context(), pr)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	if inactive && av.Enabled { // the installation's answer, without the organisation's
		av = assistant.Availability{Reason: assistant.ReasonInactive}
	}
	out := assistantAvailability{Availability: av}
	if av.Reason == assistant.ReasonInstallation || av.Reason == assistant.ReasonUnavailable {
		writeJSON(w, http.StatusOK, out) // nothing more is said about an assistant that is not there
		return
	}
	if pr.TenantID != uuid.Nil && (pr.TenantRole == "owner" || pr.TenantRole == "admin") {
		sc := store.Scope{UserID: pr.UserID}.InTenant(pr.TenantID)
		g, err := s.store.AssistantGate(r.Context(), sc, pr.TenantID, pr.UserID, a.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		setting := "default"
		if g.Tenant != nil {
			setting = map[bool]string{true: "on", false: "off"}[*g.Tenant]
		}
		out.Organisation = &assistantOrganisation{Setting: setting, CanChange: pr.TenantRole == "owner",
			MonthTokens: g.MonthTokens, MonthTokenLimit: g.MonthTokenLimit}
	}
	writeJSON(w, http.StatusOK, out)
}

// --- conversations ------------------------------------------------------------------------------------------------

func (s *Server) listAssistantConversations(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	items, err := s.assistant.svc.Conversations(r.Context(), p)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	noStore(w)
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(items)})
}

func (s *Server) startAssistantConversation(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	var in struct{}
	if !decodeOptional(w, r, &in) {
		return
	}
	c, err := s.assistant.svc.StartConversation(r.Context(), p)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	noStore(w)
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) getAssistantConversation(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	th, err := s.assistant.svc.Conversation(r.Context(), p, id)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	th.Messages, th.Actions = nonNil(th.Messages), nonNil(th.Actions)
	noStore(w)
	writeJSON(w, http.StatusOK, th)
}

func (s *Server) deleteAssistantConversation(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.assistant.svc.DeleteConversation(r.Context(), p, id); err != nil {
		s.assistantFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteAssistantConversations(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	n, err := s.assistant.svc.DeleteConversations(r.Context(), p)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}

// --- a turn -------------------------------------------------------------------------------------------------------

// assistantKeepAlive is how often a comment line goes out on a quiet stream, so that proxies keep it open.
const assistantKeepAlive = 15 * time.Second

// assistantWriteWait is how long one event's write may take before the stream is given up.
const assistantWriteWait = 30 * time.Second

// assistantTurn sends the person's message and streams the turn as server-sent events (§12.1): one "event:" and
// one "data:" line (JSON) per event, a comment line every 15 seconds, and the write deadline extended per write so
// that a long turn is not cut by the server's write timeout. A refusal before the turn starts is a problem response.
// If the connection drops, the turn finishes on the server within its limits; the portal reads the conversation
// again. stopAssistantTurn ends it.
func (s *Server) assistantTurn(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	// one of message, answer (to the latest question) and repeat (Propose it again)
	var in struct {
		Message string            `json:"message"`
		Answer  *assistant.Answer `json:"answer"`
		Repeat  *struct {
			ActionID uuid.UUID `json:"action_id"`
		} `json:"repeat"`
		Page   string `json:"page"`
		Record string `json:"record"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Page) > 300 || len(in.Record) > 100 {
		problem(w, http.StatusBadRequest, "bad-request", "page is at most 300 characters and record at most 100")
		return
	}
	if in.Answer != nil && (in.Answer.AskID == uuid.Nil || len(in.Answer.Values) > 3) ||
		in.Repeat != nil && in.Repeat.ActionID == uuid.Nil {
		problem(w, http.StatusBadRequest, "bad-request", "answer needs ask_id and a list of values per question; repeat needs action_id")
		return
	}
	req := assistant.TurnRequest{Principal: p, ConversationID: id, Message: in.Message, Answer: in.Answer,
		Page: in.Page, Record: in.Record, Dispatcher: s.dispatcher(r)}
	if in.Repeat != nil {
		req.Repeat = in.Repeat.ActionID
	}
	t, err := s.assistant.svc.StartTurn(r.Context(), req)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{}) // the body is read; the server's read timeout must not end the stream
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
	var mu sync.Mutex                // the turn and the keep-alive write in turn
	broken := false
	write := func(b []byte) {
		mu.Lock()
		defer mu.Unlock()
		if broken {
			return
		}
		_ = rc.SetWriteDeadline(time.Now().Add(assistantWriteWait))
		if _, err := w.Write(b); err != nil {
			broken = true
			return
		}
		if err := rc.Flush(); err != nil {
			broken = true
		}
	}
	mu.Lock()
	_ = rc.SetWriteDeadline(time.Now().Add(assistantWriteWait))
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	mu.Unlock()
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(s.assistant.alive)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				write([]byte(": keep-alive\n\n"))
			}
		}
	}()
	t.Run(r.Context(), func(ev assistant.Event) {
		data, err := json.Marshal(ev.Data)
		if err != nil {
			data = []byte(`{}`)
		}
		write([]byte("event: " + ev.Type + "\ndata: " + string(data) + "\n\n"))
	})
	close(done)
	wg.Wait()
}

// stopAssistantTurn is POST …/conversations/{id}/turn:stop: the person's Stop. It ends their running answer, on whichever
// replica it runs, and answers once it has ended. It works while the assistant is turned off, too.
func (s *Server) stopAssistantTurn(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var in struct{}
	if !decodeOptional(w, r, &in) {
		return
	}
	stopped, err := s.assistant.svc.StopTurn(r.Context(), p, id)
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"stopped": stopped})
}

// listAssistantOptions is GET …/conversations/{id}/options?source=&arg=&q=: the records that a form's or a question's
// choice searches, read as the person. No model call.
func (s *Server) listAssistantOptions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	q, ok := searchOf(w, r)
	if !ok {
		return
	}
	arg := r.URL.Query().Get("arg")
	if len(arg) > 100 {
		problem(w, http.StatusBadRequest, "bad-request", "arg is at most 100 characters")
		return
	}
	opts, more, err := s.assistant.svc.Options(r.Context(), assistant.OptionSearch{Principal: p, ConversationID: id,
		Source: r.URL.Query().Get("source"), Arg: arg, Query: q, Dispatcher: s.dispatcher(r)})
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	noStore(w)
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(opts), "more": more})
}

// --- task forms ---------------------------------------------------------------------------------------------------

// startAssistantTask is POST …/conversations/{id}/tasks {"task"}: the person starts a task's form from the panel (a
// task card, a next step). No model call; the form is stored in the conversation and answered (201).
func (s *Server) startAssistantTask(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var in struct {
		Task string `json:"task"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Task == "" || len(in.Task) > 64 {
		problem(w, http.StatusBadRequest, "bad-request", "task is a task's id")
		return
	}
	f, err := s.assistant.svc.StartTask(r.Context(), assistant.TaskStart{Principal: p, ConversationID: id, Task: in.Task,
		Dispatcher: s.dispatcher(r)})
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	noStore(w)
	writeJSON(w, http.StatusCreated, f)
}

// assistantTask is POST …/conversations/{id}/tasks/{form_id}:submit {"values": {…}}, which proposes the form's
// change (201 {action, form}; nothing is executed), and …/{form_id}:cancel, which closes the form (200, the form).
func (s *Server) assistantTask(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	conv, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	raw, verb, _ := strings.Cut(r.PathValue("form_id"), ":")
	formID, err := uuid.Parse(raw)
	if err != nil || (verb != "submit" && verb != "cancel") {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	noStore(w)
	if verb == "cancel" {
		var in struct{}
		if !decodeOptional(w, r, &in) {
			return
		}
		f, err := s.assistant.svc.CancelTask(r.Context(), p, conv, formID)
		if err != nil {
			s.assistantFail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, f)
		return
	}
	var in struct {
		Values map[string]any `json:"values"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Values) > 50 {
		problem(w, http.StatusBadRequest, "bad-request", "a form has at most 50 values")
		return
	}
	res, err := s.assistant.svc.SubmitTask(r.Context(), assistant.TaskSubmit{Principal: p, ConversationID: conv,
		FormID: formID, Values: in.Values, Dispatcher: s.dispatcher(r)})
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

// --- confirmations ------------------------------------------------------------------------------------------------

// assistantOutcome is a confirmed action's result for the person's screen: the action as it now stands and the API's
// whole answer, which may hold a one-time value (shown in the portal's shown-once dialog). It is sent with
// Cache-Control: no-store, and never stored or given to the model.
type assistantOutcome struct {
	Action store.AssistantAction `json:"action"`
	// Status is the API's status code for the call; 0 when it was not made.
	Status int `json:"status"`
	// Body is the API's JSON answer when it succeeded (null for none); Problem its problem document when it did not.
	Body    json.RawMessage `json:"body"`
	Problem json.RawMessage `json:"problem"`
	// Next are the steps offered once the change is done, written by the server.
	Next []assistant.NextStep `json:"next"`
}

func outcomeOf(r assistant.ConfirmResult) assistantOutcome {
	out := assistantOutcome{Action: r.Action, Status: r.Response.Status, Body: json.RawMessage("null"),
		Problem: json.RawMessage("null"), Next: nonNil(r.Next)}
	body := r.Response.Body
	if len(body) == 0 || !json.Valid(body) {
		return out
	}
	if strings.HasPrefix(r.Response.Header.Get("Content-Type"), "application/problem+json") || r.Response.Status >= 400 {
		out.Problem = body
	} else {
		out.Body = body
	}
	return out
}

// assistantAction is POST …/assistant/actions/{id}:confirm (body {"typed": "…"} for a sensitive proposal) and
// …/{id}:cancel.
func (s *Server) assistantAction(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	raw, verb, _ := strings.Cut(r.PathValue("id"), ":")
	id, err := uuid.Parse(raw)
	if err != nil || (verb != "confirm" && verb != "cancel") {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		Typed string `json:"typed"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	noStore(w)
	if verb == "cancel" {
		a, err := s.assistant.svc.Cancel(r.Context(), p, id)
		if err != nil {
			s.assistantFail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
		return
	}
	res, err := s.assistant.svc.Confirm(r.Context(), assistant.ConfirmRequest{Principal: p, ActionID: id, Typed: in.Typed,
		Dispatcher: s.dispatcher(r)})
	if err != nil {
		s.assistantFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, outcomeOf(res))
}

// confirmAssistantActions confirms several change proposals of one turn together: body {"ids": […]}.
func (s *Server) confirmAssistantActions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.assistantPrincipal(w, r)
	if !ok {
		return
	}
	var in struct {
		IDs []uuid.UUID `json:"ids"`
	}
	if !decode(w, r, &in) {
		return
	}
	noStore(w)
	res, err := s.assistant.svc.ConfirmBatch(r.Context(), p, in.IDs, s.dispatcher(r))
	if err != nil && len(res) == 0 {
		s.assistantFail(w, r, err)
		return
	}
	out := make([]assistantOutcome, len(res))
	for i, x := range res {
		out[i] = outcomeOf(x)
	}
	if err != nil { // a server failure part of the way: what was done is said, and the rest was not tried
		s.log.ErrorContext(r.Context(), "assistant: a batch confirmation stopped", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out, "complete": err == nil})
}

// --- the model configuration (operators) --------------------------------------------------------------------------

// assistantSettingsView is GET /admin/v1/assistant: the stored configuration without the key (api_key_set,
// key_fingerprint and key_set_at say whether there is one), the state of this replica's switch and why it is not on,
// and today's usage across the installation.
type assistantSettingsView struct {
	provider.Public
	// Status is off (not turned on), on (a provider is built) or error (turned on, but the configuration cannot be
	// used: LastError says why).
	Status    string `json:"status"`
	LastError string `json:"last_error,omitempty"`
	// Endpoint is the address requests go to: the base URL, or the provider's public endpoint.
	Endpoint         string               `json:"endpoint,omitempty"`
	ModelIsLocal     bool                 `json:"model_is_local"`
	UsageToday       store.AssistantUsage `json:"usage_today"`
	DailyTokenBudget int64                `json:"daily_token_budget"`
	// Warnings are what an operator should know about the settings, one sentence each; empty for none.
	Warnings []string `json:"warnings"`
}

func (s *Server) assistantView(ctx context.Context, st provider.Settings) (assistantSettingsView, error) {
	a := s.assistant
	out := assistantSettingsView{Public: st.Public(), Status: "off", ModelIsLocal: a.local.Load(),
		DailyTokenBudget: a.budget, Endpoint: provider.Config{Kind: st.Kind, BaseURL: st.BaseURL}.Endpoint(),
		Warnings: []string{}}
	if a.budget == 0 {
		out.Warnings = append(out.Warnings, "no daily budget is set")
	}
	if st.Enabled {
		out.Status = "on"
		if a.sw.Provider() == nil {
			out.Status = "error"
			if e := a.lastErr.Load(); e != nil {
				out.LastError = *e
			}
		}
	}
	u, err := s.store.AssistantInstallationUsage(ctx, a.now())
	out.UsageToday = u
	return out, err
}

func (s *Server) getAssistantSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.AssistantSettings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if st.Version != s.assistant.settings.Load().Version {
		s.applyAssistant(st) // a change from another replica that the poll has not seen yet
	}
	out, err := s.assistantView(r.Context(), st)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	noStore(w)
	w.Header().Set("ETag", etag(int64(st.Version)))
	writeJSON(w, http.StatusOK, out)
}

// assistantUpdate is the body of PATCH /admin/v1/assistant and of a candidate to test: provider.Update, with the
// API key write-only.
type assistantUpdate struct {
	Enabled         *bool          `json:"enabled"`
	Provider        *provider.Kind `json:"provider"`
	BaseURL         *string        `json:"base_url"`
	Model           *string        `json:"model"`
	Effort          *string        `json:"effort"`
	MaxOutputTokens *int           `json:"max_output_tokens"`
	RefusalFallback *bool          `json:"refusal_fallback"`
	Label           *string        `json:"label"`
	Level           *string        `json:"level"`
	TenantDefault   *string        `json:"tenant_default"`
	APIKey          *string        `json:"api_key"`
	RemoveAPIKey    bool           `json:"remove_api_key"`
}

func (u assistantUpdate) update() provider.Update {
	out := provider.Update{Enabled: u.Enabled, Kind: u.Provider, BaseURL: u.BaseURL, Model: u.Model, Effort: u.Effort,
		MaxOutputTokens: u.MaxOutputTokens, RefusalFallback: u.RefusalFallback, Label: u.Label, Level: u.Level,
		TenantDefault: u.TenantDefault, RemoveKey: u.RemoveAPIKey}
	if u.APIKey != nil {
		k := provider.NewSecret(*u.APIKey)
		out.APIKey = &k
	}
	return out
}

// configProblem answers a configuration error with the field it is about.
func configProblem(w http.ResponseWriter, err error) bool {
	var ce *provider.ConfigError
	switch {
	case errors.As(err, &ce):
		problemWith(w, http.StatusBadRequest, "invalid-configuration", ce.Message, map[string]any{"field": ce.Field})
	case errors.Is(err, provider.ErrKeyElsewhere):
		problemWith(w, http.StatusBadRequest, "invalid-configuration", err.Error(), map[string]any{"field": "api_key"})
	default:
		return false
	}
	return true
}

func (s *Server) updateAssistantSettings(w http.ResponseWriter, r *http.Request) {
	var in assistantUpdate
	if !decode(w, r, &in) {
		return
	}
	want, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	a := s.assistant
	cur, err := s.store.AssistantSettings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if store.VersionChanged(want, int64(cur.Version)) {
		s.fail(w, r, store.ErrVersion)
		return
	}
	p := principalFrom(r.Context())
	next, ch, err := provider.Apply(cur, in.update(), s.keys, a.opts, a.now().UTC(), p.UserID.String())
	if err != nil {
		if !configProblem(w, err) {
			s.fail(w, r, err)
		}
		return
	}
	saved, err := s.store.PutAssistantSettings(r.Context(), operatorScope(r), cur.Version, next, ch)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.applyAssistant(saved)
	out, err := s.assistantView(r.Context(), saved)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	noStore(w)
	w.Header().Set("ETag", etag(int64(saved.Version)))
	writeJSON(w, http.StatusOK, out)
}

// assistantTestTimeout bounds a connection test, inside the request's own deadline.
const assistantTestTimeout = 20 * time.Second

// testAssistantSettings runs the connection test (§11.2) with the stored configuration, or with a candidate in the
// body (the form's contents, before saving) applied over it. A candidate without a key uses the stored one only for
// the address it was entered for. The answer holds codes and the provider's own short message, never a body or the
// model's text.
func (s *Server) testAssistantSettings(w http.ResponseWriter, r *http.Request) {
	a := s.assistant
	p := principalFrom(r.Context())
	if ok, retry := a.tests.Take(p.UserID.String()); !ok {
		rateLimited(w, "assistant_test", retry)
		return
	}
	var in assistantUpdate
	if !decodeOptional(w, r, &in) {
		return
	}
	cur, err := s.store.AssistantSettings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	cand, _, err := provider.Apply(cur, in.update(), s.keys, a.opts, a.now().UTC(), p.UserID.String())
	var cfg provider.Config
	if err == nil {
		cfg, err = cand.Config(s.keys)
	}
	if err == nil {
		err = cfg.Validate(a.opts)
	}
	var prov provider.Provider
	if err == nil {
		prov, err = a.build(cfg)
	}
	if err != nil {
		if !configProblem(w, err) {
			s.fail(w, r, err)
		}
		return
	}
	res := provider.Test(r.Context(), prov, assistantTestTimeout, a.svc.ProviderTools(cand)...)
	noStore(w)
	writeJSON(w, http.StatusOK, res)
}
