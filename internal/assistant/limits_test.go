// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/store"
)

func startErr(t *testing.T, e *env, msg string) *Problem {
	t.Helper()
	tr, err := e.s.StartTurn(context.Background(), TurnRequest{Principal: e.p, ConversationID: e.conv, Message: msg, Dispatcher: e.api})
	if err == nil {
		tr.Close()
		t.Fatalf("the turn %q started", msg)
	}
	return mustProblem(t, err)
}

// TestToolCallLimit: a model that keeps calling tools is stopped at the limit, and the turn says so.
func TestToolCallLimit(t *testing.T) {
	var steps []step
	for range 20 {
		steps = append(steps, callTool("search_docs", map[string]any{"query": "members", "audience": nil}))
	}
	e := newEnv(t, "admin", scripted(steps...))
	res, _ := e.turn("loop")
	if res.Stop != StopToolLimit || res.ToolCalls != 12 || !strings.HasSuffix(res.Text, toolLimitText) {
		t.Fatalf("result: %+v", res)
	}
}

// TestProposalLimit: three proposals a turn, or ten of one change operation as a batch.
func TestProposalLimit(t *testing.T) {
	var calls []provider.ToolCall
	calls = append(calls, toolCall("create_workspace", map[string]any{"name": "w1", "reason": "r"}))
	calls = append(calls, toolCall("enable_app", map[string]any{"app": "notes", "reason": "r"}))
	calls = append(calls, toolCall("create_workspace", map[string]any{"name": "w2", "reason": "r"}))
	calls = append(calls, toolCall("create_workspace", map[string]any{"name": "w3", "reason": "r"}))
	model := scripted(func(provider.Request) provider.Reply { return provider.Reply{ToolCalls: calls} }, say("ok"))
	e := newEnv(t, "admin", model)
	e.turn("set things up")
	if n := len(e.store.actionList()); n != 3 {
		t.Fatalf("%d proposals stored, want 3", n)
	}

	var batch []provider.ToolCall
	for i := range 11 {
		batch = append(batch, toolCall("create_workspace", map[string]any{"name": "team " + string(rune('a'+i)), "reason": "r"}))
	}
	model = scripted(func(provider.Request) provider.Reply { return provider.Reply{ToolCalls: batch[:6]} },
		func(provider.Request) provider.Reply { return provider.Reply{ToolCalls: batch[6:]} }, say("ok"))
	e = newEnv(t, "admin", model)
	res, _ := e.turn("make eleven team workspaces")
	acts := e.store.actionList()
	if len(acts) != 10 || len(res.Proposals) != 10 {
		t.Fatalf("%d proposals in a batch, want 10", len(acts))
	}
	// confirmed together, in one press
	results, err := e.s.ConfirmBatch(context.Background(), e.p, res.Proposals, e.api)
	if err != nil || len(results) != 10 || len(e.api.changes()) != 10 {
		t.Fatalf("batch: %d %v, %d changes", len(results), err, len(e.api.changes()))
	}
	if _, err := e.s.ConfirmBatch(context.Background(), e.p, res.Proposals[:1], e.api); err == nil {
		t.Fatal("a confirmed proposal was confirmed again in a batch")
	}
}

// TestBatchIsChangesOfOneTurn: sensitive proposals are never confirmed in a batch.
func TestBatchIsChangesOfOneTurn(t *testing.T) {
	model := scripted(func(provider.Request) provider.Reply {
		return provider.Reply{ToolCalls: []provider.ToolCall{
			toolCall("remove_member", map[string]any{"user_id": miaID.String(), "reason": "r"}),
			toolCall("create_workspace", map[string]any{"name": "x", "reason": "r"}),
		}}
	}, say("ok"))
	e := newEnv(t, "owner", model)
	res, _ := e.turn("remove mia@acme.example and make workspace x")
	if len(res.Proposals) != 2 {
		t.Fatalf("proposals: %+v refusals %+v", res.Proposals, e.store.refused())
	}
	if _, err := e.s.ConfirmBatch(context.Background(), e.p, res.Proposals, e.api); err == nil ||
		mustProblem(t, err).Code != CodeNotBatchable || len(e.api.changes()) != 0 {
		t.Fatalf("a sensitive proposal in a batch: %v", err)
	}
}

// TestOutputTokenLimit: a turn's output is capped over all its requests.
func TestOutputTokenLimit(t *testing.T) {
	long := strings.Repeat("word ", 4000) // about 5000 tokens by the fake's count
	model := scripted(func(provider.Request) provider.Reply {
		return provider.Reply{Text: long, ToolCalls: []provider.ToolCall{toolCall("search_docs", map[string]any{"query": "x", "audience": nil})}}
	}, say("more"))
	e := newEnv(t, "admin", model)
	res, _ := e.turn("write a lot")
	if res.Stop != StopMaxTokens {
		t.Fatalf("result: %+v", res.Stop)
	}
	if reqs := model.Requests(); reqs[0].MaxOutputTokens != 4000 {
		t.Fatalf("the first request asked for %d tokens", reqs[0].MaxOutputTokens)
	}
}

// TestTurnLimits: the per-minute rate, the daily turns, one turn at a time, the conversation's length, the plan's
// monthly tokens, the installation's daily budget, and secrets in a message.
func TestTurnLimits(t *testing.T) {
	e := newEnv(t, "admin", scripted())
	if p := startErr(t, e, "my key is sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"); p.Code != CodeSecret || p.Status != 422 {
		t.Fatalf("secret: %+v", p)
	}
	if p := startErr(t, e, "token eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJl"); p.Code != CodeSecret {
		t.Fatalf("jwt: %+v", p)
	}
	for _, q := range []string{"why can ben@acme.example not sign in to 0190a000-0000-7000-8000-000000000002?",
		"password: how do I reset someone's?", "what does the secret: rotation setting do"} {
		if _, ok := LooksSecret(q); ok {
			t.Errorf("an ordinary question looks like a secret: %q", q)
		}
	}
	if _, ok := LooksSecret("the password: Winter2026!"); !ok {
		t.Error("a password is not noticed")
	}

	// one at a time
	first, err := e.s.StartTurn(context.Background(), TurnRequest{Principal: e.p, ConversationID: e.conv, Message: "one", Dispatcher: e.api})
	if err != nil {
		t.Fatal(err)
	}
	if p := startErr(t, e, "two"); p.Code != CodeBusy || p.Status != http.StatusConflict {
		t.Fatalf("concurrent: %+v", p)
	}
	first.Run(context.Background(), nil)

	// the plan's monthly tokens
	limit := int64(100)
	e.store.gate.MonthTokenLimit, e.store.gate.MonthTokens = &limit, 100
	if p := startErr(t, e, "three"); p.Status != http.StatusPaymentRequired || p.Code != CodePlanLimit {
		t.Fatalf("plan: %+v", p)
	}
	e.store.gate.MonthTokenLimit = nil

	// the installation's daily budget
	e2 := newEnv(t, "admin", scripted(), func(o *Options) { o.Limits.DailyTokenBudget = 10 })
	e2.store.instUsage = store.AssistantUsage{InputTokens: 10}
	if p := startErr(t, e2, "x"); p.Status != http.StatusServiceUnavailable || p.Code != CodeBudget {
		t.Fatalf("budget: %+v", p)
	}

	// daily turns
	e3 := newEnv(t, "admin", scripted(), func(o *Options) { o.Limits.TurnsPerDay = 2 })
	e3.turn("a")
	e3.turn("b")
	if p := startErr(t, e3, "c"); p.Status != http.StatusTooManyRequests || p.RetryAfter <= 0 {
		t.Fatalf("daily: %+v", p)
	}

	// per minute
	e4 := newEnv(t, "admin", scripted(), func(o *Options) { o.Limits.TurnsPerMinute = 3 })
	for _, m := range []string{"a", "b", "c"} {
		e4.turn(m)
	}
	if p := startErr(t, e4, "d"); p.Status != http.StatusTooManyRequests || p.Code != CodeRateLimited {
		t.Fatalf("per minute: %+v", p)
	}

	// conversation length
	e5 := newEnv(t, "admin", scripted(), func(o *Options) { o.Limits.MaxTurns = 2 })
	e5.turn("a")
	e5.turn("b")
	if p := startErr(t, e5, "c"); p.Code != CodeTooLong {
		t.Fatalf("too long: %+v", p)
	}
}

// TestTurnTimeout: a turn that runs out of time ends, keeps its text, and frees the lease.
func TestTurnTimeout(t *testing.T) {
	model := scripted(func(provider.Request) provider.Reply {
		time.Sleep(1500 * time.Millisecond)
		return provider.Reply{Text: "slow ", ToolCalls: []provider.ToolCall{toolCall("search_docs", map[string]any{"query": "x", "audience": nil})}}
	}, say("never"))
	e := newEnv(t, "admin", model, func(o *Options) { o.Limits.TurnTimeout = time.Second })
	res, _ := e.turn("slow")
	if res.Stop != StopTimeout {
		t.Fatalf("stop: %s", res.Stop)
	}
	e.turn("again") // the lease was given back
}

// TestOffMeansOff: with the assistant off nothing is available, no turn starts and the model is never called; the
// same for an organisation that turned it off or a plan without it (§11.3).
func TestOffMeansOff(t *testing.T) {
	model := scripted(func(provider.Request) provider.Reply {
		t.Fatal("the model was called while the assistant is off")
		return provider.Reply{}
	})
	e := newEnv(t, "admin", model)
	ctx := context.Background()

	e.s.o.Off = true
	if a, err := e.s.Available(ctx, e.p); err != nil || a.Enabled || a.Reason != ReasonInstallation {
		t.Fatalf("off: %+v %v", a, err)
	}
	if p := startErr(t, e, "hello"); p.Status != http.StatusNotFound || p.Code != CodeOff {
		t.Fatalf("turn while off: %+v", p)
	}
	if _, err := e.s.StartConversation(ctx, e.p); err == nil {
		t.Fatal("a conversation started while off")
	}
	e.s.o.Off = false

	e.set.Enabled = false
	if a, _ := e.s.Available(ctx, e.p); a.Enabled || a.Reason != ReasonInstallation {
		t.Fatalf("not turned on: %+v", a)
	}
	e.set.Enabled = true

	no := models{nil}
	e.s.o.Models = no
	if a, _ := e.s.Available(ctx, e.p); a.Enabled || a.Reason != ReasonUnavailable {
		t.Fatalf("no model: %+v", a)
	}
	e.s.o.Models = models{model}

	off := false
	e.store.gate.Tenant = &off
	if a, _ := e.s.Available(ctx, e.p); a.Enabled || a.Reason != ReasonOrganisation {
		t.Fatalf("organisation off: %+v", a)
	}
	if p := startErr(t, e, "hello"); p.Status != http.StatusForbidden {
		t.Fatalf("turn with the organisation off: %+v", p)
	}
	e.store.gate.Tenant = nil
	e.set.TenantDefault = ""
	if a, _ := e.s.Available(ctx, e.p); a.Enabled || a.Reason != ReasonOrganisation {
		t.Fatalf("an external model starts off for organisations: %+v", a)
	}
	e.s.o.ModelIsLocal = func() bool { return true }
	if a, _ := e.s.Available(ctx, e.p); !a.Enabled || a.Label != "Model: a test model" {
		t.Fatalf("a local model starts on: %+v", a)
	}
	e.store.gate.PlanAllows = false
	if a, _ := e.s.Available(ctx, e.p); a.Enabled || a.Reason != ReasonPlan {
		t.Fatalf("plan: %+v", a)
	}
	e.store.gate.PlanAllows, e.store.gate.TenantStatus = true, "suspended"
	if a, _ := e.s.Available(ctx, e.p); a.Enabled || a.Reason != ReasonInactive {
		t.Fatalf("suspended: %+v", a)
	}
	// people can still delete what they said
	if err := e.s.DeleteConversation(ctx, e.p, e.conv); err != nil {
		t.Fatalf("delete while unavailable: %v", err)
	}
}

// TestLimitsFromEnv reads the settings of §10.
func TestLimitsFromEnv(t *testing.T) {
	env := map[string]string{EnvRateUser: "5/minute,50/day", EnvMaxToolCalls: "8", EnvTurnTimeout: "90s",
		EnvMaxOutputTokens: "2000", EnvDailyBudget: "1000000", EnvRetentionDays: "0", EnvSwitch: "off",
		EnvMaxInputTokens: "50000", EnvTenantShare: "40", EnvMaxTurns: "4"}
	l, off, err := LimitsFromEnv(func(k string) string { return env[k] })
	if err != nil || !off || l.TurnsPerMinute != 5 || l.TurnsPerDay != 50 || l.MaxToolCalls != 8 || l.TurnTimeout != 90*time.Second ||
		l.MaxOutputTokens != 2000 || l.DailyTokenBudget != 1000000 || l.RetentionDays != 0 ||
		l.MaxInputTokens != 50000 || l.TenantShare != 40 || l.MaxConcurrentTurns != 4 {
		t.Fatalf("limits: %+v %v %v", l, off, err)
	}
	for k, v := range map[string]string{EnvTenantShare: "101", EnvMaxTurns: "0", EnvMaxInputTokens: "10", EnvRateUser: "lots", EnvMaxToolCalls: "0", EnvTurnTimeout: "1s", EnvSwitch: "maybe"} {
		if _, _, err := LimitsFromEnv(func(n string) string {
			if n == k {
				return v
			}
			return ""
		}); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s=%s: %v", k, v, err)
		}
	}
	if l, off, err := LimitsFromEnv(func(string) string { return "" }); err != nil || off || l != DefaultLimits() {
		t.Fatalf("defaults: %+v %v", l, err)
	}
}

// TestValidation: bodies are checked against the API's schema before anything is stored.
func TestValidation(t *testing.T) {
	model := scripted(
		callTool("propose", map[string]any{"operation_id": "createWorkspace", "params": []any{}, "body": `{"name":"x","evil":true}`, "reason": "r"}),
		callTool("propose", map[string]any{"operation_id": "createInvitation", "params": []any{}, "body": `{"email":"not an address"}`, "reason": "r"}),
		callTool("propose", map[string]any{"operation_id": "createInvitation", "params": []any{}, "body": `{"email":"a@b.example","tenant_role":"god"}`, "reason": "r"}),
		callTool("propose", map[string]any{"operation_id": "removeMember", "params": []any{map[string]any{"name": "uid", "value": "x/../y"}}, "body": nil, "reason": "r"}),
		callTool("propose", map[string]any{"operation_id": "createInvitation", "params": []any{}, "body": `{"email":"a@b.example","delivery":"temp_password"}`, "reason": "r"}),
		callTool("propose", map[string]any{"operation_id": "createInvitation", "params": []any{}, "body": `{"email":"a@b.example"}`, "reason": "r"}),
		say("ok"),
	)
	e := newEnv(t, "owner", model)
	e.turn("invite a@b.example")
	reqs := model.Requests()
	for i := 1; i <= 5; i++ {
		if r := lastResults(reqs[i]); !r[0].IsError {
			t.Errorf("step %d accepted: %s", i, r[0].Content)
		}
	}
	// the last one is valid; the role left out shows the API's default on the card
	if acts := e.store.actionList(); len(acts) != 1 || cardOf(t, acts[0]).Title != "Invite a@b.example as member" {
		t.Fatalf("proposals: %+v", acts)
	}
	// the temporary-password account is a handoff by the catalogue's rule
	if refs := e.store.refused(); len(refs) != 1 || refs[0].op != "createInvitation" || refs[0].reason != "handoff" {
		t.Fatalf("refusals: %+v", refs)
	}
}

// modelFunc is a model that answers each request as the test says, streams that fail included.
type modelFunc func(ctx context.Context, req provider.Request) (provider.Stream, error)

func (f modelFunc) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	return f(ctx, req)
}

// events is a stream of evs that ends with err.
type events struct {
	evs []provider.Event
	i   int
	err error
}

func (s *events) Next() bool            { s.i++; return s.i <= len(s.evs) }
func (s *events) Event() provider.Event { return s.evs[s.i-1] }
func (s *events) Err() error            { return s.err }
func (s *events) Close() error          { return nil }

// searching is a model that says a word and searches the documentation on every request, and reports tokens of input
// for each.
func searching(n *int, tokens int) modelFunc {
	return func(context.Context, provider.Request) (provider.Stream, error) {
		*n++
		call := toolCall("search_docs", map[string]any{"query": "members", "audience": nil})
		return &events{evs: []provider.Event{{Kind: provider.EventText, Text: "Looking. "},
			{Kind: provider.EventToolCall, ToolCall: &call},
			{Kind: provider.EventDone, Stop: provider.StopToolUse, Usage: provider.Usage{InputTokens: tokens, OutputTokens: 10}}}}, nil
	}
}

func withModel(m provider.Provider, more ...func(*Options)) func(*Options) {
	return func(o *Options) {
		o.Models = models{m}
		for _, f := range more {
			f(o)
		}
	}
}

// stopped checks that a turn ended at a token limit after n model requests, kept what it had said and says why.
func stopped(t *testing.T, e *env, res TurnResult, evs []Event, requests, want int, why string) {
	t.Helper()
	if res.Stop != StopMaxTokens || requests != want {
		t.Fatalf("stop %q after %d requests, want %q after %d", res.Stop, requests, StopMaxTokens, want)
	}
	if !strings.HasPrefix(res.Text, "Looking. ") || !strings.HasSuffix(res.Text, why) {
		t.Errorf("the text: %q", res.Text)
	}
	texts := eventsOf(evs, EventText)
	if last := texts[len(texts)-1].Data.(map[string]string)["text"]; last != why {
		t.Errorf("the person was told %q", last)
	}
	msgs := e.store.messages(e.conv)
	if last := msgs[len(msgs)-1]; last.Role != store.AssistantRoleAssistant || last.Content != res.Text {
		t.Errorf("stored: %+v", last)
	}
}

// TestInputTokenLimit: a turn's input is capped over all its requests, and its first request is always made.
func TestInputTokenLimit(t *testing.T) {
	n := 0
	e := newEnv(t, "admin", nil, withModel(searching(&n, 60_000)))
	res, evs := e.turn("read everything")
	stopped(t, e, res, evs, n, 2, inputLimitText)
	if res.InputTokens != 120_000 {
		t.Errorf("counted %d", res.InputTokens)
	}
	n = 0
	e = newEnv(t, "admin", nil, withModel(searching(&n, 5000), func(o *Options) { o.Limits.MaxInputTokens = 1000 }))
	res, evs = e.turn("hello")
	stopped(t, e, res, evs, n, 1, inputLimitText)
}

// TestBudgetInsideATurn: a turn that starts within a budget stops when its own use has reached it, and names the
// budget: the installation's, the organisation's share of it, the plan's.
func TestBudgetInsideATurn(t *testing.T) {
	n := 0
	e := newEnv(t, "admin", nil, withModel(searching(&n, 1000), func(o *Options) { o.Limits.DailyTokenBudget = 10_000 }))
	e.store.instUsage.InputTokens = 8500
	res, evs := e.turn("a")
	stopped(t, e, res, evs, n, 2, budgetText)

	n = 0
	e = newEnv(t, "admin", nil, withModel(searching(&n, 1000), func(o *Options) { o.Limits.DailyTokenBudget = 10_000 }))
	e.store.shared = true
	res, evs = e.turn("a") // a quarter: 2500
	stopped(t, e, res, evs, n, 3, shareText)

	n = 0
	e = newEnv(t, "admin", nil, withModel(searching(&n, 1000)))
	limit := int64(1500)
	e.store.gate.MonthTokenLimit = &limit
	res, evs = e.turn("a")
	stopped(t, e, res, evs, n, 2, planLimitText)
}

// other is a second person of e's service, in organisation tid, with a conversation.
func (e *env) other(tid uuid.UUID) *env {
	e.t.Helper()
	o := *e
	o.p.UserID, o.p.TenantID = uuid.New(), tid
	o.api = newFakeAPI(e.t, tid, o.p.TenantRole)
	c, err := e.s.StartConversation(context.Background(), o.p)
	if err != nil {
		e.t.Fatal(err)
	}
	o.conv = c.ID
	return &o
}

// TestOrganisationShare: an organisation that used its share of the day's budget is refused while another is served;
// the only organisation of an installation may use all of it.
func TestOrganisationShare(t *testing.T) {
	budget := func(o *Options) { o.Limits.DailyTokenBudget, o.Limits.TenantShare = 1000, 40 }
	e := newEnv(t, "admin", scripted(), budget)
	e.store.shared = true
	e.store.tenants[e.p.TenantID] = store.AssistantUsage{InputTokens: 300, OutputTokens: 100}
	e.store.instUsage = store.AssistantUsage{InputTokens: 300, OutputTokens: 100}
	if p := startErr(t, e, "x"); p.Status != http.StatusServiceUnavailable || p.Code != CodeBudget || !strings.Contains(p.Detail, "share") {
		t.Fatalf("at its share: %+v", p)
	}
	if res, _ := e.other(uuid.New()).turn("x"); res.Stop != StopEnd {
		t.Fatalf("the other organisation: %+v", res)
	}
	e.store.shared = false
	if res, _ := e.turn("x"); res.Stop != StopEnd {
		t.Fatalf("the only organisation: %+v", res)
	}
}

// TestConcurrentTurns: a replica runs so many turns at once, a quarter of them for one organisation while there are
// others; one more is told to wait, and a turn that ends makes room.
func TestConcurrentTurns(t *testing.T) {
	start := func(e *env) (*Turn, error) {
		return e.s.StartTurn(context.Background(), TurnRequest{Principal: e.p, ConversationID: e.conv, Message: "x", Dispatcher: e.api})
	}
	busy := func(e *env) {
		t.Helper()
		if p := startErr(t, e, "x"); p.Status != http.StatusTooManyRequests || p.Code != CodeBusy || p.RetryAfter <= 0 {
			t.Fatalf("no place: %+v", p)
		}
	}
	e := newEnv(t, "admin", scripted())
	e.store.shared = true
	var turns []*Turn
	fill := func(tid uuid.UUID, n int) {
		t.Helper()
		for range n {
			tr, err := start(e.other(tid))
			if err != nil {
				t.Fatalf("turn %d: %v", len(turns)+1, err)
			}
			turns = append(turns, tr)
		}
	}
	first := uuid.New()
	fill(first, 4)
	busy(e.other(first)) // a quarter of 16
	for range 3 {
		fill(uuid.New(), 4)
	}
	last := e.other(uuid.New())
	for range 12 { // the 17th; a refusal for want of a place does not count as a message of the minute
		busy(last)
	}
	turns[0].Close()
	turns[0].Close() // once only
	fill(last.p.TenantID, 1)
	busy(e.other(uuid.New()))
	for _, tr := range turns {
		tr.Run(context.Background(), nil)
	}
	if len(e.s.turns.of) != 0 || e.s.turns.used != 0 {
		t.Fatalf("places not given back: %+v", e.s.turns.of)
	}

	// the only organisation may use every place
	e = newEnv(t, "admin", scripted())
	turns = nil
	fill(e.p.TenantID, 16)
	busy(e.other(e.p.TenantID))
	// a turn refused after its place was taken gives it back
	turns[0].Close()
	held := e.other(e.p.TenantID)
	e.store.leases[leaseKey(held.p)] = uuid.New()
	if p := startErr(t, held, "x"); p.Status != http.StatusConflict {
		t.Fatalf("a running answer: %+v", p)
	}
	fill(e.p.TenantID, 1)
}

// TestFailedStreamCounts: a request whose stream failed was made, so its tokens are counted, by the estimate.
func TestFailedStreamCounts(t *testing.T) {
	broken := &provider.Error{Code: provider.CodeServer}
	e := newEnv(t, "admin", nil, withModel(modelFunc(func(context.Context, provider.Request) (provider.Stream, error) {
		return &events{evs: []provider.Event{{Kind: provider.EventText, Text: "Half an answer"}}, err: broken}, nil
	})))
	res, _ := e.turn("hello")
	if res.Stop != StopError || !strings.HasPrefix(res.Text, "Half an answer") {
		t.Fatalf("result: %+v", res)
	}
	u := e.store.usage[e.p.UserID]
	if u.InputTokens < 1000 || u.OutputTokens == 0 || u.InputTokens != int64(res.InputTokens) {
		t.Fatalf("usage: %+v", u)
	}
}

// TestRetryOnce: a request that failed before anything of its answer was shown is sent once more, when waiting is
// worth it.
func TestRetryOnce(t *testing.T) {
	overloaded := &provider.Error{Code: provider.CodeOverloaded, Status: 529}
	answer := func() provider.Stream {
		return &events{evs: []provider.Event{{Kind: provider.EventText, Text: "Here."}, {Kind: provider.EventDone, Stop: provider.StopEnd}}}
	}
	run := func(timeout time.Duration, fail func() (provider.Stream, error), times int) (int, TurnResult, []Event) {
		n := 0
		e := newEnv(t, "admin", nil, withModel(modelFunc(func(context.Context, provider.Request) (provider.Stream, error) {
			if n++; n <= times {
				return fail()
			}
			return answer(), nil
		}), func(o *Options) { o.Limits.TurnTimeout = timeout }))
		res, evs := e.turn("hello")
		return n, res, evs
	}
	refuse := func(err error) func() (provider.Stream, error) {
		return func() (provider.Stream, error) { return nil, err }
	}
	if n, res, evs := run(time.Minute, refuse(overloaded), 1); n != 2 || res.Stop != StopEnd || res.Text != "Here." || len(eventsOf(evs, EventError)) != 0 {
		t.Errorf("a 529: %d requests, %+v", n, res)
	}
	if n, res, _ := run(time.Minute, func() (provider.Stream, error) { return &events{err: overloaded}, nil }, 1); n != 2 || res.Stop != StopEnd {
		t.Errorf("a stream that broke before its text: %d requests, %+v", n, res)
	}
	for name, c := range map[string]struct {
		timeout time.Duration
		fail    func() (provider.Stream, error)
		n       int
	}{
		"twice": {time.Minute, refuse(overloaded), 2},
		"text was shown": {time.Minute, func() (provider.Stream, error) {
			return &events{evs: []provider.Event{{Kind: provider.EventText, Text: "He"}}, err: overloaded}, nil
		}, 1},
		"a refused key":   {time.Minute, refuse(&provider.Error{Code: provider.CodeAuth, Status: 401}), 1},
		"no answer":       {time.Minute, refuse(&provider.Error{Code: provider.CodeTimeout}), 1},
		"a long wait":     {time.Minute, refuse(&provider.Error{Code: provider.CodeRateLimited, RetryAfter: 30 * time.Second}), 1},
		"no time is left": {10 * time.Second, refuse(overloaded), 1},
	} {
		if n, res, _ := run(c.timeout, c.fail, 9); n != c.n || res.Stop != StopError {
			t.Errorf("%s: %d requests, want %d: %+v", name, n, c.n, res)
		}
	}
}

// TestToolInputThatIsNotJSON: the model is told and may correct itself.
func TestToolInputThatIsNotJSON(t *testing.T) {
	model := scripted(func(provider.Request) provider.Reply {
		return provider.Reply{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "search_docs", Input: []byte(`{"query": members`)}}}
	}, say("Sorry."))
	e := newEnv(t, "admin", model)
	res, _ := e.turn("hello")
	if r := lastResults(model.Requests()[1]); res.Stop != StopEnd || len(r) != 1 || !r[0].IsError || !strings.Contains(r[0].Content, "not JSON") {
		t.Fatalf("%+v, results %+v", res, r)
	}
}
