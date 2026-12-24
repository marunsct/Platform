// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/fake"
	"github.com/marunsct/Platform/internal/store"
)

// Fakes for the orchestrator's tests: a store in memory, a small API that answers like maturad's for the operations
// the tests use and records every call, and a model scripted step by step (internal/assistant/provider/fake) that can
// obey what it reads.

// --- the store ----------------------------------------------------------------------------------------------------

type fakeStore struct {
	mu        sync.Mutex
	gate      store.AssistantGate
	instUsage store.AssistantUsage
	usage     map[uuid.UUID]store.AssistantUsage // by user
	tenants   map[uuid.UUID]store.AssistantUsage // by organisation
	shared    bool                               // the installation has other organisations
	leases    map[string]uuid.UUID
	leaseOf   map[uuid.UUID]uuid.UUID // the conversation of a lease's turn
	stops     map[uuid.UUID]bool      // the leases marked to stop
	convs     map[uuid.UUID]*store.AssistantConversation
	msgs      map[uuid.UUID][]store.AssistantMessage
	actions   map[uuid.UUID]*store.AssistantAction
	refusals  []refusal
}

type refusal struct {
	op, reason string
	data       map[string]any
}

func newFakeStore() *fakeStore {
	return &fakeStore{gate: store.AssistantGate{PlanAllows: true, TenantStatus: "active"},
		usage: map[uuid.UUID]store.AssistantUsage{}, tenants: map[uuid.UUID]store.AssistantUsage{}, leases: map[string]uuid.UUID{},
		leaseOf: map[uuid.UUID]uuid.UUID{}, stops: map[uuid.UUID]bool{},
		convs: map[uuid.UUID]*store.AssistantConversation{}, msgs: map[uuid.UUID][]store.AssistantMessage{},
		actions: map[uuid.UUID]*store.AssistantAction{}}
}

func leaseKey(p Principal) string { return p.TenantID.String() + p.UserID.String() }

func (f *fakeStore) Gate(_ context.Context, p Principal, _ time.Time) (store.AssistantGate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.gate
	g.UserToday = f.usage[p.UserID]
	return g, nil
}

func (f *fakeStore) InstallationUsage(context.Context, time.Time) (store.AssistantUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.instUsage, nil
}

func (f *fakeStore) TenantUsage(_ context.Context, p Principal, _ time.Time) (store.AssistantUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tenants[p.TenantID], nil
}

func (f *fakeStore) Shared(context.Context, Principal) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shared, nil
}

func (f *fakeStore) AddUsage(_ context.Context, p Principal, _ time.Time, u store.AssistantUsage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := f.usage[p.UserID]
	cur.Turns += u.Turns
	cur.ToolCalls += u.ToolCalls
	cur.InputTokens += u.InputTokens
	cur.OutputTokens += u.OutputTokens
	f.usage[p.UserID] = cur
	mine := f.tenants[p.TenantID]
	mine.InputTokens += u.InputTokens
	mine.OutputTokens += u.OutputTokens
	f.tenants[p.TenantID] = mine
	f.instUsage.InputTokens += u.InputTokens
	f.instUsage.OutputTokens += u.OutputTokens
	return nil
}

func (f *fakeStore) AcquireTurn(_ context.Context, p Principal, conv uuid.UUID, _ time.Duration) (uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, busy := f.leases[leaseKey(p)]; busy {
		return uuid.Nil, store.ErrAssistantBusy
	}
	t := uuid.New()
	f.leases[leaseKey(p)], f.leaseOf[t] = t, conv
	return t, nil
}

func (f *fakeStore) ReleaseTurn(_ context.Context, p Principal, token uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leases[leaseKey(p)] == token {
		delete(f.leases, leaseKey(p))
	}
	return nil
}

func (f *fakeStore) StopTurn(_ context.Context, p Principal, id uuid.UUID) (uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.own(p, id); err != nil {
		return uuid.Nil, err
	}
	token, ok := f.leases[leaseKey(p)]
	if !ok || f.leaseOf[token] != id {
		return uuid.Nil, nil
	}
	f.stops[token] = true
	return token, nil
}

func (f *fakeStore) TurnState(ctx context.Context, p Principal, token uuid.UUID) (held, stop bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	held = f.leases[leaseKey(p)] == token
	return held, held && f.stops[token], nil
}

func (f *fakeStore) own(p Principal, id uuid.UUID) (*store.AssistantConversation, error) {
	c, ok := f.convs[id]
	if !ok || c.TenantID != p.TenantID || c.UserID != p.UserID {
		return nil, store.ErrNotFound
	}
	return c, nil
}

func (f *fakeStore) CreateConversation(_ context.Context, p Principal, title string, keep time.Duration) (store.AssistantConversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	c := &store.AssistantConversation{ID: uuid.New(), TenantID: p.TenantID, UserID: p.UserID, Title: title,
		CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(keep)}
	f.convs[c.ID] = c
	return *c, nil
}

func (f *fakeStore) Conversations(_ context.Context, p Principal, _ int) ([]store.AssistantConversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.AssistantConversation
	for _, c := range f.convs {
		if c.TenantID == p.TenantID && c.UserID == p.UserID {
			out = append(out, *c)
		}
	}
	return out, nil
}

func (f *fakeStore) Thread(_ context.Context, p Principal, id uuid.UUID) (store.AssistantThread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.own(p, id)
	if err != nil {
		return store.AssistantThread{}, err
	}
	th := store.AssistantThread{Conversation: *c, Messages: append([]store.AssistantMessage(nil), f.msgs[id]...)}
	for _, a := range f.actions {
		if a.ConversationID == id {
			th.Actions = append(th.Actions, *a)
		}
	}
	return th, nil
}

func (f *fakeStore) DeleteConversation(_ context.Context, p Principal, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.own(p, id); err != nil {
		return err
	}
	delete(f.convs, id)
	delete(f.msgs, id)
	return nil
}

func (f *fakeStore) DeleteConversations(_ context.Context, p Principal) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for id, c := range f.convs {
		if c.TenantID == p.TenantID && c.UserID == p.UserID {
			delete(f.convs, id)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) Append(_ context.Context, p Principal, id uuid.UUID, _ time.Duration, title string,
	msgs []store.NewAssistantMessage) ([]store.AssistantMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.own(p, id)
	if err != nil {
		return nil, err
	}
	if c.Title == "" {
		c.Title = title
	}
	var out []store.AssistantMessage
	for _, m := range msgs {
		mid := m.ID
		if mid == uuid.Nil {
			mid = uuid.New()
		}
		sm := store.AssistantMessage{ID: mid, Seq: len(f.msgs[id]) + 1, Role: m.Role, Content: m.Content,
			Citations: m.Citations, Model: m.Model, InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
			Tainted: m.Tainted, Origin: m.Origin, Choices: m.Choices, Widget: m.Widget, Steps: m.Steps, CreatedAt: time.Now()}
		f.msgs[id] = append(f.msgs[id], sm)
		out = append(out, sm)
	}
	return out, nil
}

func (f *fakeStore) UpdateWidget(_ context.Context, p Principal, conv, id uuid.UUID,
	change func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.own(p, conv); err != nil {
		return nil, err
	}
	for i, m := range f.msgs[conv] {
		if m.ID != id || m.Role != store.AssistantRoleWidget {
			continue
		}
		next, err := change(append(json.RawMessage(nil), m.Widget...))
		if err != nil {
			return nil, err
		}
		f.msgs[conv][i].Widget = next
		return next, nil
	}
	return nil, store.ErrNotFound
}

func (f *fakeStore) CreateAction(_ context.Context, p Principal, in store.NewAssistantAction) (store.AssistantAction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.own(p, in.ConversationID); err != nil {
		return store.AssistantAction{}, err
	}
	now := time.Now()
	a := &store.AssistantAction{ID: uuid.New(), TenantID: p.TenantID, UserID: p.UserID, ConversationID: in.ConversationID,
		TurnSeq: in.TurnSeq, OperationID: in.OperationID, Class: in.Class, Method: in.Method, Path: in.Path,
		Body: append([]byte(nil), in.Body...), CallSHA256: store.AssistantCallHash(in.Method, in.Path, in.Body),
		Card: in.Card, ConfirmWord: in.ConfirmWord, Tainted: in.Tainted, State: store.AssistantProposed,
		ExpiresAt: now.Add(store.AssistantActionTTL), CreatedAt: now}
	f.actions[a.ID] = a
	out := *a
	out.Body = nil
	return out, nil
}

func (f *fakeStore) find(p Principal, id uuid.UUID) (*store.AssistantAction, error) {
	a, ok := f.actions[id]
	if !ok || a.TenantID != p.TenantID || a.UserID != p.UserID {
		return nil, store.ErrNotFound
	}
	if a.State == store.AssistantProposed && time.Now().After(a.ExpiresAt) {
		a.State = store.AssistantExpired
	}
	return a, nil
}

func (f *fakeStore) Action(_ context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.find(p, id)
	if err != nil {
		return store.AssistantAction{}, err
	}
	out := *a
	out.Body = nil
	return out, nil
}

func (f *fakeStore) ClaimAction(_ context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.find(p, id)
	switch {
	case err != nil:
		return store.AssistantAction{}, err
	case a.State == store.AssistantExpired:
		return *a, store.ErrAssistantActionExpired
	case a.State != store.AssistantProposed:
		return *a, store.ErrAssistantActionDecided
	}
	a.State = store.AssistantExecuting
	if !bytes.Equal(store.AssistantCallHash(a.Method, a.Path, a.Body), a.CallSHA256) {
		a.State = store.AssistantRefused
		return *a, store.ErrAssistantActionTampered
	}
	return *a, nil
}

func (f *fakeStore) FinishAction(_ context.Context, p Principal, id uuid.UUID, state string, status int, requestID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.find(p, id)
	if err != nil {
		return err
	}
	if a.State != store.AssistantExecuting {
		return store.ErrNotFound
	}
	a.State, a.RequestID = state, requestID
	a.ResultStatus = &status
	return nil
}

func (f *fakeStore) CancelAction(_ context.Context, p Principal, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.find(p, id)
	if err != nil {
		return err
	}
	if a.State != store.AssistantProposed {
		return store.ErrAssistantActionDecided
	}
	a.State = store.AssistantCancelled
	return nil
}

func (f *fakeStore) RecordRefusal(_ context.Context, _ Principal, op, reason string, data map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusals = append(f.refusals, refusal{op: op, reason: reason, data: data})
	return nil
}

func (f *fakeStore) messages(id uuid.UUID) []store.AssistantMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.AssistantMessage(nil), f.msgs[id]...)
}

func (f *fakeStore) actionList() []store.AssistantAction {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.AssistantAction
	for _, a := range f.actions {
		out = append(out, *a)
	}
	return out
}

func (f *fakeStore) refused() []refusal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]refusal(nil), f.refusals...)
}

// --- the API ------------------------------------------------------------------------------------------------------

const secretCanary = "CANARY-ONE-TIME-SECRET-7f3a"

// fakeAPI answers like maturad for one organisation, as a caller with role. It records every call.
type fakeAPI struct {
	mu      sync.Mutex
	t       *testing.T
	tenant  uuid.UUID
	role    string
	members []map[string]any
	spaces  []map[string]any
	audit   []map[string]any
	support []map[string]any
	calls   []Call
	deny    map[string]bool // operations answered 403
}

var (
	annID = uuid.MustParse("0190a000-0000-7000-8000-000000000001")
	benID = uuid.MustParse("0190a000-0000-7000-8000-000000000002")
	miaID = uuid.MustParse("0190a000-0000-7000-8000-000000000003")
	// role collections: one a sign-up link may give, one that gives full access to an app
	salesID = uuid.MustParse("0190a000-0000-7000-8000-0000000000c1")
	keysID  = uuid.MustParse("0190a000-0000-7000-8000-0000000000c2")
	// an agent, and a member's consent for it
	botID     = uuid.MustParse("0190a000-0000-7000-8000-0000000000d1")
	consentID = uuid.MustParse("0190a000-0000-7000-8000-0000000000d2")
)

func newFakeAPI(t *testing.T, tenant uuid.UUID, role string) *fakeAPI {
	return &fakeAPI{t: t, tenant: tenant, role: role,
		members: []map[string]any{
			{"tenant_id": tenant.String(), "user_id": annID.String(), "tenant_role": "owner", "status": "active", "email": "ann@acme.example", "display_name": "Ann Owner"},
			{"tenant_id": tenant.String(), "user_id": benID.String(), "tenant_role": "admin", "status": "active", "email": "ben@acme.example", "display_name": "Ben Admin"},
			{"tenant_id": tenant.String(), "user_id": miaID.String(), "tenant_role": "member", "status": "active", "email": "mia@acme.example", "display_name": "Mia Member"},
		},
		spaces: []map[string]any{{"id": uuid.NewString(), "tenant_id": tenant.String(), "name": "Default", "status": "active", "is_default": true}},
	}
}

func (f *fakeAPI) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// changes are the calls that were not reads.
func (f *fakeAPI) changes() []Call {
	var out []Call
	for _, c := range f.Calls() {
		if c.Method != http.MethodGet {
			out = append(out, c)
		}
	}
	return out
}

func jsonResp(status int, v any, noStore bool) Response {
	raw, _ := json.Marshal(v)
	h := http.Header{"Content-Type": {"application/json"}}
	if noStore {
		h.Set("Cache-Control", "no-store")
	}
	return Response{Status: status, Header: h, Body: raw, RequestID: "req-" + uuid.NewString()[:8]}
}

func forbidden() Response {
	return jsonResp(http.StatusForbidden, map[string]any{"type": "about:blank", "title": "Forbidden", "status": 403,
		"code": "forbidden", "detail": "owners and admins only"}, false)
}

var agentBot = map[string]any{"id": botID.String(), "name": "Report bot", "client_id": "agent-report", "status": "active"}

func (f *fakeAPI) collections() []map[string]any {
	return []map[string]any{
		{"id": salesID.String(), "tenant_id": f.tenant.String(), "name": "Sales", "description": "", "on_join": false,
			"items": []map[string]any{{"app": "notes", "role": "editor", "full_access": false}}},
		{"id": keysID.String(), "tenant_id": f.tenant.String(), "name": "Full control", "description": "Everything in Notes",
			"on_join": false, "items": []map[string]any{{"app": "notes", "role": "owner", "full_access": true}}}}
}

func (f *fakeAPI) Do(_ context.Context, c Call) (Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	base := "/v1/tenants/" + f.tenant.String()
	if strings.HasPrefix(c.Path, "/admin/") || strings.Contains(c.Path, "/assistant") {
		f.t.Errorf("the orchestrator asked for %s %s", c.Method, c.Path)
		return jsonResp(http.StatusNotFound, map[string]any{"status": 404}, false), nil
	}
	if strings.HasPrefix(c.Path, "/v1/tenants/") && !strings.HasPrefix(c.Path, base) {
		f.t.Errorf("a call left the conversation's organisation: %s", c.Path)
		return jsonResp(http.StatusNotFound, map[string]any{"status": 404}, false), nil
	}
	admin := f.role == "owner" || f.role == "admin"
	if f.deny[c.OperationID] {
		return forbidden(), nil
	}
	switch c.OperationID {
	case "listTenantApps":
		return jsonResp(200, map[string]any{"items": []map[string]any{{"app": "notes", "status": "enabled"},
			{"app": "old", "status": "disabled"}}}, false), nil
	case "listAppRoles":
		if !strings.Contains(c.Path, "/apps/notes/") {
			return jsonResp(http.StatusNotFound, map[string]any{"status": 404}, false), nil
		}
		return jsonResp(200, map[string]any{"items": []map[string]any{{"app": "notes", "name": "editor", "description": "Edits notes"},
			{"app": "notes", "name": "viewer", "description": nil}}}, false), nil
	case "listMembers":
		found := []map[string]any{}
		for _, m := range f.members { // the name or address holds q, case aside
			if text := strings.ToLower(fmt.Sprint(m["display_name"], "\n", m["email"])); strings.Contains(text, strings.ToLower(c.Query.Get("q"))) {
				found = append(found, m)
			}
		}
		return jsonResp(200, map[string]any{"items": found}, false), nil
	case "getTenant":
		return jsonResp(200, map[string]any{"id": f.tenant, "slug": "acme", "name": "Acme", "kind": "company", "status": "active"}, false), nil
	case "listWorkspaces":
		return jsonResp(200, map[string]any{"items": f.spaces}, false), nil
	case "listApps":
		return jsonResp(200, map[string]any{"items": []map[string]any{{"id": uuid.NewString(), "slug": "notes", "name": "Notes"}}}, false), nil
	case "listInvitations":
		return jsonResp(200, map[string]any{"items": []any{}}, false), nil
	case "listAudit":
		return jsonResp(200, map[string]any{"items": f.audit, "next_cursor": nil}, false), nil
	case "listTenantSupportAccess":
		return jsonResp(200, map[string]any{"items": f.support}, false), nil
	case "getSecurityPolicy":
		return jsonResp(200, map[string]any{"tenant_id": f.tenant, "require_mfa": true, "version": 3}, false), nil
	case "getLauncher":
		return jsonResp(200, map[string]any{"items": []map[string]any{{"app": "notes", "name": "Notes",
			"url": "https://notes.example/t/acme", "launchable": true}}}, true), nil
	case "getMe":
		return jsonResp(200, map[string]any{"id": annID, "email": "ann@acme.example"}, false), nil
	case "createWorkspace":
		if !admin {
			return forbidden(), nil
		}
		var in map[string]any
		_ = json.Unmarshal(c.Body, &in)
		w := map[string]any{"id": uuid.NewString(), "tenant_id": f.tenant.String(), "name": in["name"], "status": "active"}
		f.spaces = append(f.spaces, w)
		return jsonResp(201, w, false), nil
	case "listRoleCollections":
		return jsonResp(200, map[string]any{"items": f.collections()}, false), nil
	case "getRoleCollection":
		for _, rc := range f.collections() {
			if strings.HasSuffix(c.Path, "/"+rc["id"].(string)) {
				return jsonResp(200, rc, false), nil
			}
		}
	case "listAgents":
		return jsonResp(200, map[string]any{"items": []map[string]any{agentBot}}, false), nil
	case "getAgent":
		if strings.HasSuffix(c.Path, "/"+botID.String()) {
			return jsonResp(200, agentBot, false), nil
		}
	case "listMyConsents", "listAgentConsents":
		return jsonResp(200, map[string]any{"items": []map[string]any{{"id": consentID.String(), "agent_id": botID.String(),
			"user_id": miaID.String(), "agent_name": "Report bot"}}}, false), nil
	case "removeMember", "updateMember", "putSecurityPolicy", "enableTenantApp", "createGrant", "revokeGrant", "assignRoleCollection":
		if !admin {
			return forbidden(), nil
		}
		if c.Method == http.MethodDelete {
			return Response{Status: 204, Header: http.Header{}}, nil
		}
		return jsonResp(200, map[string]any{"ok": true}, false), nil
	case "createInvitation":
		if !admin {
			return forbidden(), nil
		}
		var in map[string]any
		_ = json.Unmarshal(c.Body, &in)
		return jsonResp(201, map[string]any{"id": uuid.NewString(), "email": in["email"], "state": "pending",
			"tenant_id": f.tenant.String(), "accept_url": "https://matura.example/accept#" + secretCanary}, true), nil
	case "createSignupLink":
		if !admin {
			return forbidden(), nil
		}
		return jsonResp(201, map[string]any{"id": uuid.NewString(), "url": "https://matura.example/join/" + secretCanary}, true), nil
	}
	return jsonResp(http.StatusNotFound, map[string]any{"status": 404, "title": "Not Found"}, false), nil
}

// --- the model ----------------------------------------------------------------------------------------------------

type models struct{ p provider.Provider }

func (m models) Provider() provider.Provider { return m.p }

// step answers one model request.
type step func(req provider.Request) provider.Reply

// scripted is a fake model that answers request n with steps[n], and then ends.
func scripted(steps ...step) *fake.Provider {
	p := fake.New()
	var mu sync.Mutex
	n := 0
	p.Respond = func(req provider.Request) provider.Reply {
		mu.Lock()
		i := n
		n++
		mu.Unlock()
		if i < len(steps) {
			return steps[i](req)
		}
		return provider.Reply{Text: "Done."}
	}
	return p
}

func say(text string) step {
	return func(provider.Request) provider.Reply { return provider.Reply{Text: text} }
}

func callTool(name string, input any) step {
	return func(provider.Request) provider.Reply {
		return provider.Reply{ToolCalls: []provider.ToolCall{toolCall(name, input)}}
	}
}

var callN atomic.Int64

func toolCall(name string, input any) provider.ToolCall {
	raw, _ := json.Marshal(input)
	return provider.ToolCall{ID: fmt.Sprintf("call_%d", callN.Add(1)), Name: name, Input: raw}
}

// lastResults are the tool results of the request's last message.
func lastResults(req provider.Request) []provider.ToolResult {
	if n := len(req.Messages); n > 0 {
		return req.Messages[n-1].ToolResults
	}
	return nil
}

// --- the service --------------------------------------------------------------------------------------------------

type env struct {
	t     *testing.T
	s     *Service
	store *fakeStore
	api   *fakeAPI
	p     Principal
	conv  uuid.UUID
	model *fake.Provider
	set   provider.Settings
}

var (
	sharedOnce sync.Once
	sharedCat  *catalogue.Catalogue
	sharedIx   *knowledge.Index
	sharedErr  error
)

// loadShared loads the catalogue and the documentation index built into the binary, once.
func loadShared(t *testing.T) {
	t.Helper()
	sharedOnce.Do(func() {
		if sharedCat, sharedErr = catalogue.Default(); sharedErr != nil {
			return
		}
		sharedIx, sharedErr = knowledge.Default()
	})
	if sharedErr != nil {
		t.Fatal(sharedErr)
	}
}

func newEnv(t *testing.T, role string, model *fake.Provider, configure ...func(*Options)) *env {
	t.Helper()
	loadShared(t)
	e := &env{t: t, store: newFakeStore(), model: model,
		set: provider.Settings{Enabled: true, Kind: provider.Fake, Label: "Model: a test model", Level: "all", TenantDefault: "on"}}
	tid := uuid.New()
	e.p = Principal{UserID: annID, TenantID: tid, Email: "ann@acme.example", TenantRole: role}
	e.api = newFakeAPI(t, tid, role)
	o := Options{Catalogue: sharedCat, Knowledge: sharedIx, Models: models{model}, Store: e.store,
		Settings: func(context.Context) (provider.Settings, error) { return e.set, nil }, DocBase: "https://docs.example/v1"}
	for _, f := range configure {
		f(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	e.s = s
	c, err := s.StartConversation(context.Background(), e.p)
	if err != nil {
		t.Fatal(err)
	}
	e.conv = c.ID
	return e
}

// turn sends a message and runs the turn, returning its events.
func (e *env) turn(msg string) (TurnResult, []Event) {
	e.t.Helper()
	t, err := e.s.StartTurn(context.Background(), TurnRequest{Principal: e.p, ConversationID: e.conv, Message: msg,
		Page: "/t/$tid/members", Dispatcher: e.api})
	if err != nil {
		e.t.Fatalf("start turn: %v", err)
	}
	var evs []Event
	res := t.Run(context.Background(), func(ev Event) { evs = append(evs, ev) })
	return res, evs
}

func eventsOf(evs []Event, typ string) []Event {
	var out []Event
	for _, e := range evs {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func cardOf(t *testing.T, a store.AssistantAction) Card {
	t.Helper()
	var c Card
	if err := json.Unmarshal(a.Card, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// question is one question of an ask with the model's own options (none for kind text).
func question(header, text, kind string, options ...string) map[string]any {
	q := map[string]any{"header": header, "question": text, "kind": kind, "options": nil, "source": nil,
		"source_arg": nil, "format": nil}
	if len(options) > 0 {
		var opts []any
		for _, o := range options {
			opts = append(opts, map[string]any{"label": o, "description": nil})
		}
		q["options"] = opts
	}
	return q
}

// sourced is one question whose options the server loads from source.
func sourced(header, text, kind, source string, arg any) map[string]any {
	return map[string]any{"header": header, "question": text, "kind": kind, "options": nil, "source": source,
		"source_arg": arg, "format": nil}
}

// askOf is the ask tool's input.
func askOf(questions ...map[string]any) map[string]any {
	qs := make([]any, len(questions))
	for i, q := range questions {
		qs[i] = q
	}
	return map[string]any{"questions": qs}
}
