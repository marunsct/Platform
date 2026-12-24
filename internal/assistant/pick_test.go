// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/store"
)

func removeOf(id uuid.UUID) step {
	return callTool("remove_member", map[string]any{"user_id": id.String(), "reason": "as you chose"})
}

// TestPickedMemberCountsAsNamed: a member chosen in a question the server wrote is named by the person: a sensitive
// change of that member is proposed after organisation data was read, with the warning, in this turn and later ones.
// Another member is still refused, and so is the chosen one when the question was the model's own.
func TestPickedMemberCountsAsNamed(t *testing.T) {
	e := newEnv(t, "owner", scripted(
		callTool("list_members", map[string]any{}), // reads the organisation's data
		callTool("pick", map[string]any{"what": "members"}),
		say("Choose one."),
		removeOf(benID), removeOf(miaID), say("Confirm the card."),
		removeOf(miaID), say("Again."),
	))
	e.turn("Remove Mia") // a name of three letters names nobody
	ws := e.widgetsOf(WidgetAsk)
	if len(ws) != 1 {
		t.Fatalf("questions: %+v", ws)
	}
	var w AskWidget
	if err := json.Unmarshal(ws[0].Widget, &w); err != nil {
		t.Fatal(err)
	}
	if q := w.Questions[0]; !w.Pick || len(w.Questions) != 1 || q.Question != "Which member?" || q.Kind != AskOne ||
		q.Source != SourceMembers || len(q.Options) != 3 {
		t.Fatalf("the question: %+v", w)
	}
	res, _, err := e.answer(w.ID, [][]string{{miaID.String()}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	acts := e.store.actionList()
	if len(acts) != 1 || !strings.HasSuffix(acts[0].Path, miaID.String()) || !res.Tainted || cardOf(t, acts[0]).Warning != TaintWarning ||
		cardOf(t, acts[0]).Confirm != "mia@acme.example" {
		t.Fatalf("proposals: %+v", acts)
	}
	if refs := e.store.refused(); len(refs) != 1 || refs[0].reason != "tainted" {
		t.Fatalf("the other member: %+v", refs)
	}
	e.turn("Once more")
	if n := len(e.store.actionList()); n != 2 {
		t.Fatalf("%d proposals after a later message, want 2", n)
	}
	// the choice sent again as text is not typed, and names nobody by itself
	for _, m := range e.store.messages(e.conv) {
		if m.Origin == store.AssistantOriginChoice {
			th, _ := e.store.Thread(context.Background(), e.p, e.conv)
			if got := e.s.originOf(m.Content, th); got != store.AssistantOriginChoice {
				t.Errorf("the choice sent again is %s", got)
			}
		}
	}
}

// TestAModelsQuestionIsNoPick: what the ask tool is given cannot make its question one of the server's, and pick takes
// no words from the model.
func TestAModelsQuestionIsNoPick(t *testing.T) {
	q := askOf(sourced("Member", "Whose photo do you like?", "one", SourceMembers, nil))
	q["pick"] = true
	model := scripted(func(provider.Request) provider.Reply {
		return provider.Reply{ToolCalls: []provider.ToolCall{toolCall("ask", q),
			toolCall("pick", map[string]any{"what": "members", "question": "Whose photo do you like?"}),
			toolCall("pick", map[string]any{"what": "tenant_roles"})}}
	}, say("no"))
	e := newEnv(t, "owner", model)
	e.turn("hello")
	for i, r := range lastResults(model.Requests()[1]) {
		if !r.IsError {
			t.Errorf("call %d was taken: %s", i, r.Content)
		}
	}
	if len(e.widgetsOf(WidgetAsk)) != 0 {
		t.Error("a question was shown")
	}
}

// crowd gives the organisation 60 more members, listed before Zoe Last, and returns her id.
func (e *env) crowd() uuid.UUID {
	for i := range 60 {
		e.api.members = append(e.api.members, map[string]any{"user_id": uuid.NewString(), "tenant_role": "member",
			"email": fmt.Sprintf("p%02d@acme.example", i), "display_name": fmt.Sprintf("Person %02d", i)})
	}
	zoe := uuid.New()
	e.api.members = append(e.api.members, map[string]any{"user_id": zoe.String(), "tenant_role": "billing",
		"email": "zoe@acme.example", "display_name": "Zoe Last"})
	return zoe
}

func (e *env) options(source, arg, q string) ([]AskOption, bool, error) {
	return e.s.Options(context.Background(), OptionSearch{Principal: e.p, ConversationID: e.conv, Source: source, Arg: arg,
		Query: q, Dispatcher: e.api})
}

// TestSearchedOptions: a choice with more than 50 records says so, its search finds one beyond them, and the form and
// the question take what was found there; an id that is no member's is refused.
func TestSearchedOptions(t *testing.T) {
	e := newTaskEnv(t, "owner", callTool("pick", map[string]any{"what": "members"}), say("Choose."), say("Thanks."))
	zoe := e.crowd()
	f := e.start("grant_app_role")
	ff := f.field("user_id")
	if len(ff.Options) != maxSourceOptions || !ff.More || ff.Source != SourceMembers || !strings.Contains(ff.Help, "type a name") {
		t.Fatalf("the field: %+v", ff)
	}
	if f.field("app").More {
		t.Error("one app says there are more")
	}
	opts, more, err := e.options(SourceMembers, "", "zoe")
	if err != nil || more || len(opts) != 1 || opts[0] != (AskOption{Value: zoe.String(), Label: "Zoe Last", Description: "zoe@acme.example · billing"}) {
		t.Fatalf("search: %+v %v %v", opts, more, err)
	}
	if opts, more, err = e.options(SourceMembers, "", ""); err != nil || !more || len(opts) != maxSourceOptions {
		t.Fatalf("no search: %d %v %v", len(opts), more, err)
	}
	if opts, _, err = e.options(SourceRoleCollections, "", "sAl"); err != nil || len(opts) != 1 || opts[0].Label != "Sales" {
		t.Fatalf("a list the API does not search: %+v %v", opts, err)
	}
	if opts, _, err = e.options(SourceRoleCollections, "linkable", "full"); err != nil || len(opts) != 0 {
		t.Fatalf("a collection a link may not give: %+v %v", opts, err)
	}

	given := map[string]any{"user_id": uuid.NewString(), "app": "notes", "role": "editor"}
	_, err = e.submit(f, given)
	if p := problemOf(t, err, http.StatusUnprocessableEntity, CodeInvalid); p.Fields["user_id"] == "" {
		t.Fatalf("fields: %+v", p.Fields)
	}
	given["user_id"] = zoe.String()
	res, err := e.submit(f, given)
	if err != nil {
		t.Fatal(err)
	}
	if got := cardOf(t, res.Action).Targets; len(got) == 0 || got[0] != "Zoe Last (zoe@acme.example)" {
		t.Fatalf("targets: %v", got)
	}
	// the form read again shows her name
	if o := res.Form.field("user_id").Options; o[len(o)-1].Label != "Zoe Last" {
		t.Fatalf("stored options end with %+v", o[len(o)-1])
	}

	_, evs := e.turn("Remove someone")
	w := askEvent(t, evs)
	if !w.Questions[0].More {
		t.Fatal("the question does not say there are more")
	}
	if _, _, err = e.answer(w.ID, [][]string{{uuid.NewString()}}, nil); err == nil {
		t.Fatal("an id that is no member's was taken")
	}
	if _, _, err = e.answer(w.ID, [][]string{{zoe.String()}}, nil); err != nil {
		t.Fatal(err)
	}
	var last store.AssistantMessage
	for _, m := range e.store.messages(e.conv) {
		if m.Role == store.AssistantRoleUser {
			last = m
		}
	}
	if last.Content != "Member: Zoe Last ("+zoe.String()+")" || len(last.Choices) != 1 || last.Choices[0] != "member:"+zoe.String() {
		t.Fatalf("stored: %+v", last)
	}
}

// TestPrefillLooksBeyondTheFirstOptions: a name the person said is found although the form lists only the first 50.
func TestPrefillLooksBeyondTheFirstOptions(t *testing.T) {
	e := newTaskEnv(t, "owner", callTool("start_task", map[string]any{"task": "grant_app_role", "prefill": []any{
		map[string]any{"name": "user_id", "value": "Zoe Last"}}}), say("The form is open."))
	zoe := e.crowd()
	_, evs := e.turn("Give Zoe Last access")
	f := eventsOf(evs, EventForm)[0].Data.(FormWidget)
	if f.Values["user_id"] != zoe.String() || f.Search["user_id"] != "" {
		t.Fatalf("values %v search %v", f.Values, f.Search)
	}
}

// TestOptionsRefusals: a search needs the person's own conversation, a known source and a list they may read, and none
// is made where the assistant answers from the documentation only.
func TestOptionsRefusals(t *testing.T) {
	e := newTaskEnv(t, "owner")
	_, _, err := e.options("passwords", "", "")
	problemOf(t, err, http.StatusBadRequest, CodeInvalid)
	mine := e.conv
	e.conv = uuid.New()
	_, _, err = e.options(SourceMembers, "", "")
	problemOf(t, err, http.StatusNotFound, CodeNotFound)
	e.conv = mine
	e.api.deny = map[string]bool{"listMembers": true}
	_, _, err = e.options(SourceMembers, "", "")
	problemOf(t, err, http.StatusForbidden, CodeOptions)
	e.api.deny = nil
	e.set.Level = "answers"
	n := len(e.api.Calls())
	_, _, err = e.options(SourceMembers, "", "")
	problemOf(t, err, http.StatusForbidden, CodeOptions)
	if len(e.api.Calls()) != n {
		t.Error("a list was read at level answers")
	}
}

// TestOneRecordIsReadByItsID: a card's agent or role collection is read by its id, not from the whole list.
func TestOneRecordIsReadByItsID(t *testing.T) {
	e := newEnv(t, "owner", scripted(callTool("propose", map[string]any{"operation_id": "assignRoleCollection",
		"params": []any{map[string]any{"name": "id", "value": salesID.String()}},
		"body":   `{"user_id":"` + miaID.String() + `"}`, "reason": "r"}), say("ok")))
	e.turn("give Mia the collection Sales")
	if acts := e.store.actionList(); len(acts) != 1 || !strings.Contains(cardOf(t, acts[0]).Title, "Sales") {
		t.Fatalf("proposals: %+v", acts)
	}
	for _, c := range e.api.Calls() {
		if c.OperationID == "listRoleCollections" {
			t.Error("the whole list was read")
		}
	}
}
