// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/redact"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// The turn protocol's second version (docs/review/2026-11-30-assistant-ux.md §5): widgets, which the server stores
// with an answer so that a conversation opened again shows them (§5.1); questions whose options the server loads from
// the organisation's data, answered by value (§5.2); next steps written by the server only (§5.4); and the steps an
// answer took.

// Widget types (store.AssistantRoleWidget messages; the "type" of their JSON).
const (
	WidgetAsk     = "ask"
	WidgetHandoff = "handoff"
	WidgetNext    = "next"
	// WidgetForm is a task form (work package S2).
	WidgetForm = "form"
)

// More problem codes.
const (
	CodeAnswered = "question-answered" // 409: the question was answered already, or a newer one was asked
	CodeWaiting  = "action-waiting"    // 409: Propose it again on a proposal that still waits
)

// addWidget sends a widget to the portal now and keeps it to be stored after the answer. Its id is the stored
// message's, so that the portal can answer it (an ask) and recognise it when the conversation is read again. extra
// goes into the event only.
func (ts *turnState) addWidget(event string, w map[string]any, extra map[string]any) uuid.UUID {
	id := ids.New()
	w["id"], w["type"] = id, event
	raw, err := json.Marshal(w)
	if err != nil {
		ts.s.log.Warn("assistant: a widget could not be encoded", "type", event, "err", err)
		return uuid.Nil
	}
	ts.widgets = append(ts.widgets, store.NewAssistantMessage{Role: store.AssistantRoleWidget, ID: id, Widget: raw})
	ev := make(map[string]any, len(w)+len(extra))
	for k, v := range w {
		ev[k] = v
	}
	for k, v := range extra {
		ev[k] = v
	}
	ts.emit(Event{event, ev})
	return id
}

// --- steps --------------------------------------------------------------------------------------------------------

// step keeps what a tool event says, so that the answer is stored with the steps it took.
func (ts *turnState) step(ev Event) {
	if ev.Type != EventTool {
		return
	}
	d, ok := ev.Data.(map[string]string)
	if !ok || d["label"] == "" {
		return
	}
	label := clip(d["label"], 200)
	if d["state"] == "done" {
		for i := len(ts.steps) - 1; i >= 0; i-- {
			if ts.steps[i].Label == label && ts.steps[i].State == "running" {
				ts.steps[i].State = "done"
				return
			}
		}
	}
	if len(ts.steps) < 50 {
		ts.steps = append(ts.steps, store.AssistantStep{Label: label, State: d["state"]})
	}
}

// finalSteps are the steps as stored: one still running when the turn ended did not finish.
func (ts *turnState) finalSteps() []store.AssistantStep {
	out := slices.Clone(ts.steps)
	for i := range out {
		if out[i].State != "done" {
			out[i].State = "failed"
		}
	}
	return out
}

// --- ask ----------------------------------------------------------------------------------------------------------

// Kinds of question.
const (
	AskOne  = "one"
	AskMany = "many"
	AskText = "text"
)

// Sources of options: the organisation's data, which the server reads as the person.
const (
	SourceMembers     = "members"
	SourceApps        = "apps"
	SourceAppRoles    = "app_roles"
	SourceWorkspaces  = "workspaces"
	SourceTenantRoles = "tenant_roles" // the fixed organisation roles: written by Matura, not by the organisation
	// SourceRoleCollections are the organisation's role collections; with the argument linkable only those a sign-up
	// link may give (none of their roles gives full access to an app).
	SourceRoleCollections = "role_collections"
)

var askSources = []string{SourceMembers, SourceApps, SourceAppRoles, SourceWorkspaces, SourceTenantRoles, SourceRoleCollections}

const (
	maxQuestions     = 3
	maxModelOptions  = 12
	maxSourceOptions = 50
	maxHeader        = 16
	maxTextAnswer    = 1000
)

// AskOption is one option of a question: the value the answer names (an id for options the server loaded) and what
// the person is shown.
type AskOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskQuestion is one question of an ask, as the portal draws it. Header and Question are the model's words; the
// options are the model's, or with Source the organisation's records as the server read them.
type AskQuestion struct {
	Header   string      `json:"header"`
	Question string      `json:"question"`
	Kind     string      `json:"kind"`
	Options  []AskOption `json:"options"`
	Source   string      `json:"source,omitempty"`
	Format   string      `json:"format,omitempty"` // text or email, for a text question
}

// AskWidget is a stored question: one to three of them, answered together.
type AskWidget struct {
	Type      string        `json:"type"`
	ID        uuid.UUID     `json:"id"`
	Questions []AskQuestion `json:"questions"`
}

func objSchema(props map[string]any) map[string]any {
	var out map[string]any
	_ = json.Unmarshal(obj(props), &out)
	return out
}

func nullable(s map[string]any) map[string]any {
	s["type"] = []string{s["type"].(string), "null"}
	return s
}

// askSchema is the ask tool's input: strict, every property required, the optional ones nullable. Strict tool use
// has no word for "at most three questions": ask checks it.
var askSchema = obj(map[string]any{"questions": map[string]any{"type": "array", "minItems": 1,
	"description": "one to three questions, answered together",
	"items": objSchema(map[string]any{
		"header":   str("a label of at most 16 characters, shown with the answer: Role, Member, App"),
		"question": str("the question, at most 300 characters"),
		"kind":     enumOf("one: choose one option; many: choose several; text: type a short answer", AskOne, AskMany, AskText),
		"options": nullable(map[string]any{"type": "array", "description": "at most 12 options; null with a source or for kind text",
			"items": objSchema(map[string]any{"label": str("the option"), "description": nullableStr("a short explanation, or null")})}),
		"source": map[string]any{"type": []string{"string", "null"}, "enum": []any{SourceMembers, SourceApps, SourceAppRoles,
			SourceWorkspaces, SourceTenantRoles, SourceRoleCollections, nil},
			"description": "where the server loads the options from instead of options: the organisation's members, its apps, an app's roles, its workspaces, the organisation roles, or its role collections; null for your own options"},
		"source_arg": nullableStr("for app_roles: the app's slug; null otherwise"),
		"format":     map[string]any{"type": []string{"string", "null"}, "enum": []any{"text", "email", nil}, "description": "for kind text: text or email; null otherwise"},
	})}})

const askDescription = "Ask the person one to three questions, answered by choosing or typing. When the answer is a member, an app, an app's role, a workspace, an organisation role or a role collection, give a source instead of options: the server lists them from the organisation's data, the person picks one, and you get its id. End your turn after asking."

func (ts *turnState) ask(in json.RawMessage) outcome {
	var a struct {
		Questions []struct {
			Header   string `json:"header"`
			Question string `json:"question"`
			Kind     string `json:"kind"`
			Options  []struct {
				Label       string  `json:"label"`
				Description *string `json:"description"`
			} `json:"options"`
			Source    *string `json:"source"`
			SourceArg *string `json:"source_arg"`
			Format    *string `json:"format"`
		} `json:"questions"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("ask needs questions: [{header, question, kind, options, source, source_arg, format}]")
	}
	if len(a.Questions) == 0 || len(a.Questions) > maxQuestions {
		return failf("ask takes one to %d questions", maxQuestions)
	}
	qs := make([]AskQuestion, 0, len(a.Questions))
	var shown []string
	for i, q := range a.Questions {
		out := AskQuestion{Header: clip(oneLine(redact.Text(q.Header)), maxHeader), Question: clip(redact.Text(q.Question), 300),
			Kind: q.Kind}
		if out.Header == "" {
			out.Header = fmt.Sprintf("Question %d", i+1)
		}
		if strings.TrimSpace(out.Question) == "" {
			return failf("question %d has no text", i+1)
		}
		source := ""
		if q.Source != nil {
			source = *q.Source
		}
		switch {
		case q.Kind == AskText:
			if len(q.Options) > 0 || source != "" {
				return failf("question %d: a text question has no options and no source", i+1)
			}
			out.Format = "text"
			if q.Format != nil && *q.Format == "email" {
				out.Format = "email"
			}
			shown = append(shown, "a text field")
		case q.Kind != AskOne && q.Kind != AskMany:
			return failf("question %d: kind is one, many or text", i+1)
		case source != "":
			if len(q.Options) > 0 {
				return failf("question %d: give options or a source, not both", i+1)
			}
			arg := ""
			if q.SourceArg != nil {
				arg = strings.TrimSpace(*q.SourceArg)
			}
			opts, more, err := ts.sourceOptions(source, arg)
			if err != nil {
				return failf("question %d: %v", i+1, err)
			}
			if len(opts) == 0 {
				return failf("question %d: there is nothing to choose from (%s is empty)", i+1, source)
			}
			out.Options, out.Source = opts, source
			note := fmt.Sprintf("%d %s to choose from (the answer gives you the chosen one's value)", len(opts), strings.ReplaceAll(source, "_", " "))
			if more {
				note += fmt.Sprintf("; there are more than these %d, so if the one the person means is not among them, "+
					"ask for its name as a text question", len(opts))
			}
			shown = append(shown, note)
		default:
			seen := map[string]bool{}
			for _, o := range q.Options {
				label := clip(oneLine(redact.Text(o.Label)), 120)
				if label == "" || seen[sameText(label)] || len(out.Options) == maxModelOptions {
					continue
				}
				seen[sameText(label)] = true
				opt := AskOption{Value: label, Label: label}
				if o.Description != nil {
					opt.Description = clip(oneLine(redact.Text(*o.Description)), 200)
				}
				out.Options = append(out.Options, opt)
			}
			if len(out.Options) == 0 {
				return failf("question %d: give options, or a source, or make it a text question", i+1)
			}
			shown = append(shown, fmt.Sprintf("%d options", len(out.Options)))
		}
		qs = append(qs, out)
	}
	// every label is kept with the answer, so that an older portal's click on one is recognised as not typed (F7)
	var legacy []string
	for i, q := range qs {
		for _, o := range q.Options {
			ts.asked = append(ts.asked, o.Label)
			if i == 0 {
				legacy = append(legacy, o.Label)
			}
		}
	}
	ts.addWidget(WidgetAsk, map[string]any{"questions": qs},
		map[string]any{"question": qs[0].Question, "choices": nonNil(legacy)})
	return outcome{content: map[string]any{"status": "the question is shown to the person; end your turn and wait for their answer",
		"shown": shown}, summary: fmt.Sprintf("asked %d questions", len(qs))}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// sourceOptions reads a source's options through the dispatcher, as the person: what they may not read fails the
// question. The options go to the person's screen, not to the model. more says that the source holds more than the
// options given (at most maxSourceOptions), so that whoever offers them can say so.
func (ts *turnState) sourceOptions(source, arg string) (out []AskOption, more bool, err error) {
	if !slices.Contains(askSources, source) {
		return nil, false, fmt.Errorf("there is no source %q", source)
	}
	if source == SourceTenantRoles {
		return ts.s.tenantRoles(), false, nil
	}
	if levelRank(ts.level) < levelRead {
		return nil, false, fmt.Errorf("on this installation you cannot read the organisation's data; ask with your own options or a text question")
	}
	add := func(value, label, desc string) {
		label = clip(oneLine(redact.Text(label)), 120)
		if value == "" || label == "" {
			return
		}
		if len(out) == maxSourceOptions {
			more = true
			return
		}
		out = append(out, AskOption{Value: value, Label: label, Description: clip(oneLine(redact.Text(desc)), 200)})
	}
	var items []map[string]any
	var rest bool // the list itself has more than the page read
	switch source {
	case SourceMembers:
		items, rest, err = ts.list("listMembers", nil)
		if err != nil {
			return nil, false, err
		}
		for _, m := range items {
			name, email, role := field(m, "display_name"), field(m, "email"), field(m, "tenant_role")
			desc := strings.Trim(email+" · "+role, " ·")
			if name == "" {
				name, desc = email, role
			}
			add(field(m, "user_id"), name, desc)
		}
	case SourceWorkspaces:
		items, rest, err = ts.list("listWorkspaces", nil)
		if err != nil {
			return nil, false, err
		}
		for _, w := range items {
			add(field(w, "id"), field(w, "name"), "")
		}
	case SourceApps:
		items, rest, err = ts.list("listTenantApps", nil)
		if err != nil {
			return nil, false, err
		}
		names := map[string]string{}
		if all, _, err := ts.list("listApps", nil); err == nil {
			for _, a := range all {
				names[field(a, "slug")] = field(a, "name")
			}
		}
		for _, a := range items {
			if field(a, "status") != "enabled" {
				continue
			}
			slug := field(a, "app")
			label := names[slug]
			if label == "" {
				label = slug
			}
			add(slug, label, "")
		}
	case SourceAppRoles:
		if arg == "" {
			return nil, false, fmt.Errorf("app_roles needs the app's slug in source_arg")
		}
		items, rest, err = ts.list("listAppRoles", []pair{{"slug", arg}})
		if err != nil {
			return nil, false, err
		}
		for _, r := range items {
			add(field(r, "name"), field(r, "name"), field(r, "description"))
		}
	case SourceRoleCollections:
		if arg != "" && arg != "linkable" {
			return nil, false, fmt.Errorf("role_collections takes no source_arg, or linkable")
		}
		items, rest, err = ts.list("listRoleCollections", nil)
		if err != nil {
			return nil, false, err
		}
		for _, c := range items {
			parts, _ := c["items"].([]any)
			full := slices.ContainsFunc(parts, func(x any) bool { m, _ := x.(map[string]any); return m["full_access"] == true })
			if arg == "linkable" && full {
				continue // a sign-up link may not give an app's owner role or a role holding *
			}
			desc := field(c, "description")
			if desc == "" {
				desc = fmt.Sprintf("%d roles", len(parts))
			}
			add(field(c, "id"), field(c, "name"), desc)
		}
	}
	return out, more || rest, nil
}

// list reads the first page of a list operation as the person (a page of maxSourceOptions and one more, for a list
// that pages) and returns its items and whether the list has more; anything but 200 is an error for the model.
func (ts *turnState) list(op string, params []pair) ([]map[string]any, bool, error) {
	e, err := ts.entry(op)
	if err != nil {
		return nil, false, err
	}
	path, q, err := ts.buildCall(e, params)
	if err != nil {
		return nil, false, err
	}
	q = pageQuery(e, q, maxSourceOptions+1, "")
	ts.emit(Event{EventTool, map[string]string{"name": "ask", "operation_id": e.ID, "state": "running", "label": e.Summary}})
	resp, err := ts.d.Do(ts.ctx, Call{OperationID: e.ID, Method: http.MethodGet, Path: path, Query: q, ConversationID: ts.conv})
	if err != nil {
		return nil, false, fmt.Errorf("the list could not be read")
	}
	if resp.Status != http.StatusOK {
		return nil, false, fmt.Errorf("the person may not read this list (%s answered %d); do not ask about it", e.ID, resp.Status)
	}
	var list struct {
		Items      []map[string]any `json:"items"`
		NextCursor string           `json:"next_cursor"`
	}
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return nil, false, fmt.Errorf("the list could not be read")
	}
	ts.emit(Event{EventTool, map[string]string{"name": "ask", "operation_id": e.ID, "state": "done", "label": e.Summary}})
	return list.Items, list.NextCursor != "", nil
}

// pageQuery adds the list convention's limit and cursor to the query of an operation that pages (api/openapi.yaml
// declares limit for it); any other operation answers its whole list and gets the query as it was.
func pageQuery(e *catalogue.Entry, q url.Values, limit int, cursor string) url.Values {
	if !slices.ContainsFunc(e.Describe().Parameters, func(p catalogue.Parameter) bool { return p.In == "query" && p.Name == "limit" }) {
		return q
	}
	out := url.Values{}
	for k, v := range q {
		out[k] = v
	}
	out.Set("limit", strconv.Itoa(limit))
	if cursor != "" {
		out.Set("cursor", cursor)
	}
	return out
}

// tenantRoles are the organisation roles an invitation can give, from the API's own schema, in Matura's words.
func (s *Service) tenantRoles() []AskOption {
	about := map[string]string{
		"member":  "Uses the organisation's apps.",
		"admin":   "Manages members, apps and workspaces.",
		"billing": "Sees the plan and the bills.",
		"owner":   "Everything, including deleting the organisation.",
	}
	roles := []string{"member", "admin", "billing", "owner"}
	if e, ok := s.o.Catalogue.Get("createInvitation"); ok {
		if enum := e.BodyEnum("tenant_role"); len(enum) > 0 {
			roles = enum
		}
	}
	out := make([]AskOption, 0, len(roles))
	for _, r := range roles {
		label := r
		if r != "" {
			label = strings.ToUpper(r[:1]) + r[1:]
		}
		out = append(out, AskOption{Value: r, Label: label, Description: about[r]})
	}
	return out
}

// Answer is the person's answer to the conversation's latest question (§5.2): for each of its questions, in order,
// the values of the options chosen (for a text question, what was typed, as one value), and Other, what the person
// typed instead of choosing, or nil.
type Answer struct {
	AskID  uuid.UUID  `json:"ask_id"`
	Values [][]string `json:"values"`
	Other  *string    `json:"other"`
}

// answerOf checks an answer against the question the server stored and writes the person's messages from it: what
// was chosen, in the options' own words, as a choice (not the person's words: the model or the organisation wrote
// them), and what was typed as typed. An option from the organisation's data taints the turn.
func (s *Service) answerOf(th store.AssistantThread, a Answer) (input, error) {
	var w AskWidget
	seq := -1
	for _, m := range th.Messages {
		if m.ID == a.AskID && m.Role == store.AssistantRoleWidget {
			if json.Unmarshal(m.Widget, &w) == nil && w.Type == WidgetAsk {
				seq = m.Seq
			}
			break
		}
	}
	if seq < 0 {
		return input{}, problem(http.StatusNotFound, CodeNotFound, "no such question in this conversation")
	}
	for _, m := range th.Messages {
		if m.Seq > seq && (m.Role == store.AssistantRoleUser || m.Role == store.AssistantRoleWidget && widgetType(m) == WidgetAsk) {
			return input{}, problem(http.StatusConflict, CodeAnswered, "this question was answered already, or a newer one was asked")
		}
	}
	invalid := func(format string, args ...any) (input, error) {
		return input{}, problem(http.StatusUnprocessableEntity, CodeInvalid, fmt.Sprintf(format, args...))
	}
	if len(a.Values) != len(w.Questions) {
		return invalid("answer each of the %d questions: one list of values for each", len(w.Questions))
	}
	other := ""
	if a.Other != nil {
		other = strings.TrimSpace(*a.Other)
	}
	// chosen and typed are stored apart; sent is what the model is sent, with each typed answer under its header.
	// The header is the model's own word, so it is never stored as typed.
	var chosen, typed, sent []string
	taint := false
	for i, q := range w.Questions {
		vals := a.Values[i]
		if q.Kind == AskText {
			if len(vals) > 1 {
				return invalid("%s: a text question takes one answer", q.Header)
			}
			if len(vals) == 0 || strings.TrimSpace(vals[0]) == "" {
				continue
			}
			v := strings.TrimSpace(vals[0])
			if utf8.RuneCountInString(v) > maxTextAnswer {
				return invalid("%s: the answer is too long", q.Header)
			}
			if q.Format == "email" {
				if addr, err := mail.ParseAddress(v); err != nil || addr.Address != v {
					return invalid("%s: %q is not an email address", q.Header, v)
				}
			}
			chosen = append(chosen, q.Header+": typed below")
			typed = append(typed, v)
			sent = append(sent, q.Header+": "+v)
			continue
		}
		if q.Kind == AskOne && len(vals) > 1 {
			return invalid("%s: choose one", q.Header)
		}
		var labels []string
		seen := map[string]bool{}
		for _, v := range vals {
			i := slices.IndexFunc(q.Options, func(o AskOption) bool { return o.Value == v })
			if i < 0 {
				return invalid("%s: %q is not one of the options", q.Header, clip(v, 80))
			}
			if seen[v] {
				return invalid("%s: %q is chosen twice", q.Header, clip(v, 80))
			}
			seen[v] = true
			labels = append(labels, optionText(q.Options[i]))
			if q.Source != "" && q.Source != SourceTenantRoles {
				taint = true
			}
		}
		if len(labels) > 0 {
			chosen = append(chosen, q.Header+": "+strings.Join(labels, ", "))
			sent = append(sent, chosen[len(chosen)-1])
		}
	}
	if other != "" {
		typed = append(typed, other)
		sent = append(sent, other)
	}
	if len(chosen)+len(typed) == 0 {
		return invalid("the answer is empty")
	}
	in := input{typed: strings.Join(typed, "\n"), taint: taint}
	if utf8.RuneCountInString(in.typed) > s.limits.MaxMessageChars {
		return invalid("the answer is too long")
	}
	if err := secretProblem(in.typed); err != nil {
		return input{}, err
	}
	if len(chosen) > 0 {
		c := strings.Join(chosen, "\n")
		in.msgs = append(in.msgs, store.NewAssistantMessage{Role: store.AssistantRoleUser, Content: c, Origin: store.AssistantOriginChoice})
	}
	if in.typed != "" {
		in.msgs = append(in.msgs, store.NewAssistantMessage{Role: store.AssistantRoleUser, Content: in.typed, Origin: store.AssistantOriginTyped})
	}
	in.text = strings.Join(sent, "\n")
	return in, nil
}

// optionText is how a chosen option is written into the person's message: its label, and its value where that
// differs, so that the model is told exactly which record was meant ("Member: Mia (0190…)").
func optionText(o AskOption) string {
	if sameText(o.Value) == sameText(o.Label) {
		return o.Label
	}
	return o.Label + " (" + o.Value + ")"
}

// widgetType is a stored widget's type.
func widgetType(m store.AssistantMessage) string {
	var w struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(m.Widget, &w)
	return w.Type
}

// --- next steps ---------------------------------------------------------------------------------------------------

// NextStep is one thing the person is offered next: a task's form (kind task, id the task's) or a portal page (kind
// page, id its path with the organisation filled in). Its label is the task's title or the page's; nothing in it is
// the model's.
type NextStep struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Label string `json:"label"`
}

// NextWidget is the stored next steps of an answer or a confirmation, at most three.
type NextWidget struct {
	Type  string     `json:"type"`
	ID    uuid.UUID  `json:"id"`
	Items []NextStep `json:"items"`
}

const maxNext = 3

func newNext(items []NextStep) NextWidget {
	return NextWidget{Type: WidgetNext, ID: ids.New(), Items: items}
}

func (w NextWidget) message() store.NewAssistantMessage {
	raw, _ := json.Marshal(w)
	return store.NewAssistantMessage{Role: store.AssistantRoleWidget, ID: w.ID, Widget: raw}
}

// TaskRef is what the server knows of a task outside its form: its id and title, the operation its form proposes,
// who is offered it, and the tasks offered after it is done. The task registry (internal/assistant/tasks.yaml, work
// package S2) fills Options.Tasks; without it no task is offered.
type TaskRef struct {
	ID        string
	Title     string
	Operation string
	Roles     []string
	Next      []string
}

// offered says whether the person may be offered task t here: the installation lets the assistant propose, and the
// task is for their role. The API decides in the end.
func (s *Service) offered(t TaskRef, p Principal, lvl string) bool {
	return levelRank(lvl) >= levelAll && p.TenantRole != "" && slices.Contains(t.Roles, p.TenantRole)
}

// nextAfterAnswer: tasks whose operation's documentation the answer cited, then the organisation's pages that the
// cited sections are about, never the page the person is on; at most three.
func (s *Service) nextAfterAnswer(p Principal, lvl, page string, cites []Citation) []NextStep {
	if len(cites) == 0 {
		return nil
	}
	cited := map[string]bool{}
	for _, c := range cites {
		cited[c.Path] = true
	}
	var out []NextStep
	addOnce := func(n NextStep) {
		if len(out) < maxNext && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	for _, t := range s.o.Tasks {
		if e, ok := s.o.Catalogue.Get(t.Operation); ok && cited[e.Doc] && s.offered(t, p, lvl) {
			addOnce(NextStep{Kind: "task", ID: t.ID, Label: t.Title})
		}
	}
	here := strings.TrimSuffix(strings.ReplaceAll(page, p.TenantID.String(), "$tid"), "/")
	for _, sc := range s.screens.Screens {
		if !cited[sc.Doc] || sc.Area != "organisation" || sc.Path == here || strings.Contains(strings.TrimPrefix(sc.Path, "/t/$tid"), "$") {
			continue
		}
		addOnce(NextStep{Kind: "page", ID: strings.ReplaceAll(sc.Path, "$tid", p.TenantID.String()), Label: sc.Title})
	}
	return out
}

// nextAfterConfirm: after a change is done, the tasks that follow it: those its form's task names (S2), or else the
// tasks for the operations its catalogue entry's next names.
func (s *Service) nextAfterConfirm(p Principal, lvl string, e *catalogue.Entry, fromTask string) []NextStep {
	var ids []string
	if i := slices.IndexFunc(s.o.Tasks, func(t TaskRef) bool { return t.ID == fromTask }); fromTask != "" && i >= 0 {
		ids = s.o.Tasks[i].Next
	} else if e != nil {
		for _, op := range e.Next {
			for _, t := range s.o.Tasks {
				if t.Operation == op {
					ids = append(ids, t.ID)
					break
				}
			}
		}
	}
	var out []NextStep
	for _, id := range ids {
		i := slices.IndexFunc(s.o.Tasks, func(t TaskRef) bool { return t.ID == id })
		if i < 0 || !s.offered(s.o.Tasks[i], p, lvl) || len(out) == maxNext {
			continue
		}
		n := NextStep{Kind: "task", ID: id, Label: s.o.Tasks[i].Title}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// --- handoff ------------------------------------------------------------------------------------------------------

// Why a handoff: the page is where it is done because it needs a secret typed in (secret), only an operator may do it
// (operator), the installation's level does not let the assistant propose it (level), or the catalogue keeps it on
// the page (class).
const (
	WhySecret   = "secret"
	WhyOperator = "operator"
	WhyLevel    = "level"
	WhyClass    = "class"
)

// prefillPages are the pages that take a handoff's fields from the link (work package U2); elsewhere the portal
// shows each value with a copy button.
var prefillPages = []string{"/t/$tid/invitations", "/t/$tid/sso"}

// handoffWhy says why an operation (or nil: just a page) is done on its page rather than proposed.
func (ts *turnState) handoffWhy(e *catalogue.Entry, area string) string {
	switch {
	case area == "installation" || e != nil && strings.HasPrefix(e.Path, "/admin/"):
		return WhyOperator
	case e != nil && e.ClassFor(nil).Proposable() && levelRank(ts.level) < levelAll:
		return WhyLevel
	case e == nil && levelRank(ts.level) < levelAll:
		return WhyLevel
	case e != nil && (slices.ContainsFunc(e.BodyFields(), catalogue.NameLooksSecret) ||
		!e.ClassFor(nil).Proposable() && strings.Contains(strings.ToLower(e.Note), "secret")):
		return WhySecret
	}
	return WhyClass
}
