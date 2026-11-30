// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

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
		EnvMaxOutputTokens: "2000", EnvDailyBudget: "1000000", EnvRetentionDays: "0", EnvSwitch: "off"}
	l, off, err := LimitsFromEnv(func(k string) string { return env[k] })
	if err != nil || !off || l.TurnsPerMinute != 5 || l.TurnsPerDay != 50 || l.MaxToolCalls != 8 || l.TurnTimeout != 90*time.Second ||
		l.MaxOutputTokens != 2000 || l.DailyTokenBudget != 1000000 || l.RetentionDays != 0 {
		t.Fatalf("limits: %+v %v %v", l, off, err)
	}
	for k, v := range map[string]string{EnvRateUser: "lots", EnvMaxToolCalls: "0", EnvTurnTimeout: "1s", EnvSwitch: "maybe"} {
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
