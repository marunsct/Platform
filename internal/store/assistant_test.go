// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The assistant's tables (docs/review/2026-11-29-assistant.md §5.3, §7, §8.2, §9, §10, §11.4).

const assistantKeep = 30 * 24 * time.Hour

// opExec runs one statement in operator scope and commits it.
func opExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, sql, args...)
		n = tag.RowsAffected()
		return err
	}); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	return n
}

// countAs counts rows as the runtime role in a tenant scope for a person.
func countAs(t *testing.T, pool *pgxpool.Pool, tenantID, userID uuid.UUID, sql string, args ...any) (n int) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true), set_config('matura.user_id', $2, true),
			set_config('matura.scope', 'tenant', true)`, tenantID.String(), userID.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, sql, args...).Scan(&n)
	}); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	return n
}

func newConversation(t *testing.T, k *keyed, tid, uid uuid.UUID, title string) store.AssistantConversation {
	t.Helper()
	c, err := k.st.CreateAssistantConversation(ctx, store.Scope{}, k.ring, tid, uid, title, assistantKeep)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestAssistantConversationsArePrivateAndSealed: a conversation is its person's only, within its organisation, and
// what was said is stored sealed under the organisation's key.
func TestAssistantConversationsArePrivateAndSealed(t *testing.T) {
	k := newKeyed(t)
	member := user(t, k.st, "m@acme.test")
	if _, err := k.st.AddMember(ctx, store.Scope{UserID: k.owner}, k.a, member, "member"); err != nil {
		t.Fatal(err)
	}
	c := newConversation(t, k, k.a, k.owner, "")
	msgs, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep,
		"Who are the owners?", []store.NewAssistantMessage{
			{Role: store.AssistantRoleUser, Content: "Who are the owners? canary-user-text"},
			{Role: store.AssistantRoleAssistant, Content: "Ann is the owner.", Model: "m", InputTokens: 10,
				OutputTokens: 5, Tainted: true, Citations: json.RawMessage(`[{"id":"guide/portal.md#using-it"}]`)},
		})
	if err != nil || len(msgs) != 2 || msgs[0].Seq != 1 || msgs[1].Seq != 2 {
		t.Fatalf("append: %+v %v", msgs, err)
	}
	more, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep, "ignored",
		[]store.NewAssistantMessage{{Role: store.AssistantRoleTool, Content: "read listMembers"}})
	if err != nil || more[0].Seq != 3 {
		t.Fatalf("append again: %+v %v", more, err)
	}
	th, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if th.Conversation.Title != "Who are the owners?" || len(th.Messages) != 3 || th.Messages[0].Content !=
		"Who are the owners? canary-user-text" || !th.Messages[1].Tainted || th.Messages[1].InputTokens != 10 ||
		!strings.Contains(string(th.Messages[1].Citations), "portal.md") {
		t.Fatalf("thread: %+v", th)
	}
	list, err := k.st.ListAssistantConversations(ctx, store.Scope{}, k.ring, k.a, k.owner, 0)
	if err != nil || len(list) != 1 || list[0].Title != "Who are the owners?" {
		t.Fatalf("list: %+v %v", list, err)
	}

	// sealed at rest
	var raw []byte
	if err := operatorRow(k.pool, `SELECT content_sealed FROM assistant_message WHERE seq = 1`, &raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("canary-user-text")) || raw[0] != secrets.TenantVersion {
		t.Fatalf("content is not sealed under the tenant key: %x", raw[:8])
	}

	// another member of the same organisation, the same person in another organisation, and nobody
	for _, who := range []struct {
		tid, uid uuid.UUID
	}{{k.a, member}, {k.b, k.owner}, {uuid.Nil, k.owner}} {
		if _, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, who.tid, who.uid, c.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%v reads the conversation: %v", who, err)
		}
		if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, who.tid, who.uid, c.ID, assistantKeep, "",
			[]store.NewAssistantMessage{{Role: store.AssistantRoleUser, Content: "x"}}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%v writes to the conversation: %v", who, err)
		}
		if err := k.st.DeleteAssistantConversation(ctx, store.Scope{}, who.tid, who.uid, c.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%v deletes the conversation: %v", who, err)
		}
	}
	// row-level security itself: the same organisation, another person
	for _, table := range []string{"assistant_conversation", "assistant_message"} {
		if n := countAs(t, k.pool, k.a, member, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("another member sees %d rows of %s", n, table)
		}
		if n := countAs(t, k.pool, k.a, k.owner, `SELECT count(*) FROM `+table); n == 0 {
			t.Errorf("the person does not see their %s", table)
		}
	}

	if n, err := k.st.DeleteAssistantConversations(ctx, store.Scope{}, k.a, k.owner); err != nil || n != 1 {
		t.Fatalf("delete all: %d %v", n, err)
	}
	if n := countAs(t, k.pool, k.a, k.owner, `SELECT count(*) FROM assistant_message`); n != 0 {
		t.Errorf("%d messages outlive their conversation", n)
	}
}

// TestAssistantMessageOrigins (F7): a user message keeps whether it was typed or a clicked choice, and an answer the
// choices it offered, sealed like its content; neither goes on a message of another role.
func TestAssistantMessageOrigins(t *testing.T) {
	k := newKeyed(t)
	c := newConversation(t, k, k.a, k.owner, "")
	if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep, "",
		[]store.NewAssistantMessage{
			{Role: store.AssistantRoleUser, Content: "Who are the members?", Origin: store.AssistantOriginTyped},
			{Role: store.AssistantRoleAssistant, Content: "Which one?", Choices: []string{"Remove canary-choice", "Keep"}},
			{Role: store.AssistantRoleUser, Content: "Remove canary-choice", Origin: store.AssistantOriginChoice},
			{Role: store.AssistantRoleUser, Content: "from before"},
		}); err != nil {
		t.Fatal(err)
	}
	th, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := th.Messages
	if len(m) != 4 || m[0].Origin != "typed" || m[2].Origin != "choice" || m[3].Origin != "" || m[1].Origin != "" ||
		strings.Join(m[1].Choices, "|") != "Remove canary-choice|Keep" || m[0].Choices != nil {
		t.Fatalf("messages: %+v", m)
	}
	var raw []byte
	if err := operatorRow(k.pool, `SELECT choices_sealed FROM assistant_message WHERE seq = 2`, &raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("canary-choice")) || raw[0] != secrets.TenantVersion {
		t.Fatalf("choices are not sealed under the tenant key: %x", raw[:8])
	}
	for _, bad := range []store.NewAssistantMessage{
		{Role: store.AssistantRoleAssistant, Content: "x", Origin: store.AssistantOriginTyped},
		{Role: store.AssistantRoleUser, Content: "x", Origin: "pasted"},
		{Role: store.AssistantRoleUser, Content: "x", Choices: []string{"a"}},
	} {
		if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep, "",
			[]store.NewAssistantMessage{bad}); !errors.As(err, new(*store.InvalidError)) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// the database refuses them too
	for _, q := range []string{`UPDATE assistant_message SET origin = 'typed' WHERE seq = 2 RETURNING seq`,
		`UPDATE assistant_message SET choices_sealed = decode('00', 'hex') WHERE seq = 1 RETURNING seq`} {
		var pg *pgconn.PgError
		if err := operatorRow(k.pool, q, new(int)); !errors.As(err, &pg) || pg.Code != "23514" {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// TestAssistantWidgetsAndSteps (docs/review/2026-11-30-assistant-ux.md §5.1, §5.5): a widget is stored sealed like
// any message, under the id it was sent with, and comes back as JSON in its place; an answer keeps its steps; a
// message that quotes a card is stored as quoted. They are the person's own data: exported with the conversation,
// hidden from everyone else, and gone with it.
func TestAssistantWidgetsAndSteps(t *testing.T) {
	k := newKeyed(t)
	c := newConversation(t, k, k.a, k.owner, "")
	askID := uuid.New()
	widget := json.RawMessage(`{"type":"ask","id":"` + askID.String() + `","questions":[{"header":"Member","question":"Who?","kind":"one","options":[{"value":"1","label":"canary-widget"}],"source":"members"}]}`)
	steps := []store.AssistantStep{{Label: "List members", State: "done"}, {Label: "Reading Invite people", State: "failed"}}
	if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep, "",
		[]store.NewAssistantMessage{
			{Role: store.AssistantRoleUser, Content: "Give someone access", Origin: store.AssistantOriginTyped},
			{Role: store.AssistantRoleAssistant, Content: "Who?", Steps: steps},
			{Role: store.AssistantRoleWidget, ID: askID, Widget: widget},
			{Role: store.AssistantRoleUser, Content: "The record changed. Please propose this again: x", Origin: store.AssistantOriginQuoted},
		}); err != nil {
		t.Fatal(err)
	}
	th, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	m := th.Messages
	if len(m) != 4 || m[2].ID != askID || m[2].Role != "widget" || m[2].Content != "" || !bytes.Contains(m[2].Widget, []byte("canary-widget")) ||
		len(m[1].Steps) != 2 || m[1].Steps[1] != steps[1] || m[0].Steps != nil || m[3].Origin != "quoted" {
		t.Fatalf("messages: %+v", m)
	}
	var raw []byte
	if err := operatorRow(k.pool, `SELECT content_sealed FROM assistant_message WHERE id = '`+askID.String()+`'`, &raw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("canary-widget")) || raw[0] != secrets.TenantVersion {
		t.Fatalf("the widget is not sealed under the tenant key: %x", raw[:8])
	}
	for _, bad := range []store.NewAssistantMessage{
		{Role: store.AssistantRoleWidget, Content: "text", Widget: widget},
		{Role: store.AssistantRoleWidget, Widget: json.RawMessage(`{"no":"type"}`)},
		{Role: store.AssistantRoleWidget, Widget: json.RawMessage(`[1]`)},
		{Role: store.AssistantRoleAssistant, Content: "x", Widget: widget},
		{Role: store.AssistantRoleUser, Content: "x", Steps: steps},
		{Role: store.AssistantRoleAssistant, Content: "x", Origin: store.AssistantOriginQuoted},
	} {
		if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep, "",
			[]store.NewAssistantMessage{bad}); !errors.As(err, new(*store.InvalidError)) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// the database refuses them too
	for _, q := range []string{
		`UPDATE assistant_message SET steps = '[]' WHERE seq = 1 RETURNING seq`,
		`UPDATE assistant_message SET steps = '{}' WHERE seq = 2 RETURNING seq`,
		`UPDATE assistant_message SET origin = 'quoted' WHERE seq = 3 RETURNING seq`,
		`UPDATE assistant_message SET role = 'note' WHERE seq = 3 RETURNING seq`,
		`UPDATE assistant_message SET origin = 'pasted' WHERE seq = 1 RETURNING seq`,
		`UPDATE assistant_message SET choices_sealed = decode('00', 'hex') WHERE seq = 3 RETURNING seq`,
	} {
		var pg *pgconn.PgError
		if err := operatorRow(k.pool, q, new(int)); !errors.As(err, &pg) || pg.Code != "23514" {
			t.Errorf("%s: %v", q, err)
		}
	}
	// nobody else sees them, not even another member of the organisation
	other := user(t, k.st, "w@acme.test")
	if _, err := k.st.AddMember(ctx, store.Scope{UserID: k.owner}, k.a, other, "admin"); err != nil {
		t.Fatal(err)
	}
	if n := countAs(t, k.pool, k.a, other, `SELECT count(*) FROM assistant_message WHERE role = 'widget'`); n != 0 {
		t.Fatalf("another member sees %d widgets", n)
	}
	if n := countAs(t, k.pool, k.a, k.owner, `SELECT count(*) FROM assistant_message WHERE role = 'widget'`); n != 1 {
		t.Fatalf("the person sees %d widgets", n)
	}
	// exported with the conversation, as JSON
	data, err := k.st.ExportUserData(ctx, k.owner)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(data.Assistant)
	if !strings.Contains(string(out), `"widget":{"type":"ask"`) || !strings.Contains(string(out), `"steps":[{"label":"List members","state":"done"}`) {
		t.Fatalf("export: %s", out)
	}
	// and deleted with it
	if err := k.st.DeleteAssistantConversation(ctx, store.Scope{}, k.a, k.owner, c.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := operatorRow(k.pool, `SELECT count(*) FROM assistant_message WHERE conversation_id = '`+c.ID.String()+`'`, &n); err != nil || n != 0 {
		t.Fatalf("%d messages remain (%v)", n, err)
	}
}

func proposal(k *keyed, c store.AssistantConversation, uid uuid.UUID) store.NewAssistantAction {
	return store.NewAssistantAction{TenantID: c.TenantID, UserID: uid, ConversationID: c.ID, TurnSeq: 1,
		OperationID: "createWorkspace", Class: "change", Method: "POST",
		Path: "/v1/tenants/" + c.TenantID.String() + "/workspaces", Body: []byte(`{"name":"Marketing"}`),
		Card: json.RawMessage(`{"title":"Create the workspace Marketing"}`)}
}

// TestAssistantActionsConfirmOnce: a proposal is claimed for execution once, however many confirmations race; only
// by its person, before it expires, and only while its stored call matches its hash.
func TestAssistantActionsConfirmOnce(t *testing.T) {
	k := newKeyed(t)
	member := user(t, k.st, "m@acme.test")
	if _, err := k.st.AddMember(ctx, store.Scope{UserID: k.owner}, k.a, member, "member"); err != nil {
		t.Fatal(err)
	}
	c := newConversation(t, k, k.a, k.owner, "t")
	a, err := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, c, k.owner))
	if err != nil || a.State != store.AssistantProposed || a.ExpiresAt.Sub(a.CreatedAt) != store.AssistantActionTTL {
		t.Fatalf("create: %+v %v", a, err)
	}
	if _, err := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, c, member)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a proposal in someone else's conversation: %v", err)
	}
	bad := proposal(k, c, k.owner)
	bad.Method = "GET"
	if _, err := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, bad); err == nil {
		t.Fatal("a GET was stored as a proposal")
	}
	bad = proposal(k, c, k.owner)
	bad.Path = "/admin/v1/tenants"
	if _, err := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, bad); err == nil {
		t.Fatal("an /admin proposal was stored")
	}

	got, err := k.st.AssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, a.ID)
	if err != nil || string(got.Card) != `{"title":"Create the workspace Marketing"}` || got.Body != nil {
		t.Fatalf("read: %+v %v", got, err)
	}
	if _, err := k.st.ClaimAssistantAction(ctx, store.Scope{}, k.ring, k.a, member, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another member claims it: %v", err)
	}

	var wins, decided int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := k.st.ClaimAssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, a.ID)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
				if string(got.Body) != `{"name":"Marketing"}` || got.State != store.AssistantExecuting {
					t.Errorf("claimed: %+v", got)
				}
			case errors.Is(err, store.ErrAssistantActionDecided):
				decided++
			default:
				t.Errorf("claim: %v", err)
			}
		})
	}
	wg.Wait()
	if wins != 1 || decided != 7 {
		t.Fatalf("%d claims won, %d refused", wins, decided)
	}
	if err := k.st.FinishAssistantAction(ctx, store.Scope{}, k.a, k.owner, a.ID, store.AssistantDone, 201, "req-1"); err != nil {
		t.Fatal(err)
	}
	if got, _ = k.st.AssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, a.ID); got.State != store.AssistantDone ||
		got.ResultStatus == nil || *got.ResultStatus != 201 || got.RequestID != "req-1" {
		t.Fatalf("finished: %+v", got)
	}
	if err := k.st.CancelAssistantAction(ctx, store.Scope{}, k.a, k.owner, a.ID); !errors.Is(err, store.ErrAssistantActionDecided) {
		t.Fatalf("cancel after done: %v", err)
	}

	// expired
	late, _ := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, c, k.owner))
	opExec(t, k.pool, `UPDATE assistant_action SET expires_at = now() - interval '1 second' WHERE id = $1`, late.ID)
	if got, _ := k.st.AssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, late.ID); got.State != store.AssistantExpired {
		t.Errorf("an expired proposal shows %s", got.State)
	}
	if _, err := k.st.ClaimAssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, late.ID); !errors.Is(err, store.ErrAssistantActionExpired) {
		t.Fatalf("claim after expiry: %v", err)
	}

	// tampered: the stored path no longer matches the hash
	tampered, _ := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, c, k.owner))
	opExec(t, k.pool, `UPDATE assistant_action SET path = '/v1/tenants/`+k.a.String()+`/members/x' WHERE id = $1`, tampered.ID)
	if _, err := k.st.ClaimAssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, tampered.ID); !errors.Is(err, store.ErrAssistantActionTampered) {
		t.Fatalf("claim of a tampered call: %v", err)
	}
	if got, _ := k.st.AssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, tampered.ID); got.State != store.AssistantRefused {
		t.Errorf("a tampered call is %s", got.State)
	}
	// a body sealed for another action does not open for this one
	swapped, _ := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, c, k.owner))
	opExec(t, k.pool, `UPDATE assistant_action SET body_sealed = (SELECT body_sealed FROM assistant_action WHERE id = $2)
		WHERE id = $1`, swapped.ID, a.ID)
	if _, err := k.st.ClaimAssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, swapped.ID); err == nil {
		t.Fatal("a body moved from another action opened")
	}

	// cancelled
	cancel, _ := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, c, k.owner))
	if err := k.st.CancelAssistantAction(ctx, store.Scope{}, k.a, member, cancel.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another member cancels: %v", err)
	}
	if err := k.st.CancelAssistantAction(ctx, store.Scope{}, k.a, k.owner, cancel.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.ClaimAssistantAction(ctx, store.Scope{}, k.ring, k.a, k.owner, cancel.ID); !errors.Is(err, store.ErrAssistantActionDecided) {
		t.Fatalf("claim after cancel: %v", err)
	}
}

// TestAssistantGateUsageAndLease: usage adds up across calls, the plan and the organisation's own setting are read,
// and one turn at a time runs per person.
func TestAssistantGateUsageAndLease(t *testing.T) {
	k := newKeyed(t)
	now := time.Now()
	for range 2 {
		if err := k.st.AddAssistantUsage(ctx, store.Scope{}, k.a, k.owner, now, store.AssistantUsage{Turns: 1, ToolCalls: 3,
			InputTokens: 100, OutputTokens: 20}); err != nil {
			t.Fatal(err)
		}
	}
	g, err := k.st.AssistantGate(ctx, store.Scope{}, k.a, k.owner, now)
	if err != nil || g.Tenant != nil || !g.PlanAllows || g.MonthTokenLimit != nil || g.MonthTokens != 240 ||
		g.UserToday.Turns != 2 || g.UserToday.ToolCalls != 6 || g.TenantStatus != "active" {
		t.Fatalf("gate: %+v %v", g, err)
	}
	if _, err := k.st.SetTenantPlan(ctx, k.opA, k.a, "", json.RawMessage(`{"features":{"assistant":false},
		"max_assistant_tokens_month":1000}`)); err != nil {
		t.Fatal(err)
	}
	off := false
	tn, err := k.st.SetTenantAssistant(ctx, store.Scope{UserID: k.owner}, k.a, &off, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.SetTenantAssistant(ctx, store.Scope{UserID: k.owner}, k.a, nil, tn.Version-1); !errors.Is(err, store.ErrVersion) {
		t.Fatalf("stale version: %v", err)
	}
	if on, v, err := k.st.TenantAssistant(ctx, store.Scope{UserID: k.owner}, k.a); err != nil || on == nil || *on || v != tn.Version {
		t.Fatalf("tenant setting: %v %d %v", on, v, err)
	}
	g, err = k.st.AssistantGate(ctx, store.Scope{}, k.a, k.owner, now)
	if err != nil || g.Tenant == nil || *g.Tenant || g.PlanAllows || g.MonthTokenLimit == nil || *g.MonthTokenLimit != 1000 {
		t.Fatalf("gate after: %+v %v", g, err)
	}
	events, err := k.st.ListAudit(ctx, k.opA, store.AuditQuery{Tenant: &k.a, Action: "tenant.assistant.changed"})
	if err != nil || len(events) != 1 || dataOf(t, events[0])["assistant"] != "off" || dataOf(t, events[0])["from"] != "default" {
		t.Fatalf("audit: %+v %v", events, err)
	}
	if u, err := k.st.AssistantInstallationUsage(ctx, now); err != nil || u.Tokens() != 240 || u.Turns != 2 {
		t.Fatalf("installation usage: %+v %v", u, err)
	}
	// acme is not alone until globex is no longer active
	if other, err := k.st.OtherActiveTenant(ctx, k.a); err != nil || !other {
		t.Fatalf("with another organisation: %v %v", other, err)
	}
	if _, err := k.st.ChangeTenantStatus(ctx, k.opA, k.b, store.TenantAction{Do: "suspend", Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	if other, err := k.st.OtherActiveTenant(ctx, k.a); err != nil || other {
		t.Fatalf("with a suspended organisation only: %v %v", other, err)
	}

	conv := newConversation(t, k, k.a, k.owner, "t")
	token, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute); !errors.Is(err, store.ErrAssistantBusy) {
		t.Fatalf("second turn: %v", err)
	}
	// another organisation is another lease
	if _, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.b, k.owner, conv.ID, time.Minute); err != nil {
		t.Fatalf("a turn in another organisation: %v", err)
	}
	if err := k.st.ReleaseAssistantTurn(ctx, store.Scope{}, k.a, k.owner, token); err != nil {
		t.Fatal(err)
	}
	stuck, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	// a lease left by a replica that stopped runs out
	opExec(t, k.pool, `UPDATE assistant_turn_lease SET until = now() - interval '1 second' WHERE token = $1`, stuck)
	if _, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute); err != nil {
		t.Fatalf("after the lease ran out: %v", err)
	}
	// releasing an old lease does not release the new one
	if err := k.st.ReleaseAssistantTurn(ctx, store.Scope{}, k.a, k.owner, stuck); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute); !errors.Is(err, store.ErrAssistantBusy) {
		t.Fatalf("an old token released the new lease: %v", err)
	}
}

// TestAssistantPrivacyLifecycle: a person's export holds their conversations, their erasure removes them, an
// organisation's purge removes its own, and retention removes expired ones (§8.2).
func TestAssistantPrivacyLifecycle(t *testing.T) {
	k := newKeyed(t)
	other := user(t, k.st, "o@acme.test")
	if _, err := k.st.AddMember(ctx, store.Scope{UserID: k.owner}, k.a, other, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.AddMember(ctx, store.Scope{UserID: k.owner}, k.b, other, "owner"); err != nil {
		t.Fatal(err)
	}
	ca := newConversation(t, k, k.a, other, "in acme")
	if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, other, ca.ID, assistantKeep, "",
		[]store.NewAssistantMessage{{Role: store.AssistantRoleUser, Content: "make a workspace"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.st.CreateAssistantAction(ctx, store.Scope{}, k.ring, proposal(k, ca, other)); err != nil {
		t.Fatal(err)
	}
	cb := newConversation(t, k, k.b, other, "in globex")
	mine := newConversation(t, k, k.a, k.owner, "the owner's")

	data, err := k.st.ExportUserData(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Assistant) != 2 || data.Assistant[0].Title != "in acme" || len(data.Assistant[0].Messages) != 1 ||
		data.Assistant[0].Messages[0].Content != "make a workspace" || len(data.Assistant[0].Actions) != 1 ||
		string(data.Assistant[0].Actions[0].Card) == "" || data.Assistant[1].Title != "in globex" {
		t.Fatalf("export: %+v", data.Assistant)
	}
	raw, _ := json.Marshal(data)
	if !strings.Contains(string(raw), `"assistant_conversations"`) || strings.Contains(string(raw), "the owner's") {
		t.Fatalf("export shows someone else's conversation or none: %s", raw)
	}
	// an owner's export when nothing is there
	if data, err := k.st.ExportUserData(ctx, user(t, k.st, "n@acme.test")); err != nil || data.Assistant == nil || len(data.Assistant) != 0 {
		t.Fatalf("empty export: %+v %v", data.Assistant, err)
	}

	if err := k.st.AddAssistantUsage(ctx, store.Scope{}, k.a, other, time.Now(), store.AssistantUsage{Turns: 1}); err != nil {
		t.Fatal(err)
	}
	if err := k.st.DeleteUser(ctx, k.opA, other); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := operatorRow(k.pool, `SELECT (SELECT count(*) FROM assistant_conversation WHERE user_id = '`+other.String()+`')
		+ (SELECT count(*) FROM assistant_message WHERE user_id = '`+other.String()+`')
		+ (SELECT count(*) FROM assistant_action WHERE user_id = '`+other.String()+`')
		+ (SELECT count(*) FROM assistant_usage WHERE user_id = '`+other.String()+`')`, &n); err != nil || n != 0 {
		t.Fatalf("after erasure %d rows remain (%v)", n, err)
	}
	_ = cb
	if _, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.a, k.owner, mine.ID); err != nil {
		t.Fatalf("someone else's erasure removed this conversation: %v", err)
	}

	// retention
	expiring := newConversation(t, k, k.b, k.owner, "old")
	opExec(t, k.pool, `UPDATE assistant_conversation SET expires_at = now() - interval '1 second' WHERE id = $1`, expiring.ID)
	if _, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.b, k.owner, expiring.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an expired conversation is still shown: %v", err)
	}
	p, err := k.st.PurgeAssistant(ctx)
	if err != nil || p.Conversations != 1 {
		t.Fatalf("retention: %+v %v", p, err)
	}

	// purging the organisation
	opExec(t, k.pool, `UPDATE tenant SET status = 'pending_deletion', purge_after = now() - interval '1 second' WHERE id = $1`, k.a)
	if n, err := k.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if err := operatorRow(k.pool, `SELECT count(*) FROM assistant_conversation WHERE tenant_id = '`+k.a.String()+`'`, &n); err != nil || n != 0 {
		t.Fatalf("after the purge %d conversations remain (%v)", n, err)
	}
}

// TestAssistantSettingsStore: the model configuration is one row that only operator scope reads, its changes are
// audited without the key, optimistic concurrency holds, and keys:rewrap re-seals the key.
func TestAssistantSettingsStore(t *testing.T) {
	k := newKeyed(t)
	cur, err := k.st.AssistantSettings(ctx)
	if err != nil || cur.Enabled || cur.Version != 0 || cur.Kind != "" {
		t.Fatalf("a new installation's settings: %+v %v", cur, err)
	}
	if n := countAs(t, k.pool, k.a, k.owner, `SELECT count(*) FROM assistant_settings`); n != 0 {
		t.Fatalf("a tenant scope reads %d settings rows", n)
	}

	const key = "sk-ant-canary-0123456789"
	kind, label, enabled := provider.Anthropic, "Model: Claude, at Anthropic", true
	secret := provider.NewSecret(key)
	next, ch, err := provider.Apply(cur, provider.Update{Enabled: &enabled, Kind: &kind, Label: &label, APIKey: &secret},
		k.ring, provider.ValidateOptions{}, time.Now(), k.owner.String())
	if err != nil {
		t.Fatal(err)
	}
	ctxOp := store.WithActor(ctx, store.Actor{Kind: "operator", ID: k.owner, Email: "a@acme.test"})
	saved, err := k.st.PutAssistantSettings(ctxOp, k.opA, cur.Version, next, ch)
	if err != nil || saved.Version != 1 || !saved.Enabled || saved.KeyFingerprint == "" || saved.KeyOrigin != provider.AnthropicURL+":443" ||
		saved.UpdatedBy != k.owner.String() {
		t.Fatalf("saved: %+v %v", saved, err)
	}
	if _, err := k.st.PutAssistantSettings(ctxOp, k.opA, cur.Version, next, ch); !errors.Is(err, store.ErrVersion) {
		t.Fatalf("a stale version: %v", err)
	}
	if v, err := k.st.AssistantSettingsVersion(ctx); err != nil || v != 1 {
		t.Fatalf("version: %d %v", v, err)
	}
	got, err := k.st.AssistantSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := got.Config(k.ring)
	if err != nil || cfg.APIKey.Reveal() != key || cfg.Model != provider.DefaultAnthropicModel {
		t.Fatalf("config: %v %v", cfg, err)
	}
	events, err := k.st.ListAudit(ctx, k.opA, store.AuditQuery{Installation: true, Action: "assistant.settings.updated"})
	if err != nil || len(events) != 1 || dataOf(t, events[0])["key"] != "set" ||
		strings.Contains(string(events[0].Data), "canary") {
		t.Fatalf("audit: %+v %v", events, err)
	}
	var raw []byte
	if err := operatorRow(k.pool, `SELECT key_sealed FROM assistant_settings`, &raw); err != nil || bytes.Contains(raw, []byte("canary")) ||
		raw[0] == secrets.TenantVersion {
		t.Fatalf("the key is not sealed under the installation's key: %v", err)
	}

	// keys:rewrap re-seals it, and the old key is then not needed
	rotated := secrets.NewRing(kek(t, 2), kek(t, 1))
	st, _ := k.replica(rotated)
	status, err := st.KeyStatus(ctx, rotated)
	if err != nil || status.PreviousKeyItems == 0 {
		t.Fatalf("status: %+v %v", status, err)
	}
	if res, err := st.RewrapSecrets(ctx, rotated); err != nil || len(res.Failed) != 0 || res.Rewrapped == 0 {
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	only := secrets.NewRing(kek(t, 2))
	st, _ = k.replica(only)
	got, err = st.AssistantSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := got.Config(only); err != nil || cfg.APIKey.Reveal() != key {
		t.Fatalf("after rewrap: %v", err)
	}
}

// TestAssistantSealedColumnsRewrap: conversations sealed under the installation's key (tenant keys off) are
// rewrapped like every other installation secret.
func TestAssistantSealedColumnsRewrap(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	ring := secrets.NewRing(kek(t, 1))
	owner := user(t, st, "a@acme.test")
	tid := tenant(t, st, owner, "acme").ID
	c, err := st.CreateAssistantConversation(ctx, store.Scope{}, ring, tid, owner, "title", assistantKeep)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendAssistantMessages(ctx, store.Scope{}, ring, tid, owner, c.ID, assistantKeep, "",
		[]store.NewAssistantMessage{{Role: store.AssistantRoleUser, Content: "hello"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAssistantAction(ctx, store.Scope{}, ring, store.NewAssistantAction{TenantID: tid, UserID: owner,
		ConversationID: c.ID, OperationID: "createWorkspace", Class: "change", Method: "POST",
		Path: "/v1/tenants/" + tid.String() + "/workspaces", Body: []byte(`{"name":"x"}`), Card: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	rotated := secrets.NewRing(kek(t, 2), kek(t, 1))
	res, err := st.RewrapSecrets(ctx, rotated)
	if err != nil || res.Rewrapped != 4 || len(res.Failed) != 0 { // title, message, body, card
		t.Fatalf("rewrap: %+v %v", res, err)
	}
	only := secrets.NewRing(kek(t, 2))
	th, err := st.AssistantThread(ctx, store.Scope{}, only, tid, owner, c.ID)
	if err != nil || th.Conversation.Title != "title" || th.Messages[0].Content != "hello" || len(th.Actions) != 1 {
		t.Fatalf("after rewrap: %+v %v", th, err)
	}
}

// TestAuditVia: an event made through the assistant carries via in its hash and is found by it; events without it,
// written before and after, verify as before.
func TestAuditVia(t *testing.T) {
	st, _ := setup(t)
	owner := user(t, st, "a@acme.test")
	tn := tenant(t, st, owner, "acme")
	via := &store.Via{Kind: store.ViaAssistant, Conversation: "c1", Action: "a1"}
	actx := store.WithActor(ctx, store.Actor{Kind: "user", ID: owner, Email: "a@acme.test", Via: via, RequestID: "r1"})
	if _, err := st.CreateWorkspace(actx, store.Scope{UserID: owner}, tn.ID, "Through the assistant"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkspace(store.WithActor(ctx, store.Actor{Kind: "user", ID: owner}), store.Scope{UserID: owner},
		tn.ID, "Directly"); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListAudit(ctx, operator, store.AuditQuery{Tenant: &tn.ID, Via: store.ViaAssistant})
	if err != nil || len(events) != 1 || events[0].Actor.Via == nil || *events[0].Actor.Via != *via {
		t.Fatalf("via events: %+v %v", events, err)
	}
	raw, _ := json.Marshal(events[0])
	if !strings.Contains(string(raw), `"via":{"kind":"assistant","conversation":"c1","action":"a1"}`) {
		t.Fatalf("event JSON: %s", raw)
	}
	all, err := st.ListAudit(ctx, operator, store.AuditQuery{Tenant: &tn.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		h, err := e.ComputeHash()
		if err != nil || h != e.Hash {
			t.Errorf("event %d (%s) does not recompute: %v", e.Seq, e.Action, err)
		}
		if e.Actor.Via == nil {
			if c, _ := e.Canonical(); strings.Contains(string(c), `"via"`) {
				t.Errorf("an event without via hashes it: %s", c)
			}
		}
	}
	v, err := st.VerifyAudit(ctx, operator, tn.ID)
	if err != nil || !v.OK || !v.Complete {
		t.Fatalf("verify: %+v %v", v, err)
	}
	// the mark is in the hash: changing it breaks the chain
	tampered := events[0]
	tampered.Actor.Via = &store.Via{Kind: store.ViaAssistant, Conversation: "c2", Action: "a1"}
	if h, _ := tampered.ComputeHash(); h == events[0].Hash {
		t.Fatal("via is not covered by the hash")
	}
}

// TestUpgradeToAssistantKeepsAuditChains: a chain written before migration 0060 still verifies after it, and goes on
// verifying with events that carry via.
func TestUpgradeToAssistantKeepsAuditChains(t *testing.T) {
	urls := testdb.NewURLs(t, false)
	const runtimeRole = "matura_test_app"
	owner := connect(t, urls.Owner)
	if err := store.MigrateBefore(ctx, owner, runtimeRole, "0060"); err != nil {
		t.Fatal(err)
	}
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	// written by this version's code against the old schema would fail (it names via), so the old rows are written
	// the way the previous version wrote them: through the old column list
	tid := uuid.New()
	opExec(t, pool, `INSERT INTO tenant (id, slug, name, kind, status, version) VALUES ($1, 'old', 'Old', 'company', 'active', 1)`, tid)
	prev := make([]byte, 32)
	for seq := int64(1); seq <= 3; seq++ {
		e := store.AuditEvent{TenantID: &tid, Seq: seq, Time: time.Now().UTC().Truncate(time.Microsecond),
			Actor: store.AuditActor{Kind: "system"}, Action: "seeded", Target: "t", Data: json.RawMessage(`{}`),
			PrevHash: hexOf(prev)}
		h, err := e.ComputeHash()
		if err != nil {
			t.Fatal(err)
		}
		sum := unhex(t, h)
		opExec(t, pool, `INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, target, data, prev_hash, hash)
			VALUES ($1, $2, $3, 'system', 'seeded', 't', '{}', $4, $5)`, tid, seq, e.Time, prev, sum)
		opExec(t, pool, `INSERT INTO audit_chain (chain, seq, hash) VALUES ($1, $2, $3)
			ON CONFLICT (chain) DO UPDATE SET seq = EXCLUDED.seq, hash = EXCLUDED.hash`, tid, seq, sum)
		prev = sum
	}
	if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool)
	if v, err := st.VerifyAudit(ctx, operator, tid); err != nil || !v.OK || v.Events != 3 {
		t.Fatalf("after the migration: %+v %v", v, err)
	}
	actx := store.WithActor(ctx, store.Actor{Kind: "user", ID: tid, Via: &store.Via{Kind: store.ViaAssistant, Conversation: "c"}})
	if err := st.RecordAudit(actx, operator, tid, "assistant.test", "t", map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if v, err := st.VerifyAudit(ctx, operator, tid); err != nil || !v.OK || v.Events != 4 {
		t.Fatalf("with a via event: %+v %v", v, err)
	}
	var settings int
	if err := operatorRow(pool, `SELECT count(*) FROM assistant_settings`, &settings); err != nil || settings != 1 {
		t.Fatalf("settings row: %d %v", settings, err)
	}
}

func hexOf(b []byte) string { return hex.EncodeToString(b) }

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func dataOf(t *testing.T, e store.AuditEvent) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(e.Data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestAssistantTurnStop: a stop marks the running turn of that conversation and person only, and the next turn does not
// inherit it, whether the lease was given back or ran out.
func TestAssistantTurnStop(t *testing.T) {
	k := newKeyed(t)
	conv, other := newConversation(t, k, k.a, k.owner, "t"), newConversation(t, k, k.a, k.owner, "u")
	stop := func(user, conversation uuid.UUID) (uuid.UUID, error) {
		return k.st.StopAssistantTurn(ctx, store.Scope{}, k.a, user, conversation)
	}
	state := func(token uuid.UUID, held, stopped bool) {
		t.Helper()
		if h, s, err := k.st.AssistantTurnState(ctx, store.Scope{}, k.a, k.owner, token); err != nil || h != held || s != stopped {
			t.Fatalf("held %v stop %v err %v, want %v %v", h, s, err, held, stopped)
		}
	}
	if got, err := stop(k.owner, conv.ID); err != nil || got != uuid.Nil {
		t.Fatalf("nothing runs: %v %v", got, err)
	}
	token, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := stop(k.owner, other.ID); err != nil || got != uuid.Nil {
		t.Fatalf("another conversation: %v %v", got, err)
	}
	if _, err := stop(uuid.New(), conv.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another person: %v", err)
	}
	state(token, true, false)
	if got, err := stop(k.owner, conv.ID); err != nil || got != token {
		t.Fatalf("stop: %v %v", got, err)
	}
	state(token, true, true)
	opExec(t, k.pool, `UPDATE assistant_turn_lease SET until = now() - interval '1 second' WHERE token = $1`, token)
	state(token, false, false)
	next, err := k.st.AcquireAssistantTurn(ctx, store.Scope{}, k.a, k.owner, conv.ID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	state(next, true, false)
}
