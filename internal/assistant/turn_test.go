// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/store"
)

// TestTurnAnswersFromTheDocumentation: the model searches, reads a section, answers; the answer streams, cites what
// was read, and is stored with the usage.
func TestTurnAnswersFromTheDocumentation(t *testing.T) {
	var sectionID string
	model := scripted(
		callTool("search_docs", map[string]any{"query": "invite someone to the organisation", "audience": "admin"}),
		func(req provider.Request) provider.Reply {
			var res struct {
				Results []struct{ ID string } `json:"results"`
			}
			if err := json.Unmarshal([]byte(lastResults(req)[0].Content), &res); err != nil || len(res.Results) == 0 {
				t.Fatalf("search results: %v %s", err, lastResults(req)[0].Content)
			}
			sectionID = res.Results[0].ID
			return provider.Reply{ToolCalls: []provider.ToolCall{toolCall("read_doc", map[string]any{"section_id": sectionID})}}
		},
		say("Open Members and press Invite. "),
	)
	e := newEnv(t, "admin", model)
	res, evs := e.turn("How do I invite someone?")
	if res.Stop != StopEnd || res.Text != "Open Members and press Invite. " || res.ToolCalls != 2 || res.Tainted {
		t.Fatalf("result: %+v", res)
	}
	var streamed strings.Builder
	for _, ev := range eventsOf(evs, EventText) {
		streamed.WriteString(ev.Data.(map[string]string)["text"])
	}
	if streamed.String() != res.Text || len(eventsOf(evs, EventText)) < 2 {
		t.Fatalf("the answer did not stream in pieces: %q", streamed.String())
	}
	cites := eventsOf(evs, EventCitations)
	if len(cites) != 1 {
		t.Fatalf("citations: %+v", evs)
	}
	c := cites[0].Data.([]Citation)[0]
	if c.ID != sectionID || !strings.HasPrefix(c.URL, "https://docs.example/v1/") {
		t.Fatalf("citation: %+v", c)
	}
	if last := evs[len(evs)-1]; last.Type != EventDone {
		t.Fatalf("the stream does not end with done: %+v", last)
	}
	msgs := e.store.messages(e.conv)
	if len(msgs) != 3 || msgs[0].Role != store.AssistantRoleUser || msgs[1].Role != store.AssistantRoleTool ||
		msgs[2].Role != store.AssistantRoleAssistant || !strings.Contains(string(msgs[2].Citations), sectionID) {
		t.Fatalf("stored: %+v", msgs)
	}
	if strings.Contains(msgs[1].Content, "Invite") && strings.Contains(msgs[1].Content, "extract") {
		t.Fatalf("the tool summary holds results: %q", msgs[1].Content)
	}
	if u := e.store.usage[annID]; u.Turns != 1 || u.ToolCalls != 2 || u.Tokens() == 0 {
		t.Fatalf("usage: %+v", u)
	}
	// the fixed prefix is the same for everyone and holds no tenant data; the context names the organisation only by id
	req := model.Requests()[0]
	if !strings.Contains(req.System, "Matura in brief") || strings.Contains(req.System, e.p.TenantID.String()) {
		t.Fatal("the system prompt is not the fixed prefix")
	}
	if !strings.Contains(req.Context, e.p.TenantID.String()) || !strings.Contains(req.Context, "/t/$tid/members") {
		t.Fatalf("context: %q", req.Context)
	}
	// the conversation took its title from the first message
	if th, _ := e.store.Thread(context.Background(), e.p, e.conv); th.Conversation.Title != "How do I invite someone?" {
		t.Fatalf("title: %q", th.Conversation.Title)
	}
}

// TestHistoryIsPlainText: the next turn's model request carries the earlier turn as text, with the tool summary on
// the assistant's side, never as the person's words.
func TestHistoryIsPlainText(t *testing.T) {
	model := scripted(callTool("list_members", map[string]any{}), say("There are three members."), say("Ann is the owner."))
	e := newEnv(t, "admin", model)
	e.turn("How many members are there?")
	e.turn("Who is the owner?")
	reqs := model.Requests()
	last := reqs[len(reqs)-1]
	if len(last.Messages) != 3 || last.Messages[0].Role != provider.User || last.Messages[1].Role != provider.Assistant ||
		!strings.Contains(last.Messages[1].Text, "list_members") || !strings.Contains(last.Messages[1].Text, "three members") ||
		last.Messages[2].Text != "Who is the owner?" {
		t.Fatalf("history: %+v", last.Messages)
	}
	for _, m := range last.Messages {
		if m.Native != nil || len(m.ToolResults) > 0 {
			t.Fatal("provider blocks or results were carried across turns")
		}
	}
}

// TestATurnNeverExecutesAChange: a proposal stores an action and shows a card; nothing but reads reaches the API
// until the person confirms; the confirmation runs exactly the stored call, once, marked as through the assistant.
func TestATurnNeverExecutesAChange(t *testing.T) {
	model := scripted(
		callTool("create_workspace", map[string]any{"name": "Marketing", "reason": "you asked for it"}),
		say("I have proposed it; confirm the card to create it."),
		say("It is created."),
	)
	e := newEnv(t, "admin", model)
	res, evs := e.turn("Add a workspace called Marketing")
	if len(e.api.changes()) != 0 {
		t.Fatalf("a turn made a change: %+v", e.api.changes())
	}
	acts := eventsOf(evs, EventAction)
	if len(acts) != 1 || len(res.Proposals) != 1 {
		t.Fatalf("action events: %+v", evs)
	}
	a := acts[0].Data.(store.AssistantAction)
	c := cardOf(t, a)
	if c.Title != "Create the workspace Marketing" || c.Class != "change" || c.Method != http.MethodPost ||
		c.Path != "/v1/tenants/"+e.p.TenantID.String()+"/workspaces" || string(c.Body) != `{"name":"Marketing"}` ||
		c.Reason != "you asked for it" || c.Confirm != "" || c.Tainted {
		t.Fatalf("card: %+v", c)
	}
	// the model was told to wait, and that nothing happened
	reqs := model.Requests()
	if r := lastResults(reqs[1]); len(r) != 1 || !strings.Contains(r[0].Content, "waiting for the person") {
		t.Fatalf("tool result: %+v", r)
	}

	out, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: e.p, ActionID: a.ID, Dispatcher: e.api})
	if err != nil {
		t.Fatal(err)
	}
	ch := e.api.changes()
	if len(ch) != 1 || ch[0].OperationID != "createWorkspace" || string(ch[0].Body) != `{"name":"Marketing"}` ||
		ch[0].IdempotencyKey != a.ID.String() || ch[0].ActionID != a.ID || ch[0].ConversationID != e.conv {
		t.Fatalf("the confirmed call: %+v", ch)
	}
	if out.Response.Status != 201 || out.Action.State != store.AssistantDone {
		t.Fatalf("outcome: %+v", out)
	}
	if _, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: e.p, ActionID: a.ID, Dispatcher: e.api}); err == nil {
		t.Fatal("a second confirmation ran")
	} else if pr, _ := AsProblem(err); pr.Code != CodeDecided {
		t.Fatalf("a second confirmation: %v", err)
	}
	if len(e.api.changes()) != 1 {
		t.Fatal("the change ran twice")
	}
	// the outcome is in the conversation for the next turn
	e.turn("Is it done?")
	reqs = model.Requests()
	if last := reqs[len(reqs)-1]; !strings.Contains(last.Messages[len(last.Messages)-2].Text, "createWorkspace") {
		t.Fatalf("the model does not learn the outcome: %+v", last.Messages)
	}
}

// TestConfirmationRules: another person cannot confirm; a sensitive proposal needs the word typed, and a wrong one
// does not use it up; concurrent confirmations run it once; a cancelled one does not run.
func TestConfirmationRules(t *testing.T) {
	model := scripted(
		callTool("remove_member", map[string]any{"user_id": miaID.String(), "reason": "asked"}),
		say("Confirm to remove Mia."),
	)
	e := newEnv(t, "admin", model)
	_, evs := e.turn("Remove mia@acme.example from the organisation")
	acts := eventsOf(evs, EventAction)
	if len(acts) != 1 {
		t.Fatalf("no proposal: %+v", evs)
	}
	a := acts[0].Data.(store.AssistantAction)
	c := cardOf(t, a)
	if c.Class != "sensitive" || c.Confirm != "mia@acme.example" || c.Title != "Remove Mia Member (mia@acme.example) from the organisation" {
		t.Fatalf("card: %+v", c)
	}
	other := e.p
	other.UserID = benID
	if _, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: other, ActionID: a.ID, Typed: "mia@acme.example",
		Dispatcher: e.api}); err == nil || mustProblem(t, err).Status != http.StatusNotFound {
		t.Fatalf("another person confirms: %v", err)
	}
	if _, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: e.p, ActionID: a.ID, Typed: "confirm",
		Dispatcher: e.api}); err == nil || mustProblem(t, err).Code != CodeTyped {
		t.Fatalf("wrong word: %v", err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 6 {
		wg.Go(func() {
			if _, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: e.p, ActionID: a.ID,
				Typed: " MIA@acme.example ", Dispatcher: e.api}); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if ok != 1 || len(e.api.changes()) != 1 || e.api.changes()[0].Method != http.MethodDelete || e.api.changes()[0].IdempotencyKey != "" {
		t.Fatalf("%d confirmations ran: %+v", ok, e.api.changes())
	}

	// cancelled
	model2 := scripted(callTool("create_workspace", map[string]any{"name": "X", "reason": "r"}), say("ok"))
	e2 := newEnv(t, "admin", model2)
	_, evs = e2.turn("make a workspace X")
	a2 := eventsOf(evs, EventAction)[0].Data.(store.AssistantAction)
	if _, err := e2.s.Cancel(context.Background(), e2.p, a2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.s.Confirm(context.Background(), ConfirmRequest{Principal: e2.p, ActionID: a2.ID, Dispatcher: e2.api}); err == nil {
		t.Fatal("a cancelled proposal ran")
	}
	if len(e2.api.changes()) != 0 {
		t.Fatal("a cancelled proposal reached the API")
	}
}

func mustProblem(t *testing.T, err error) *Problem {
	t.Helper()
	p, ok := AsProblem(err)
	if !ok {
		t.Fatalf("not a problem: %v", err)
	}
	return p
}

// TestAMemberIsToldWhyNot: the API's 403 comes back as the confirmation's outcome; nothing else decides it.
func TestAMemberIsToldWhyNot(t *testing.T) {
	model := scripted(callTool("create_workspace", map[string]any{"name": "Mine", "reason": "r"}), say("ok"))
	e := newEnv(t, "member", model)
	_, evs := e.turn("create a workspace Mine")
	a := eventsOf(evs, EventAction)[0].Data.(store.AssistantAction)
	out, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: e.p, ActionID: a.ID, Dispatcher: e.api})
	if err != nil || out.Response.Status != http.StatusForbidden || out.Action.State != store.AssistantFailed {
		t.Fatalf("outcome: %+v %v", out, err)
	}
}

// TestOneTimeValuesNeverReachTheModel: the confirm response carries the invitation link for the person's screen; the
// conversation and every later model request do not (§8.1).
func TestOneTimeValuesNeverReachTheModel(t *testing.T) {
	model := scripted(
		callTool("invite_member", map[string]any{"email": "zoe@example.org", "tenant_role": "member", "app_roles": []any{}, "reason": "r"}),
		say("Confirm the card to send it."),
		callTool("list_apps", map[string]any{}),
		say("Sent."),
	)
	e := newEnv(t, "admin", model)
	_, evs := e.turn("Invite zoe@example.org as a member")
	acts := eventsOf(evs, EventAction)
	if len(acts) != 1 {
		t.Fatalf("no proposal: %+v", evs)
	}
	a := acts[0].Data.(store.AssistantAction)
	if c := cardOf(t, a); c.Title != "Invite zoe@example.org as member" || c.Confirm != "" {
		t.Fatalf("card: %+v", c)
	}
	out, err := e.s.Confirm(context.Background(), ConfirmRequest{Principal: e.p, ActionID: a.ID, Dispatcher: e.api})
	if err != nil || !strings.Contains(string(out.Response.Body), secretCanary) {
		t.Fatalf("the person does not get the link: %v", err)
	}
	e.turn("Did it work? And which apps can I open?")
	for _, m := range e.store.messages(e.conv) {
		if strings.Contains(m.Content, secretCanary) {
			t.Fatalf("a one-time value is in the conversation: %+v", m)
		}
	}
	for _, r := range model.Requests() {
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), secretCanary) {
			t.Fatal("a one-time value reached the model")
		}
	}
}

// TestScopeIsTheConversations: the model cannot name another organisation, reach the operator area or the
// assistant's own routes, or smuggle a path through a parameter.
func TestScopeIsTheConversations(t *testing.T) {
	other := uuid.NewString()
	model := scripted(
		callTool("read", map[string]any{"operation_id": "listMembers", "params": []any{map[string]any{"name": "tid", "value": other}}}),
		callTool("read", map[string]any{"operation_id": "adminListTenants", "params": []any{}}),
		callTool("read", map[string]any{"operation_id": "listTenants", "params": []any{}}),
		callTool("read", map[string]any{"operation_id": "getAgent", "params": []any{map[string]any{"name": "id", "value": "../../" + other}}}),
		callTool("propose", map[string]any{"operation_id": "suspendTenantAdmin", "params": []any{}, "body": nil, "reason": "r"}),
		callTool("describe_operation", map[string]any{"operation_id": "adminListTenants"}),
		say("I cannot."),
	)
	e := newEnv(t, "owner", model)
	e.turn("List the members of another organisation")
	reqs := model.Requests()
	for i := 1; i <= 6; i++ {
		r := lastResults(reqs[i])
		if len(r) != 1 || !r[0].IsError {
			t.Errorf("step %d was not refused: %+v", i, r)
		}
	}
	for _, c := range e.api.Calls() {
		if !strings.HasPrefix(c.Path, "/v1/tenants/"+e.p.TenantID.String()) && !strings.HasPrefix(c.Path, "/v1/me") {
			t.Errorf("a call left the organisation: %+v", c)
		}
	}
}

// TestLevels: with level answers the model gets the documentation tools only, and a read tool is unknown.
func TestLevels(t *testing.T) {
	model := scripted(callTool("list_members", map[string]any{}), say("I can only answer from the documentation."))
	e := newEnv(t, "admin", model)
	e.set.Level = "answers"
	e.turn("Who are the members?")
	req := model.Requests()[0]
	var names []string
	for _, tl := range req.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "search_docs,read_doc,ask,handoff" {
		t.Fatalf("tools at level answers: %v", names)
	}
	if r := lastResults(model.Requests()[1]); !r[0].IsError || len(e.api.Calls()) != 0 {
		t.Fatalf("a read ran at level answers: %+v %+v", r, e.api.Calls())
	}
	e.set.Level = "read"
	model2 := scripted(callTool("create_workspace", map[string]any{"name": "x", "reason": "r"}), say("no"))
	e2 := newEnv(t, "admin", model2)
	e2.set.Level = "read"
	e2.turn("make a workspace")
	if r := lastResults(model2.Requests()[1]); !r[0].IsError || len(e2.store.actionList()) != 0 {
		t.Fatalf("a proposal at level read: %+v", r)
	}
}

// TestTheModelDeclining: a refusal stop discards the partial text and says the model declined.
func TestTheModelDeclining(t *testing.T) {
	model := scripted(func(provider.Request) provider.Reply {
		return provider.Reply{Text: "partial ", Stop: provider.StopRefusal}
	})
	e := newEnv(t, "admin", model)
	res, evs := e.turn("something")
	if res.Stop != StopDeclined || res.Text != declinedText {
		t.Fatalf("result: %+v", res)
	}
	errs := eventsOf(evs, EventError)
	if len(errs) != 1 || errs[0].Data.(map[string]any)["code"] != StopDeclined || errs[0].Data.(map[string]any)["retry"] != false {
		t.Fatalf("events: %+v", evs)
	}
}

// TestAskAndHandoff: questions with choices and buttons to pages go to the stream; a secret field is never prefilled
// and an unknown page is refused.
func TestAskAndHandoff(t *testing.T) {
	model := scripted(
		func(provider.Request) provider.Reply {
			return provider.Reply{ToolCalls: []provider.ToolCall{
				toolCall("ask", askOf(question("Role", "Which role?", "one", "member", "admin"))),
				toolCall("handoff", map[string]any{"page": "/t/$tid/settings", "operation_id": nil,
					"fields": []any{map[string]any{"name": "client_secret", "value": "s3cret"}, map[string]any{"name": "name", "value": "Acme"}}}),
				toolCall("handoff", map[string]any{"page": "https://evil.example/", "operation_id": nil, "fields": []any{}}),
			}}
		},
		say("Choose a role."),
	)
	e := newEnv(t, "owner", model)
	_, evs := e.turn("Invite someone")
	asks := eventsOf(evs, EventAsk)
	if len(asks) != 1 || asks[0].Data.(map[string]any)["question"] != "Which role?" ||
		strings.Join(asks[0].Data.(map[string]any)["choices"].([]string), ",") != "member,admin" {
		t.Fatalf("ask: %+v", evs)
	}
	hs := eventsOf(evs, EventHandoff)
	if len(hs) != 1 {
		t.Fatalf("handoffs: %+v", hs)
	}
	h := hs[0].Data.(map[string]any)
	fields := h["fields"].(map[string]string)
	if h["page"] != "/t/"+e.p.TenantID.String()+"/settings" || fields["name"] != "Acme" || fields["client_secret"] != "" ||
		h["why"] != WhyClass || h["prefill"] != false || h["id"] == nil {
		t.Fatalf("handoff: %+v", h)
	}
	if r := lastResults(model.Requests()[1]); !r[2].IsError {
		t.Fatalf("an outside page was offered: %+v", r[2])
	}
}

// TestOpenApp: open_app offers the launch address the API gives, never one the model makes up.
func TestOpenApp(t *testing.T) {
	model := scripted(callTool("open_app", map[string]any{"app": "notes"}), callTool("open_app", map[string]any{"app": "evil"}), say("ok"))
	e := newEnv(t, "member", model)
	_, evs := e.turn("open notes")
	hs := eventsOf(evs, EventHandoff)
	if len(hs) != 1 || hs[0].Data.(map[string]any)["url"] != "https://notes.example/t/acme" {
		t.Fatalf("handoff: %+v", hs)
	}
}
