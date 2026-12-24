// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/fake"
	"github.com/marunsct/Platform/internal/store"
)

// The turn protocol's second version (docs/review/2026-11-30-assistant-ux.md §5): stored widgets, questions with
// options the server loads, answers checked against what was stored, next steps and card facts written by the server.

// send starts a turn from req (Principal, ConversationID and Dispatcher filled in) and runs it.
func (e *env) send(req TurnRequest) (TurnResult, []Event, error) {
	e.t.Helper()
	req.Principal, req.ConversationID, req.Dispatcher = e.p, e.conv, e.api
	t, err := e.s.StartTurn(context.Background(), req)
	if err != nil {
		return TurnResult{}, nil, err
	}
	var evs []Event
	res := t.Run(context.Background(), func(ev Event) { evs = append(evs, ev) })
	return res, evs, nil
}

func (e *env) answer(id uuid.UUID, values [][]string, other *string) (TurnResult, []Event, error) {
	e.t.Helper()
	return e.send(TurnRequest{Answer: &Answer{AskID: id, Values: values, Other: other}})
}

// widgetsOf are the conversation's stored widgets, by type, in order.
func (e *env) widgetsOf(typ string) []store.AssistantMessage {
	var out []store.AssistantMessage
	for _, m := range e.store.messages(e.conv) {
		if m.Role == store.AssistantRoleWidget && widgetType(m) == typ {
			out = append(out, m)
		}
	}
	return out
}

func askEvent(t *testing.T, evs []Event) AskWidget {
	t.Helper()
	asks := eventsOf(evs, EventAsk)
	if len(asks) != 1 {
		t.Fatalf("asks: %+v", evs)
	}
	raw, _ := json.Marshal(asks[0].Data)
	var w AskWidget
	if err := json.Unmarshal(raw, &w); err != nil || w.ID == uuid.Nil {
		t.Fatalf("ask event %s: %v", raw, err)
	}
	return w
}

func values(o []AskOption) []string {
	var out []string
	for _, x := range o {
		out = append(out, x.Value+"="+x.Label)
	}
	return out
}

// TestAskSourcesAreReadAsThePerson: options from a source are read through the person's own API calls, carry ids,
// and are not shown to the model, which is told only how many there are.
func TestAskSourcesAreReadAsThePerson(t *testing.T) {
	model := scripted(callTool("ask", askOf(
		sourced("Member", "Who should get access?", "one", SourceMembers, nil),
		sourced("App", "Which app?", "one", SourceApps, nil),
		sourced("Role", "Which role in Notes?", "many", SourceAppRoles, "notes"),
	)), say("Choose above."))
	e := newEnv(t, "owner", model)
	res, evs, err := e.send(TurnRequest{Message: "Give Mia access to Notes"})
	if err != nil {
		t.Fatal(err)
	}
	w := askEvent(t, evs)
	if len(w.Questions) != 3 {
		t.Fatalf("questions: %+v", w.Questions)
	}
	if got := strings.Join(values(w.Questions[0].Options), "|"); !strings.Contains(got, miaID.String()+"=Mia Member") ||
		w.Questions[0].Options[2].Description != "mia@acme.example · member" || w.Questions[0].Source != SourceMembers {
		t.Fatalf("member options: %s %+v", got, w.Questions[0])
	}
	if got := strings.Join(values(w.Questions[1].Options), "|"); got != "notes=Notes" { // the disabled app is left out
		t.Fatalf("app options: %s", got)
	}
	if got := strings.Join(values(w.Questions[2].Options), "|"); got != "editor=editor|viewer=viewer" {
		t.Fatalf("role options: %s", got)
	}
	// the old portal's fields, for one release
	if ev := eventsOf(evs, EventAsk)[0].Data.(map[string]any); ev["question"] != "Who should get access?" ||
		len(ev["choices"].([]string)) != 3 {
		t.Fatalf("legacy fields: %+v", ev)
	}
	// read as the person, through the dispatcher
	var ops []string
	for _, c := range e.api.Calls() {
		ops = append(ops, c.OperationID)
	}
	for _, op := range []string{"listMembers", "listTenantApps", "listApps", "listAppRoles"} {
		if !slices.Contains(ops, op) {
			t.Errorf("%s was not read through the dispatcher: %v", op, ops)
		}
	}
	// the model learns the count, not the names
	r := lastResults(model.Requests()[1])
	if len(r) != 1 || r[0].IsError || strings.Contains(r[0].Content, "Mia") || strings.Contains(r[0].Content, "acme.example") ||
		!strings.Contains(r[0].Content, "3 members to choose from") {
		t.Fatalf("tool result: %+v", r)
	}
	if res.Tainted {
		t.Error("listing options for the person tainted the turn")
	}
	// stored after the answer, under the id the event carried
	ws := e.widgetsOf(WidgetAsk)
	msgs := e.store.messages(e.conv)
	if len(ws) != 1 || ws[0].ID != w.ID || msgs[len(msgs)-1].ID != w.ID || msgs[len(msgs)-2].Role != store.AssistantRoleAssistant {
		t.Fatalf("stored: %+v", msgs)
	}
}

// TestAskSourceRefusals: a source the person may not read fails the question, so does one at the answers level;
// the organisation roles need no read.
func TestAskSourceRefusals(t *testing.T) {
	model := scripted(callTool("ask", askOf(sourced("Member", "Who?", "one", SourceMembers, nil))), say("ok"))
	e := newEnv(t, "member", model)
	e.api.deny = map[string]bool{"listMembers": true}
	_, evs, _ := e.send(TurnRequest{Message: "who?"})
	if r := lastResults(model.Requests()[1]); !r[0].IsError || !strings.Contains(r[0].Content, "403") || len(eventsOf(evs, EventAsk)) != 0 {
		t.Fatalf("a forbidden source: %+v %+v", r, evs)
	}
	if len(e.widgetsOf(WidgetAsk)) != 0 {
		t.Fatal("a failed question was stored")
	}

	model2 := scripted(func(provider.Request) provider.Reply {
		return provider.Reply{ToolCalls: []provider.ToolCall{
			toolCall("ask", askOf(sourced("Member", "Who?", "one", SourceMembers, nil))),
			toolCall("ask", askOf(sourced("Role", "Which role?", "one", SourceTenantRoles, nil))),
		}}
	}, say("ok"))
	e2 := newEnv(t, "owner", model2)
	e2.set.Level = "answers"
	_, evs, _ = e2.send(TurnRequest{Message: "invite someone"})
	r := lastResults(model2.Requests()[1])
	if !r[0].IsError || r[1].IsError || len(e2.api.Calls()) != 0 {
		t.Fatalf("at level answers: %+v calls %+v", r, e2.api.Calls())
	}
	if w := askEvent(t, evs); strings.Join(values(w.Questions[0].Options), "|") != "owner=Owner|admin=Admin|billing=Billing|member=Member" {
		t.Fatalf("organisation roles: %+v", w.Questions[0].Options)
	}
}

// TestAnswerTurn: the server writes the person's messages from an answer: the chosen options as a choice, with the
// ids the model needs, and what was typed as typed. An option from the organisation's data taints the turn.
func TestAnswerTurn(t *testing.T) {
	model := scripted(
		callTool("ask", askOf(
			sourced("Member", "Who?", "one", SourceMembers, nil),
			sourced("Role", "Which role?", "one", SourceTenantRoles, nil),
			map[string]any{"header": "Note", "question": "Anything to add?", "kind": "text", "options": nil, "source": nil,
				"source_arg": nil, "format": nil},
		)),
		say("Choose above."),
		say("Thanks."),
	)
	e := newEnv(t, "owner", model)
	_, evs, _ := e.send(TurnRequest{Message: "change a role"})
	w := askEvent(t, evs)
	other := "and tell them"
	res, _, err := e.answer(w.ID, [][]string{{miaID.String()}, {"admin"}, {"from today"}}, &other)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Tainted {
		t.Error("an option from the member list did not taint the turn")
	}
	var users []store.AssistantMessage
	for _, m := range e.store.messages(e.conv) {
		if m.Role == store.AssistantRoleUser {
			users = append(users, m)
		}
	}
	chosen := "Member: Mia Member (" + miaID.String() + ")\nRole: Admin"
	want := chosen + "\nNote: typed below" // the header is the model's word: only the answer is stored as typed
	if len(users) != 3 || users[1].Content != want || users[1].Origin != store.AssistantOriginChoice ||
		users[2].Content != "from today\nand tell them" || users[2].Origin != store.AssistantOriginTyped {
		t.Fatalf("stored: %+v", users)
	}
	reqs := model.Requests()
	last := reqs[len(reqs)-1].Messages
	if got := last[len(last)-1].Text; got != chosen+"\nNote: from today\nand tell them" {
		t.Fatalf("the model was sent %q", got)
	}
	// one turn, not two, against the conversation's limit
	if res.MessageID == uuid.Nil {
		t.Fatal("no answer stored")
	}
}

// TestAnswersAreChecked: an answer is to the latest question, unanswered, with values among its stored options, of
// the right number and kind, and without a secret; anything else is refused before a turn starts.
func TestAnswersAreChecked(t *testing.T) {
	model := scripted(
		callTool("ask", askOf(question("Role", "Which role?", "one", "member", "admin"),
			map[string]any{"header": "Email", "question": "Their address?", "kind": "text", "options": nil, "source": nil,
				"source_arg": nil, "format": "email"})),
		say("Choose."),
		say("ok"),
	)
	e := newEnv(t, "owner", model)
	_, evs, _ := e.send(TurnRequest{Message: "invite"})
	w := askEvent(t, evs)
	secret := "the password: Winter2026!"
	for _, c := range []struct {
		name   string
		id     uuid.UUID
		values [][]string
		other  *string
		status int
		code   string
	}{
		{"an unknown question", uuid.New(), [][]string{{"admin"}, {}}, nil, http.StatusNotFound, CodeNotFound},
		{"a value outside the options", w.ID, [][]string{{"owner"}, {}}, nil, http.StatusUnprocessableEntity, CodeInvalid},
		{"two values for one", w.ID, [][]string{{"admin", "member"}, {}}, nil, http.StatusUnprocessableEntity, CodeInvalid},
		{"too few lists", w.ID, [][]string{{"admin"}}, nil, http.StatusUnprocessableEntity, CodeInvalid},
		{"not an address", w.ID, [][]string{{"admin"}, {"ben at acme"}}, nil, http.StatusUnprocessableEntity, CodeInvalid},
		{"nothing", w.ID, [][]string{{}, {}}, nil, http.StatusUnprocessableEntity, CodeInvalid},
		{"a secret typed", w.ID, [][]string{{"admin"}, {}}, &secret, http.StatusUnprocessableEntity, CodeSecret},
	} {
		if _, _, err := e.answer(c.id, c.values, c.other); err == nil {
			t.Errorf("%s: accepted", c.name)
		} else if p := mustProblem(t, err); p.Status != c.status || p.Code != c.code {
			t.Errorf("%s: %+v", c.name, p)
		}
	}
	if _, _, err := e.answer(w.ID, [][]string{{"admin"}, {"ben@acme.example"}}, nil); err != nil {
		t.Fatal(err)
	}
	// answered: not again
	if _, _, err := e.answer(w.ID, [][]string{{"member"}, {}}, nil); err == nil || mustProblem(t, err).Code != CodeAnswered {
		t.Fatalf("answered twice: %v", err)
	}

	// a question passed by a typed message is not answered afterwards either
	model2 := scripted(callTool("ask", askOf(question("Role", "Which role?", "one", "member", "admin"))), say("Choose."), say("ok"))
	e2 := newEnv(t, "owner", model2)
	_, evs, _ = e2.send(TurnRequest{Message: "invite"})
	w2 := askEvent(t, evs)
	e2.turn("never mind")
	if _, _, err := e2.answer(w2.ID, [][]string{{"admin"}}, nil); err == nil || mustProblem(t, err).Code != CodeAnswered {
		t.Fatalf("an old question was answered: %v", err)
	}
	// one of message, answer and repeat
	if _, _, err := e2.send(TurnRequest{Message: "x", Repeat: uuid.New()}); err == nil || mustProblem(t, err).Status != http.StatusBadRequest {
		t.Fatalf("two at once: %v", err)
	}
}

// TestWidgetsAreStoredAndNotSentToTheModel: the question and the button come back with the conversation, in order
// after their answer, with the steps the answer took; the model never gets them.
func TestWidgetsAreStoredAndNotSentToTheModel(t *testing.T) {
	model := scripted(
		callTool("list_members", map[string]any{}),
		func(provider.Request) provider.Reply {
			return provider.Reply{Text: "Pick one.", ToolCalls: []provider.ToolCall{
				toolCall("ask", askOf(question("Role", "Which role?", "one", "member", "admin"))),
				toolCall("handoff", map[string]any{"page": "/t/$tid/invitations", "operation_id": "createInvitation", "fields": []any{}}),
			}}
		},
		say("Choose above."),
		say("Noted."),
	)
	e := newEnv(t, "owner", model)
	e.turn("invite someone")
	th, err := e.s.Conversation(context.Background(), e.p, e.conv)
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range th.Messages {
		roles = append(roles, m.Role+":"+widgetType(m))
	}
	if got := strings.Join(roles, ","); got != "user:,tool:,assistant:,widget:ask,widget:handoff" {
		t.Fatalf("stored: %s", got)
	}
	answer := th.Messages[2]
	if len(answer.Steps) != 1 || answer.Steps[0].Label != "List members" || answer.Steps[0].State != "done" {
		t.Fatalf("steps: %+v", answer.Steps)
	}
	var h map[string]any
	_ = json.Unmarshal(th.Messages[4].Widget, &h)
	if h["why"] != WhyClass || h["prefill"] != true || h["page"] != "/t/"+e.p.TenantID.String()+"/invitations" {
		t.Fatalf("handoff widget: %+v", h)
	}
	e.turn("thanks")
	reqs := model.Requests()
	raw, _ := json.Marshal(reqs[len(reqs)-1].Messages)
	if strings.Contains(string(raw), `\"type\":\"ask\"`) || strings.Contains(string(raw), "Which role?") || strings.Contains(string(raw), "prefill") {
		t.Fatalf("a widget reached the model: %s", raw)
	}
}

// TestNextSteps: next steps come only from the task registry and the product map: tasks whose operation the answer's
// documentation is about, offered to those whose role the task names, pages other than the one the person is on, and
// after a confirmation the tasks its catalogue entry names.
func TestNextSteps(t *testing.T) {
	tasks := []TaskRef{
		{ID: "invite_member", Title: "Invite someone", Operation: "createInvitation", Roles: []string{"owner", "admin"},
			Next: []string{"invite_member", "grant_app_role"}},
		{ID: "grant_app_role", Title: "Give access to an app", Operation: "createGrant", Roles: []string{"owner", "admin"}},
	}
	withTasks := func(o *Options) { o.Tasks = tasks }
	readInvites := func() *fake.Provider {
		return scripted(callTool("read_doc", map[string]any{"section_id": "user-guide/organisation-admins.md#how-to-invite-people"}),
			say("Invite them from the Invitations page."))
	}
	m := readInvites()
	e := newEnv(t, "owner", m, withTasks)
	_, evs, _ := e.send(TurnRequest{Message: "how do I invite someone?", Page: "/t/" + uuid.NewString() + "/members"})
	nexts := eventsOf(evs, EventNext)
	if len(nexts) != 1 {
		t.Fatalf("next: %+v", evs)
	}
	nw := nexts[0].Data.(*NextWidget)
	got := []string{}
	for _, n := range nw.Items {
		got = append(got, n.Kind+":"+n.ID+":"+n.Label)
	}
	if strings.Join(got, ",") != "task:invite_member:Invite someone,page:/t/"+e.p.TenantID.String()+"/invitations:Invitations" {
		t.Fatalf("next steps: %v", got)
	}
	if len(e.widgetsOf(WidgetNext)) != 1 {
		t.Fatal("the next steps were not stored")
	}

	// on the Invitations page, as a member: neither the task nor the page
	m2 := readInvites()
	e2 := newEnv(t, "member", m2, withTasks)
	_, evs, _ = e2.send(TurnRequest{Message: "how do I invite someone?", Page: "/t/" + e2.p.TenantID.String() + "/invitations"})
	if n := eventsOf(evs, EventNext); len(n) != 0 {
		t.Fatalf("offered: %+v", n[0].Data)
	}

	// after a confirmed invitation: the tasks the catalogue's next names
	m3 := scripted(callTool("invite_member", map[string]any{"email": "carol@acme.example", "tenant_role": "member",
		"app_roles": []any{}, "reason": "asked"}), say("Confirm on the card."))
	e3 := newEnv(t, "owner", m3, withTasks)
	e3.turn("invite carol@acme.example")
	acts := e3.store.actionList()
	res, err := e3.s.Confirm(context.Background(), ConfirmRequest{Principal: e3.p, ActionID: acts[0].ID, Dispatcher: e3.api})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Next) != 2 || res.Next[0].ID != "invite_member" || res.Next[1].Label != "Give access to an app" {
		t.Fatalf("next after confirming: %+v", res.Next)
	}
	if len(e3.widgetsOf(WidgetNext)) != 1 {
		t.Fatal("the next steps after confirming were not stored")
	}
	// no registry: nothing but pages
	m4 := readInvites()
	e4 := newEnv(t, "owner", m4)
	_, evs, _ = e4.send(TurnRequest{Message: "how do I invite someone?"})
	if n := eventsOf(evs, EventNext); len(n) != 1 || len(n[0].Data.(*NextWidget).Items) != 1 || n[0].Data.(*NextWidget).Items[0].Kind != "page" {
		t.Fatalf("without tasks: %+v", n)
	}
}

// TestCardFacts: the card says what the request does in labelled facts, names the button's verb and the page where
// the result is, all from the server.
func TestCardFacts(t *testing.T) {
	model := scripted(callTool("invite_member", map[string]any{"email": "carol@acme.example", "tenant_role": "admin",
		"app_roles": []any{map[string]any{"app": "notes", "role": "editor"}}, "reason": "asked"}), say("Confirm."))
	e := newEnv(t, "owner", model)
	e.turn("invite carol@acme.example as an admin with notes editor")
	acts := e.store.actionList()
	if len(acts) != 1 {
		t.Fatalf("proposals: %+v", acts)
	}
	c := cardOf(t, acts[0])
	var facts []string
	for _, f := range c.Facts {
		facts = append(facts, f.Label+"="+f.Value)
	}
	if strings.Join(facts, "|") != "Email address=carol@acme.example|Organisation role=Admin|App access=Notes · editor" {
		t.Fatalf("facts: %v", facts)
	}
	if c.Action != "Send invitation" || c.Page != "/t/"+e.p.TenantID.String()+"/invitations" || c.PageTitle != "Invitations" {
		t.Fatalf("card: %+v", c)
	}
	// a member is shown by name
	model2 := scripted(callTool("grant_app_role", map[string]any{"user_id": miaID.String(), "app": "notes", "role": "editor",
		"workspace_id": nil, "reason": "asked"}), say("ok"))
	e2 := newEnv(t, "owner", model2)
	e2.turn("give mia editor in notes")
	c2 := cardOf(t, e2.store.actionList()[0])
	if len(c2.Facts) == 0 || c2.Facts[0].Label != "Member" || c2.Facts[0].Value != "Mia Member (mia@acme.example)" || c2.Action != "Give access" {
		t.Fatalf("grant card: %+v", c2)
	}
}

// TestProviderFailureMayBeRetried: the error event says whether sending again may help.
func TestProviderFailureMayBeRetried(t *testing.T) {
	down := func(provider.Request) provider.Reply {
		return provider.Reply{Error: &provider.Error{Code: provider.CodeServer, Message: "down"}}
	}
	e := newEnv(t, "owner", scripted(down, down)) // the turn itself tries once more
	_, evs, _ := e.send(TurnRequest{Message: "hello"})
	errs := eventsOf(evs, EventError)
	if len(errs) != 1 || errs[0].Data.(map[string]any)["retry"] != true {
		t.Fatalf("errors: %+v", errs)
	}
}

// TestStructuredInputScript: the development script that the panel is built against (MATURA_ASSISTANT_FAKE_SCRIPT=
// internal/assistant/provider/fake/scripts/structured-input.json) follows the tools' schemas and draws, in order, a
// question with a source, a proposal after its answer, a question from the organisation's lists, next steps, and a
// handoff.
func TestStructuredInputScript(t *testing.T) {
	raw, err := os.ReadFile("provider/fake/scripts/structured-input.json")
	if err != nil {
		t.Fatal(err)
	}
	script, err := fake.ParseScript(raw)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, "owner", fake.FromScript(script))
	_, evs, err := e.send(TurnRequest{Message: "Invite someone"})
	if err != nil {
		t.Fatal(err)
	}
	w := askEvent(t, evs)
	if _, evs, err = e.answer(w.ID, [][]string{{"new.person@example.test"}, {"member"}}, nil); err != nil || len(eventsOf(evs, EventAction)) != 1 {
		t.Fatalf("after the answer: %v %+v", err, evs)
	}
	if _, evs, _ = e.send(TurnRequest{Message: "Give someone access to an app"}); len(askEvent(t, evs).Questions[1].Options) != 1 {
		t.Fatalf("the apps question: %+v", evs)
	}
	if _, evs, _ = e.send(TurnRequest{Message: "How do invitations work?"}); len(eventsOf(evs, EventNext)) != 1 {
		t.Fatalf("no next steps: %+v", evs)
	}
	if _, evs, _ = e.send(TurnRequest{Message: "Set up single sign-on"}); len(eventsOf(evs, EventHandoff)) != 1 {
		t.Fatalf("no handoff: %+v", evs)
	}
}
