// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
	"github.com/marunsct/Platform/internal/assistant/redact"
	"github.com/marunsct/Platform/internal/store"
)

// Proposals (§5.3, §6): a change is validated against the API's schema, classified by the catalogue, checked
// against the turn's taint, written up as a card by the server from the exact call, and stored. Nothing runs until
// the person confirms the card.

// TaintWarning is the line a card shows when its proposal came in a tainted turn.
const TaintWarning = "This suggestion came after reading content from your organisation's data. Check that it is what you asked for."

// Card is what the person is shown for a proposal. Every fact on it comes from the stored call and the API, never
// from the model; only Reason is the model's, and it is labelled as such.
type Card struct {
	Title       string          `json:"title"`
	Summary     string          `json:"summary"` // what happens, in the operation's own words
	OperationID string          `json:"operation_id"`
	Class       string          `json:"class"` // change or sensitive
	Method      string          `json:"method"`
	Path        string          `json:"path"`
	Body        json.RawMessage `json:"body,omitempty"`
	Targets     []string        `json:"targets,omitempty"` // the records it acts on, by name
	Reason      string          `json:"reason,omitempty"`  // the assistant's explanation
	Tainted     bool            `json:"tainted"`
	Warning     string          `json:"warning,omitempty"`
	// Confirm is what the person types to confirm a sensitive proposal.
	Confirm string `json:"confirm,omitempty"`
	Doc     string `json:"doc,omitempty"`
	// Facts are the request's values, labelled, with the names the server resolved: "Organisation role · Admin".
	Facts []Fact `json:"facts,omitempty"`
	// Action is the confirm button's verb from the catalogue ("Send invitation"); empty: Confirm.
	Action string `json:"action,omitempty"`
	// Page is where the result is seen, with the organisation filled in, and PageTitle its name ("Invitations").
	Page      string `json:"page,omitempty"`
	PageTitle string `json:"page_title,omitempty"`
	// FormID is the task form the proposal came from and Task that form's task (work package S2); the portal offers
	// Edit for it, and the task's next steps follow its confirmation.
	FormID string `json:"form_id,omitempty"`
	Task   string `json:"task,omitempty"`
}

// Fact is one labelled value of a card, written by the server from the stored request.
type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

func (ts *turnState) proposeTool(in json.RawMessage) outcome {
	var a struct {
		OperationID string  `json:"operation_id"`
		Params      []pair  `json:"params"`
		Body        *string `json:"body"`
		Reason      string  `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("propose needs operation_id, params, body and reason")
	}
	body := ""
	if a.Body != nil {
		body = *a.Body
	}
	return ts.doPropose(a.OperationID, a.Params, body, a.Reason)
}

// refuse records a proposal refused on policy grounds (§9) and tells the model.
func (ts *turnState) refuse(op, reason, message string) outcome {
	if err := ts.s.o.Store.RecordRefusal(ts.ctx, ts.p, op, reason, map[string]any{
		"conversation": ts.conv.String(), "tainted": ts.tainted}); err != nil {
		ts.s.log.Warn("assistant: recording a refusal failed", "err", err)
	}
	out := failf("refused: %s", message)
	out.reason = reason
	return out
}

func (ts *turnState) doPropose(op string, params []pair, rawBody, reason string) outcome {
	e, ok := ts.s.o.Catalogue.Get(op)
	if !ok || !e.Class.Visible() {
		return ts.refuse(op, "unknown", fmt.Sprintf("there is no operation %q you may propose", op))
	}
	if err := ts.inScope(e); err != nil {
		return ts.refuse(op, "scope", err.Error())
	}
	path, query, values, err := ts.callOf(e, params)
	if err != nil {
		return failf("%v", err)
	}
	body, obj, err := bodyOf(e, rawBody)
	if err != nil {
		return failf("%v", err)
	}
	class := e.ClassFor(obj)
	switch {
	case class == catalogue.Handoff:
		page := e.Page
		if page == "" {
			page = "the portal"
		}
		return ts.refuse(op, "handoff", fmt.Sprintf("%s is done in the portal, not through the assistant: offer the page %s with handoff", e.ID, page))
	case !class.Proposable() || e.Method == http.MethodGet:
		return failf("%s is not a change; use read", e.ID)
	}
	n := len(ts.proposals)
	if n >= ts.s.limits.MaxProposals {
		batch := class == catalogue.Change && n < ts.s.limits.MaxBatch &&
			!slices.ContainsFunc(ts.proposals, func(p proposed) bool { return p.op != e.ID || p.class != string(catalogue.Change) })
		if !batch {
			return failf("this turn has reached its limit of %d proposals", ts.s.limits.MaxProposals)
		}
	}

	card, targets, class, err := ts.card(e, class, values, obj, reason)
	if err != nil {
		return failf("%v", err)
	}
	if ts.tainted && (class == catalogue.Sensitive || leavesOrganisation(e, obj) || raisesAccess[e.ID]) &&
		!ts.namedByUser(e, card, targets) {
		return ts.refuse(op, "tainted",
			"this turn read text written in the organisation, and the person did not name what this acts on themselves. "+
				"Let the person choose the member, app, workspace or role collection with pick, or ask them to say in "+
				"their own words what they want changed")
	}
	if query := query.Encode(); query != "" {
		path += "?" + query
	}
	card.Path = path
	card.FormID, card.Task = ts.formID, ts.task
	raw, err := json.Marshal(card)
	if err != nil {
		return failf("the card could not be written")
	}
	a, err := ts.s.o.Store.CreateAction(ts.ctx, ts.p, store.NewAssistantAction{TenantID: ts.p.TenantID, UserID: ts.p.UserID,
		ConversationID: ts.conv, TurnSeq: ts.userSeq, OperationID: e.ID, Class: string(class), Method: e.Method,
		Path: path, Body: body, Card: raw, ConfirmWord: card.Confirm, Tainted: ts.tainted})
	if err != nil {
		ts.s.log.Warn("assistant: storing a proposal failed", "err", err)
		return failf("the proposal could not be stored")
	}
	ts.proposals = append(ts.proposals, proposed{id: a.ID, op: e.ID, class: string(class), action: a})
	ts.emit(Event{EventAction, a})
	return outcome{content: map[string]any{"status": "proposed: waiting for the person to confirm or cancel the card; " +
		"do not say it is done", "action_id": a.ID, "class": class}, summary: "proposed " + e.ID}
}

// callOf is buildCall that also returns the path parameters by name, for the card.
func (ts *turnState) callOf(e *catalogue.Entry, params []pair) (string, url.Values, map[string]string, error) {
	path, q, err := ts.buildCall(e, params)
	if err != nil {
		return "", nil, nil, err
	}
	values := map[string]string{catalogue.TenantParam: ts.p.TenantID.String()}
	for _, p := range params {
		values[strings.TrimSpace(p.Name)] = p.Value
	}
	return path, q, values, nil
}

// externalFields are body fields whose value takes the change's effect out of the organisation: an address that
// receives mail or a link, or a URL that receives data.
var externalFields = []string{"email", "deliver_to", "url", "endpoint", "redirect_uri"}

// leavesOrganisation: the change's effect leaves the organisation (§6): inviting an address, adding a destination
// for data, letting people in without an invitation.
func leavesOrganisation(e *catalogue.Entry, body map[string]any) bool {
	if e.ID == "createSignupLink" {
		return true
	}
	return slices.ContainsFunc(externalFields, func(f string) bool { _, ok := body[f]; return ok })
}

// raisesAccess are the changes that can give someone more access: in a tainted turn the person must have named what
// they act on, as for a sensitive one.
var raisesAccess = map[string]bool{"createGrant": true, "assignRoleCollection": true, "updateMember": true,
	"createSCIMGroupMapping": true, "createAgent": true, "enableTenantApp": true}

// target is something a proposal acts on, and what the person may call it.
type target struct {
	key   string   // a record's targetKey: the person may have chosen it in a pick
	exact []string // its id, address or URL
	names []string // what people named it: text written in the organisation, so not every name counts (isName)
}

// card writes the card from the call and the API's records, resolving names through the person's own reads. It
// returns the targets, and the class, which a resolution can raise: changing an owner's role is sensitive
// (catalogue.yaml, updateMember). A record that is not there, or cannot be read, is an error: the card would not say
// what is changed, nor ask for the right word.
func (ts *turnState) card(e *catalogue.Entry, class catalogue.Class, values map[string]string, body map[string]any,
	reason string) (Card, []target, catalogue.Class, error) {
	c := Card{Summary: e.Summary, OperationID: e.ID, Method: e.Method, Doc: e.Doc, Tainted: ts.tainted}
	if body != nil {
		c.Body, _ = json.Marshal(body)
	}
	var targets []target
	var emails []string
	facts := factList{}
	title := e.Card
	if title == "" {
		title = e.Summary
	}
	for _, name := range e.Placeholders() {
		v, ok := values[name]
		if !ok {
			if bv, found := body[name]; found {
				v = fmt.Sprint(bv)
				ok = true
			}
		}
		if !ok {
			// a body field left out takes the API's default, which the card says
			if def, found := bodyDefault(e, name); found {
				title = strings.ReplaceAll(title, "{"+name+"}", def)
			}
			continue
		}
		shown := v
		if kind, found := e.Resolve[name]; found {
			r, err := ts.record(e, name, v, values)
			if err != nil {
				return c, nil, class, err
			}
			shown = r.label
			t := target{key: targetKey(kind, v), exact: []string{v}, names: r.names}
			if r.email != "" {
				emails = append(emails, r.email)
				t.exact = append(t.exact, r.email)
			}
			if e.ID == "updateMember" && kind == "member" && r.role == "owner" && class == catalogue.Change {
				class = catalogue.Sensitive
			}
			c.Targets = append(c.Targets, shown)
			targets = append(targets, t)
			facts.add(name, factLabel(name, kind), shown)
		}
		title = strings.ReplaceAll(title, "{"+name+"}", shown)
	}
	// a record the title does not name must be there too
	for name := range e.Resolve {
		if v, ok := body[name].(string); ok && v != "" && !slices.Contains(e.Placeholders(), name) {
			if _, err := ts.record(e, name, v, values); err != nil {
				return c, nil, class, err
			}
		}
	}
	// what leaves the organisation is a target too, by its own value
	for _, f := range externalFields {
		v, ok := body[f].(string)
		if !ok || v == "" {
			continue
		}
		t := target{exact: []string{v}}
		if u, err := url.Parse(v); err == nil && u.Host != "" {
			t.exact = append(t.exact, u.Hostname())
		}
		if f == "email" {
			emails = append(emails, v)
		}
		targets = append(targets, t)
		c.Targets = append(c.Targets, v)
	}
	// the rest of the body, as sent, except what looks like a secret (none is proposed: the catalogue hands those off)
	for _, name := range append(e.Placeholders(), e.BodyFields()...) {
		v, ok := body[name]
		if !ok {
			if def, found := bodyDefault(e, name); found && slices.Contains(e.Placeholders(), name) {
				v, ok = def, true
			}
		}
		if ok && !catalogue.NameLooksSecret(name) {
			facts.add(name, factLabel(name, ""), ts.factValue(name, v))
		}
	}
	c.Facts = facts.list
	c.Title = title
	c.Class = string(class)
	c.Action = e.Action
	if sc, ok := ts.s.resultPage(e); ok {
		c.Page, c.PageTitle = ts.fillPage(sc.Path), sc.Title
	}
	if r := strings.TrimSpace(redact.Text(reason)); r != "" {
		c.Reason = clip(r, 300)
	}
	if ts.tainted {
		c.Warning = TaintWarning
	}
	if class == catalogue.Sensitive {
		c.Confirm = catalogue.ConfirmWord
		switch e.Confirm {
		case catalogue.ConfirmEmail:
			if len(emails) > 0 {
				c.Confirm = emails[0]
			}
		case catalogue.ConfirmOrganisation:
			r := ts.resolve("tenant", ts.p.TenantID.String())
			if !r.found {
				return c, nil, class, errLookup("tenant")
			}
			if r.slug != "" {
				c.Confirm = r.slug
			}
		}
	}
	return c, targets, class, nil
}

// record is the record that the value of e's parameter or field name stands for, or an error for the model.
func (ts *turnState) record(e *catalogue.Entry, name, v string, values map[string]string) (resolution, error) {
	kind := e.Resolve[name]
	var r resolution
	switch {
	case e.ID == "withdrawMyConsent":
		kind = "my_consent"
		r = ts.resolve(kind, v)
	case e.ID == "withdrawAgentConsent" && name == "cid": // a consent's id, shown as the person who gave it
		kind = "consent"
		if r = ts.resolve(kind, v, pair{"id", values["id"]}); r.found {
			r = ts.resolve("member", r.label)
		}
	case e.ID == "createGrant" && kind == "member": // or an agent, which the list of members leaves out
		if r = ts.resolve(kind, v); !r.found && !r.failed {
			r = ts.resolve("agent", v)
		}
	default:
		r = ts.resolve(kind, v)
	}
	switch {
	case r.found:
		return r, nil
	case r.failed:
		return r, errLookup(kind)
	case e.ID == "enableTenantApp":
		// an app the organisation does not have yet may not be listed for the person: its slug is its name, and the
		// API refuses one that does not exist
		return resolution{found: true, label: v}, nil
	}
	return r, fmt.Errorf("no such %s in this organisation; ask the person to choose", kindName(kind))
}

func errLookup(kind string) error {
	return fmt.Errorf("could not look the %s up; try again", kindName(kind))
}

func kindName(kind string) string { return strings.ToLower(factLabel("", kind)) }

// factList collects a card's facts, each field once, at most twelve.
type factList struct {
	list []Fact
	seen []string
}

func (f *factList) add(name, label, value string) {
	if value == "" || slices.Contains(f.seen, name) || len(f.list) == 12 {
		return
	}
	f.seen = append(f.seen, name)
	f.list = append(f.list, Fact{Label: label, Value: clip(value, 300)})
}

// factLabels name the fields that cards show most; others are named from the field.
var factLabels = map[string]string{"email": "Email address", "tenant_role": "Organisation role", "app_roles": "App access",
	"user_id": "Member", "uid": "Member", "app": "App", "role": "Role", "workspace_id": "Workspace", "wid": "Workspace",
	"name": "Name", "label": "Label", "delivery": "Delivery", "expires_at": "Expires", "max_uses": "Uses at most",
	"allowed_email_domains": "Email domains", "email_verification": "Email verification", "id": "Record",
	"collections": "Role collections", "grant_defaults": "Also each app's default role"}

var kindLabels = map[string]string{"member": "Member", "user": "Member", "app": "App", "workspace": "Workspace",
	"invitation": "Invitation", "agent": "Agent", "grant": "Role grant", "sink": "Destination", "domain": "Domain",
	"my_consent": "Consent", "consent": "Consent",
	"mapping": "Group mapping", "token": "Token", "tenant": "Organisation", "role": "Role", "collection": "Role collection"}

func factLabel(name, kind string) string {
	if l, ok := factLabels[name]; ok && (kind == "" || name != "id") {
		return l
	}
	if l, ok := kindLabels[kind]; ok {
		return l
	}
	l := strings.ReplaceAll(name, "_", " ")
	if l == "" {
		return l
	}
	return strings.ToUpper(l[:1]) + l[1:]
}

// factValue writes one body value for a card: text as it is, a role in words, yes or no, lists joined; app roles as
// "App · role", with the app's name where the person's reads give it.
func (ts *turnState) factValue(name string, v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		if name == "tenant_role" && x != "" {
			return strings.ToUpper(x[:1]) + x[1:]
		}
		if kind := map[string]string{"user_id": "member", "workspace_id": "workspace", "app": "app", "collections": "collection"}[name]; kind != "" {
			if r := ts.resolve(kind, x); r.found {
				return r.label
			}
		}
		return redact.Text(x)
	case bool:
		if x {
			return "Yes"
		}
		return "No"
	case float64, json.Number:
		return fmt.Sprint(x)
	case []any:
		var parts []string
		for _, el := range x {
			switch y := el.(type) {
			case map[string]any:
				app, role := field(y, "app"), field(y, "role")
				if app == "" || role == "" {
					continue
				}
				if r := ts.resolve("app", app); r.found {
					app = r.label
				}
				parts = append(parts, redact.Text(app)+" · "+redact.Text(role))
			default:
				item := ""
				if name == "collections" { // each a collection's id, shown by its name
					item = name
				}
				if s := ts.factValue(item, y); s != "" {
					parts = append(parts, s)
				}
			}
		}
		return strings.Join(parts, ", ")
	}
	return "" // objects are in the technical details
}

// resultPage is the organisation's page where an operation's result is seen: its own page, or the first page about
// the same section of the documentation.
func (s *Service) resultPage(e *catalogue.Entry) (knowledge.Screen, bool) {
	if e.Page != "" {
		return s.screens.Find(e.Page)
	}
	for _, sc := range s.screens.Screens {
		if e.Doc != "" && sc.Doc == e.Doc && sc.Area == "organisation" && !strings.Contains(strings.TrimPrefix(sc.Path, "/t/$tid"), "$") {
			return sc, true
		}
	}
	return knowledge.Screen{}, false
}

// bodyDefault is the default the operation's schema gives a body field.
func bodyDefault(e *catalogue.Entry, name string) (string, bool) {
	body, _ := e.Describe().Body.(map[string]any)
	props, _ := body["properties"].(map[string]any)
	field, _ := props[name].(map[string]any)
	if d, ok := field["default"]; ok && d != nil {
		return fmt.Sprint(d), true
	}
	return "", false
}

// namedByUser says whether the person named what a tainted proposal acts on in their own messages (§6): each
// target by its id, address or a name that can be told from ordinary words, or, for a change with no target (a
// policy, a setting), the change itself by a word of its own and a word for changing in this turn's message. Only
// typed messages count: a clicked choice's words are the model's (F7). The one exception is a record chosen in a pick,
// whose question and options are the server's: it counts as named, by its id and for that record alone.
func (ts *turnState) namedByUser(e *catalogue.Entry, c Card, targets []target) bool {
	if len(targets) == 0 {
		msg := words(ts.typed)
		// a task's form is a change by itself: there only the person's own values count
		if ts.formID == "" && !slices.ContainsFunc(msg, func(w string) bool { return changeVerbs[w] }) {
			return false
		}
		for _, w := range words(e.Summary + " " + c.Title + " " + e.Note + " " + splitCamelCase(e.ID)) {
			if len(w) >= 4 && !stopWords[w] && slices.Contains(msg, w) {
				return true
			}
		}
		return false
	}
	typed := func(name string) bool {
		return slices.ContainsFunc(ts.userTexts, func(text string) bool { return mentions(text, name) })
	}
	for _, t := range targets {
		if t.key != "" && slices.Contains(ts.picked, t.key) {
			continue
		}
		if !slices.ContainsFunc(t.exact, typed) &&
			!slices.ContainsFunc(t.names, func(n string) bool { return isName(n) && typed(n) }) {
			return false
		}
	}
	return true
}

// isName says whether a display name can be told from ordinary words in a message: two words or more, or one of at
// least five letters that is not a common one. A name with an @ is not one: it may be someone else's address.
func isName(s string) bool {
	switch f := strings.Fields(strings.ToLower(s)); {
	case strings.Contains(s, "@"):
		return false
	case len(f) == 1:
		return utf8.RuneCountInString(f[0]) >= 5 && !stopWords[f[0]] && !commonWords[f[0]]
	default:
		return len(f) > 1
	}
}

// mentions says whether text holds name as whole words, spaces and case aside: not as part of a longer word,
// address or host name.
func mentions(text, name string) bool {
	text, name = sameText(text), sameText(name)
	if utf8.RuneCountInString(name) < 3 {
		return false
	}
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, n := utf8.DecodeRuneInString(text[end:])
		next, _ := utf8.DecodeRuneInString(text[end+n:])
		// a dot or a hyphen joins two words, but one before a space or at the end closes a sentence
		if (start == 0 || !inWord(before) && !joinsWords(before)) &&
			(end == len(text) || !inWord(after) && !(joinsWords(after) && inWord(next))) {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		from = start + size
	}
}

func inWord(r rune) bool     { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }
func joinsWords(r rune) bool { return strings.ContainsRune(".-_+@", r) }

// changeVerbs are the words that ask for a change.
var changeVerbs = map[string]bool{"turn": true, "set": true, "require": true, "disable": true, "enable": true,
	"allow": true, "remove": true, "change": true, "make": true, "add": true, "create": true, "delete": true,
	"revoke": true, "update": true, "switch": true, "stop": true}

// commonWords are words of five letters or more, beside stopWords, that people use when they ask about their
// organisation: a member who is called one of them is named by their address.
var commonWords = map[string]bool{"about": true, "access": true, "account": true, "admin": true, "admins": true,
	"after": true, "again": true, "agent": true, "agents": true, "allow": true, "apps": true, "audit": true,
	"before": true, "billing": true, "company": true, "could": true, "delete": true, "disable": true, "email": true,
	"enable": true, "every": true, "everyone": true, "everybody": true, "first": true, "group": true, "groups": true,
	"invite": true, "invitation": true, "invitations": true, "member": true, "members": true, "operator": true,
	"organization": true, "other": true, "owner": true, "owners": true, "person": true, "please": true, "policy": true,
	"remove": true, "require": true, "revoke": true, "right": true, "role": true, "roles": true, "security": true,
	"should": true, "someone": true, "still": true, "thank": true, "thanks": true, "their": true, "there": true,
	"these": true, "those": true, "today": true, "users": true, "where": true, "which": true, "would": true,
	"workspace": true, "workspaces": true, "yesterday": true}

var stopWords = map[string]bool{"the": true, "this": true, "that": true, "with": true, "from": true, "your": true,
	"their": true, "change": true, "changes": true, "update": true, "create": true, "make": true, "list": true,
	"organisation": true, "organisation's": true, "tenant": true, "tenants": true, "settings": true, "setting": true,
	"turn": true, "turning": true, "into": true, "people": true, "without": true, "includes": true, "lets": true,
	"unless": true, "user": true, "asked": true, "their own": true, "words": true, "refused": true, "tainted": true}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func splitCamelCase(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// --- resolving names for cards ------------------------------------------------------------------------------------

// resolution is what the API says about one record a card names.
type resolution struct {
	found  bool
	failed bool     // the lookup did not work, so whether the record exists is not known
	label  string   // how the card shows it
	names  []string // words the person might name it by
	email  string
	role   string // a member's organisation role
	slug   string // an organisation's address name
}

type resolver struct {
	op    string
	match []string // fields of an item that may equal the value
	label func(m map[string]any) (string, []string)
	email string
	one   bool // the operation returns the record itself, not {items}
	byID  bool // it takes the record's id as its path parameter id, and answers 404 for one that is not there
}

func field(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func named(fields ...string) func(map[string]any) (string, []string) {
	return func(m map[string]any) (string, []string) {
		var names []string
		for _, f := range fields {
			if v := field(m, f); v != "" {
				names = append(names, v)
			}
		}
		if len(names) == 0 {
			return "", nil
		}
		return names[0], names
	}
}

var resolvers = map[string]resolver{
	"member": {op: "listMembers", match: []string{"user_id"}, email: "email", label: func(m map[string]any) (string, []string) {
		name, email := field(m, "display_name"), field(m, "email")
		switch {
		case name != "" && email != "":
			return name + " (" + email + ")", []string{name, email}
		case email != "":
			return email, []string{email}
		}
		return name, []string{name}
	}},
	"workspace":  {op: "listWorkspaces", match: []string{"id"}, label: named("name")},
	"app":        {op: "listApps", match: []string{"slug", "id"}, label: named("name", "slug")},
	"invitation": {op: "listInvitations", match: []string{"id"}, email: "email", label: named("email")},
	"agent":      {op: "getAgent", one: true, byID: true, match: []string{"id"}, label: named("name", "client_id")},
	"grant": {op: "listGrants", match: []string{"id"}, label: func(m map[string]any) (string, []string) {
		role, app := field(m, "role"), field(m, "app")
		return "the role " + role + " in " + app, []string{role, app}
	}},
	"sink":    {op: "listAuditSinks", match: []string{"id"}, label: named("url")},
	"domain":  {op: "listDomains", match: []string{"domain", "id"}, label: named("domain")},
	"mapping": {op: "listSCIMGroupMappings", match: []string{"id"}, label: named("group", "group_name")},
	"token":   {op: "listSCIMTokens", match: []string{"id"}, label: named("name", "prefix")},
	"tenant":  {op: "getTenant", one: true, match: []string{"id"}, label: named("name", "slug")},
	// the role collections of docs/review/2026-11-30-portals-roles-linking.md §2
	"collection": {op: "getRoleCollection", one: true, byID: true, match: []string{"id"}, label: named("name")},
	// consents: the person's own by the agent's name, an agent's by the member who gave it
	"my_consent": {op: "listMyConsents", match: []string{"id"}, label: named("agent_name")},
	"consent":    {op: "listAgentConsents", match: []string{"id"}, label: named("user_id")},
}

func init() { resolvers["user"] = resolvers["member"] }

// resolve finds one record through the person's own reads, for a card. The values go to the person's screen, not to
// the model, so they are the API's, unredacted. params are the path parameters of the list the record is in.
func (ts *turnState) resolve(kind, value string, params ...pair) resolution {
	key := kind + ":" + value
	if r, ok := ts.resolved[key]; ok {
		return r
	}
	r := ts.lookup(kind, value, params)
	if !r.failed { // one that failed may work the next time the model proposes
		ts.resolved[key] = r
	}
	return r
}

func (ts *turnState) lookup(kind, value string, params []pair) resolution {
	failed := resolution{failed: true}
	spec, ok := resolvers[kind]
	if !ok {
		return failed
	}
	e, ok := ts.s.o.Catalogue.Get(spec.op)
	if !ok || ts.inScope(e) != nil || e.Method != http.MethodGet {
		return failed
	}
	if spec.byID {
		if _, err := uuid.Parse(value); err != nil {
			return resolution{}
		}
		params = append(slices.Clone(params), pair{"id", value})
	}
	path, q, err := ts.buildCall(e, params)
	if err != nil {
		return failed
	}
	// a list that pages is read page by page until the record turns up, not only its first page
	cursor := ""
	for range maxLookupPages {
		resp, err := ts.d.Do(ts.ctx, Call{OperationID: e.ID, Method: http.MethodGet, Path: path,
			Query: pageQuery(e, q, lookupPage, cursor), ConversationID: ts.conv})
		if err == nil && spec.byID && resp.Status == http.StatusNotFound {
			return resolution{}
		}
		if err != nil || resp.Status != http.StatusOK {
			return failed
		}
		var items []map[string]any
		var next string
		if spec.one {
			var one map[string]any
			if json.Unmarshal(resp.Body, &one) != nil {
				return failed
			}
			items = []map[string]any{one}
		} else {
			var list struct {
				Items      []map[string]any `json:"items"`
				NextCursor string           `json:"next_cursor"`
			}
			if json.Unmarshal(resp.Body, &list) != nil {
				return failed
			}
			items, next = list.Items, list.NextCursor
		}
		for _, it := range items {
			if !slices.ContainsFunc(spec.match, func(f string) bool { return field(it, f) == value }) ||
				spec.byID && field(it, "status") == "deleted" {
				continue
			}
			label, names := spec.label(it)
			if label == "" { // a record without a name is still the record
				label = value
			}
			r := resolution{found: true, label: redact.Text(label), names: names, role: field(it, "tenant_role"), slug: field(it, "slug")}
			if spec.email != "" {
				r.email = field(it, spec.email)
			}
			return r
		}
		if next == "" {
			return resolution{}
		}
		cursor = next
	}
	return failed
}

// A lookup reads a list in pages of lookupPage, at most maxLookupPages of them (50,000 records): past that it fails.
const (
	lookupPage     = 1000
	maxLookupPages = 50
)

// --- shortcuts that propose ---------------------------------------------------------------------------------------

func (ts *turnState) inviteMember(in json.RawMessage) outcome {
	var a struct {
		Email      string `json:"email"`
		TenantRole string `json:"tenant_role"`
		AppRoles   []struct {
			App  string `json:"app"`
			Role string `json:"role"`
		} `json:"app_roles"`
		Reason string `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("invite_member needs email, tenant_role, app_roles and reason")
	}
	body := map[string]any{"email": a.Email, "tenant_role": a.TenantRole}
	if len(a.AppRoles) > 0 {
		roles := make([]map[string]string, 0, len(a.AppRoles))
		for _, r := range a.AppRoles {
			roles = append(roles, map[string]string{"app": r.App, "role": r.Role})
		}
		body["app_roles"] = roles
	}
	raw, _ := json.Marshal(body)
	return ts.doPropose("createInvitation", nil, string(raw), a.Reason)
}

func (ts *turnState) changeMemberRole(in json.RawMessage) outcome {
	var a struct {
		UserID     string `json:"user_id"`
		TenantRole string `json:"tenant_role"`
		Reason     string `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("change_member_role needs user_id, tenant_role and reason")
	}
	raw, _ := json.Marshal(map[string]string{"tenant_role": a.TenantRole})
	return ts.doPropose("updateMember", []pair{{"uid", a.UserID}}, string(raw), a.Reason)
}

func (ts *turnState) removeMember(in json.RawMessage) outcome {
	var a struct {
		UserID string `json:"user_id"`
		Reason string `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("remove_member needs user_id and reason")
	}
	return ts.doPropose("removeMember", []pair{{"uid", a.UserID}}, "", a.Reason)
}

func (ts *turnState) grantAppRole(in json.RawMessage) outcome {
	var a struct {
		UserID      string  `json:"user_id"`
		App         string  `json:"app"`
		Role        string  `json:"role"`
		WorkspaceID *string `json:"workspace_id"`
		Reason      string  `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("grant_app_role needs user_id, app, role, workspace_id and reason")
	}
	body := map[string]any{"user_id": a.UserID, "app": a.App, "role": a.Role}
	if a.WorkspaceID != nil && *a.WorkspaceID != "" {
		body["workspace_id"] = *a.WorkspaceID
	}
	raw, _ := json.Marshal(body)
	return ts.doPropose("createGrant", nil, string(raw), a.Reason)
}

func (ts *turnState) revokeAppRole(in json.RawMessage) outcome {
	var a struct {
		GrantID string `json:"grant_id"`
		Reason  string `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("revoke_app_role needs grant_id and reason")
	}
	return ts.doPropose("revokeGrant", []pair{{"id", a.GrantID}}, "", a.Reason)
}

func (ts *turnState) createWorkspace(in json.RawMessage) outcome {
	var a struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("create_workspace needs name and reason")
	}
	raw, _ := json.Marshal(map[string]string{"name": a.Name})
	return ts.doPropose("createWorkspace", nil, string(raw), a.Reason)
}

func (ts *turnState) enableApp(in json.RawMessage) outcome {
	var a struct {
		App    string `json:"app"`
		Reason string `json:"reason"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("enable_app needs app and reason")
	}
	return ts.doPropose("enableTenantApp", []pair{{"app", a.App}}, "", a.Reason)
}
