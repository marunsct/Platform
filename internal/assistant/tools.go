// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/redact"
)

// The tools the model sees (§5.2): a small fixed set, in a fixed order so that providers' prefix caches hold, and
// limited by the installation's level: answers (documentation only), read (plus reading), all (plus proposals).

// levels in order
const (
	levelAnswers = iota
	levelRead
	levelAll
)

func levelRank(l string) int {
	switch l {
	case "answers":
		return levelAnswers
	case "read":
		return levelRead
	}
	return levelAll
}

type tool struct {
	name        string
	description string
	schema      json.RawMessage
	level       int
	run         func(ts *turnState, in json.RawMessage) outcome
}

// outcome is a tool's answer to the model, and a line for the turn's summary (no tenant data in it).
type outcome struct {
	content any
	isError bool
	summary string
	// reason is a refusal's reason on policy grounds (refuse): tainted, handoff, scope, unknown.
	reason string
}

func failf(format string, a ...any) outcome {
	msg := fmt.Sprintf(format, a...)
	return outcome{content: map[string]string{"error": msg}, isError: true, summary: "refused: " + firstLine(msg)}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

// schema helpers: strict schemas (every property required, optional ones nullable, no other properties)
func obj(props map[string]any) json.RawMessage {
	req := make([]string, 0, len(props))
	for k := range props {
		req = append(req, k)
	}
	slices.Sort(req)
	raw, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "required": req, "additionalProperties": false})
	return raw
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func nullableStr(desc string) map[string]any {
	return map[string]any{"type": []string{"string", "null"}, "description": desc}
}
func enumOf(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": desc}
}

var pairs = map[string]any{"type": "array", "description": "name and value of each parameter",
	"items": map[string]any{"type": "object", "properties": map[string]any{"name": str("parameter name"), "value": str("its value")},
		"required": []string{"name", "value"}, "additionalProperties": false}}

const reasonDesc = "one sentence for the person on why you propose this; shown below the facts, labelled as yours"

func (s *Service) buildTools() []*tool {
	tools := s.coreTools()
	if len(s.o.Forms) > 0 {
		// after propose, so that the tools before it keep their order for providers' prefix caches
		i := slices.IndexFunc(tools, func(t *tool) bool { return t.name == "propose" }) + 1
		tools = slices.Insert(tools, i, &tool{name: "start_task", level: levelAll, run: (*turnState).startTask,
			description: startTaskDescription, schema: startTaskSchema(s.o.Forms)})
	}
	return tools
}

func (s *Service) coreTools() []*tool {
	return []*tool{
		{name: "search_docs", level: levelAnswers, run: (*turnState).searchDocs,
			description: "Search Matura's documentation for the running version. Returns the best sections with their ids. Search before answering any question about the product.",
			schema: obj(map[string]any{"query": str("what to look for, in English keywords, whatever language the person uses"),
				"audience": map[string]any{"type": []string{"string", "null"}, "enum": []any{"all", "member", "admin", "operator", "developer", nil},
					"description": "whom the answer is for, to rank their sections first; null for any"}})},
		{name: "read_doc", level: levelAnswers, run: (*turnState).readDoc,
			description: "Read one documentation section, by the id search_docs gave. A long one comes in parts: read next too when the answer may be there. Cite what you read.",
			schema:      obj(map[string]any{"section_id": str("the section's id")})},
		{name: "ask", level: levelAnswers, run: (*turnState).ask, description: askDescription, schema: askSchema},
		{name: "handoff", level: levelAnswers, run: (*turnState).handoff,
			description: "Offer a button that opens a portal page, for what is done there: anything that needs a secret typed in, or that you may not propose. Fields prefill non-secret form fields where the page supports it.",
			schema: obj(map[string]any{"page": str("the page's path from the product map, such as /t/$tid/settings"), "fields": pairs,
				"operation_id": nullableStr("the operation the page is for, if any")})},
		{name: "find_operations", level: levelRead, run: (*turnState).findOperations,
			description: "Find the API operations that match what the person wants, with their class: read (call it with read), change or sensitive (propose it), handoff (offer the page).",
			schema:      obj(map[string]any{"query": str("what the operation does, in a few words")})},
		{name: "describe_operation", level: levelRead, run: (*turnState).describeOperation,
			description: "The parameters and request body of one operation. The organisation is filled in by the server: never pass it.",
			schema:      obj(map[string]any{"operation_id": str("the operation's id")})},
		{name: "read", level: levelRead, run: (*turnState).readTool,
			description: "Run a read operation of this organisation at once and get its result.",
			schema:      obj(map[string]any{"operation_id": str("a read operation's id"), "params": pairs})},
		{name: "propose", level: levelAll, run: (*turnState).proposeTool,
			description: "Propose a change or sensitive operation. Nothing happens until the person confirms the card the server shows them; you get the outcome later.",
			schema: obj(map[string]any{"operation_id": str("the operation's id"), "params": pairs,
				"body": nullableStr("the request body as a JSON object in a string, or null"), "reason": str(reasonDesc)})},
		{name: "pick", level: levelAll, run: (*turnState).pick, description: pickDescription, schema: pickSchema},

		// named shortcuts: smaller and local models use a few plain tools far more reliably than find, describe, call
		{name: "list_members", level: levelRead, run: shortcutRead("listMembers", nil),
			description: "List the organisation's members with their roles.", schema: obj(map[string]any{})},
		{name: "list_invitations", level: levelRead, run: shortcutRead("listInvitations", nil),
			description: "List the organisation's invitations.", schema: obj(map[string]any{})},
		{name: "list_workspaces", level: levelRead, run: shortcutRead("listWorkspaces", nil),
			description: "List the organisation's workspaces.", schema: obj(map[string]any{})},
		{name: "list_apps", level: levelRead, run: shortcutRead("getLauncher", nil),
			description: "List the apps the person may open in this organisation.", schema: obj(map[string]any{})},
		{name: "open_app", level: levelRead, run: (*turnState).openApp,
			description: "Offer a button that opens one of the person's apps.", schema: obj(map[string]any{"app": str("the app's slug")})},
		{name: "recent_audit", level: levelRead, run: (*turnState).recentAudit,
			description: "The organisation's most recent audit events (at most 20).",
			schema:      obj(map[string]any{"action": nullableStr("only actions starting with this, such as membership.")})},
		{name: "get_security_policy", level: levelRead, run: shortcutRead("getSecurityPolicy", nil),
			description: "The organisation's security policy: second factor, single sign-on, IP allow-list, sessions.", schema: obj(map[string]any{})},
		{name: "invite_member", level: levelAll, run: (*turnState).inviteMember,
			description: "Propose inviting someone by email, with an organisation role and optional app roles.",
			schema: obj(map[string]any{"email": str("their email address"), "tenant_role": enumOf("organisation role", "member", "admin", "billing", "owner"),
				"app_roles": map[string]any{"type": "array", "description": "app roles to give them",
					"items": map[string]any{"type": "object", "properties": map[string]any{"app": str("app slug"), "role": str("role name")},
						"required": []string{"app", "role"}, "additionalProperties": false}},
				"reason": str(reasonDesc)})},
		{name: "change_member_role", level: levelAll, run: (*turnState).changeMemberRole,
			description: "Propose changing a member's organisation role.",
			schema: obj(map[string]any{"user_id": str("the member's user id, from list_members"),
				"tenant_role": enumOf("the new role", "member", "admin", "billing", "owner"), "reason": str(reasonDesc)})},
		{name: "remove_member", level: levelAll, run: (*turnState).removeMember,
			description: "Propose removing a member from the organisation.",
			schema:      obj(map[string]any{"user_id": str("the member's user id, from list_members"), "reason": str(reasonDesc)})},
		{name: "grant_app_role", level: levelAll, run: (*turnState).grantAppRole,
			description: "Propose giving a member a role in an app.",
			schema: obj(map[string]any{"user_id": str("the member's user id"), "app": str("the app's slug"), "role": str("the role's name"),
				"workspace_id": nullableStr("a workspace id for a workspace-scoped app, or null"), "reason": str(reasonDesc)})},
		{name: "revoke_app_role", level: levelAll, run: (*turnState).revokeAppRole,
			description: "Propose revoking an app role grant.",
			schema:      obj(map[string]any{"grant_id": str("the grant's id"), "reason": str(reasonDesc)})},
		{name: "create_workspace", level: levelAll, run: (*turnState).createWorkspace,
			description: "Propose creating a workspace.", schema: obj(map[string]any{"name": str("its name"), "reason": str(reasonDesc)})},
		{name: "enable_app", level: levelAll, run: (*turnState).enableApp,
			description: "Propose enabling an app for the organisation.", schema: obj(map[string]any{"app": str("the app's slug"), "reason": str(reasonDesc)})},
	}
}

// toolsFor lists the tools of a level, in their fixed order.
func (s *Service) toolsFor(level string) []*tool {
	rank := levelRank(level)
	var out []*tool
	for _, t := range s.tools {
		if t.level <= rank {
			out = append(out, t)
		}
	}
	return out
}

// ProviderTools are the tools a model is given with the settings, as every turn sends them: what the connection test
// sends too, so that a server that refuses one of them fails the test.
func (s *Service) ProviderTools(st provider.Settings) []provider.Tool {
	return defs(s.toolsFor(level(st)))
}

func defs(tools []*tool) []provider.Tool {
	out := make([]provider.Tool, len(tools))
	for i, t := range tools {
		out[i] = provider.Tool{Name: t.name, Description: t.description, Schema: t.schema}
	}
	return out
}

// run runs one tool call. A tool the level does not offer, or input that is not JSON, is an error for the model.
func (ts *turnState) run(c provider.ToolCall) provider.ToolResult {
	ts.toolCalls++
	t, ok := ts.s.byName[c.Name]
	var out outcome
	switch {
	case !ok || t.level > levelRank(ts.level):
		out = failf("there is no tool %q", c.Name)
	case !json.Valid(c.Input):
		out = failf("the input is not JSON")
	default:
		out = t.run(ts, c.Input)
	}
	if out.summary == "" {
		out.summary = "ok"
	}
	ts.summaries = append(ts.summaries, c.Name+": "+out.summary)
	raw, err := json.Marshal(out.content)
	if err != nil {
		raw = []byte(`{"error":"the result could not be encoded"}`)
	}
	return provider.ToolResult{CallID: c.ID, Content: string(raw), IsError: out.isError}
}

func decodeInput(in json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(in)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// --- knowledge ---------------------------------------------------------------------------------------------------

func (ts *turnState) searchDocs(in json.RawMessage) outcome {
	var a struct {
		Query    string  `json:"query"`
		Audience *string `json:"audience"`
	}
	if err := decodeInput(in, &a); err != nil || strings.TrimSpace(a.Query) == "" {
		return failf("search_docs needs a query")
	}
	aud := knowledge.Audience("")
	if a.Audience != nil {
		aud = knowledge.Audience(*a.Audience)
		if !slices.Contains(knowledge.Audiences, aud) {
			aud = ""
		}
	}
	ts.emit(Event{EventTool, map[string]string{"name": "search_docs", "state": "done", "label": "Searching the documentation"}})
	hits := ts.s.o.Knowledge.Search(a.Query, aud, 8)
	type hit struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Path    string `json:"path"`
		Extract string `json:"extract"`
	}
	out := make([]hit, 0, len(hits))
	for _, h := range hits {
		out = append(out, hit{ID: h.ID, Title: strings.Join(h.Trail, " › "), Path: h.Path, Extract: h.Extract})
	}
	return outcome{content: map[string]any{"results": out}, summary: fmt.Sprintf("%d sections", len(out))}
}

func (ts *turnState) readDoc(in json.RawMessage) outcome {
	var a struct {
		SectionID string `json:"section_id"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("read_doc needs a section_id")
	}
	sec, ok := ts.s.o.Knowledge.Read(a.SectionID)
	if !ok {
		return failf("no section %q; use an id from search_docs", a.SectionID)
	}
	c := Citation{ID: sec.ID, Title: sec.Title, Path: sec.Ref()}
	if base := strings.TrimRight(ts.s.o.DocBase, "/"); base != "" {
		c.URL = base + "/" + sec.Ref()
	}
	if !slices.ContainsFunc(ts.citations, func(x Citation) bool { return x.ID == c.ID }) {
		ts.citations = append(ts.citations, c)
	}
	ts.emit(Event{EventTool, map[string]string{"name": "read_doc", "state": "done", "label": "Reading " + sec.Title}})
	out := map[string]any{"id": sec.ID, "title": strings.Join(sec.Trail, " › "), "text": sec.Text}
	if sec.Parts > 1 {
		out["parts"] = sec.Parts
		if sec.Next != "" {
			out["next"] = sec.Next
		}
	}
	return outcome{content: out, summary: "read " + sec.ID}
}

// --- handing off --------------------------------------------------------------------------------------------------

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

type pair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (ts *turnState) handoff(in json.RawMessage) outcome {
	var a struct {
		Page        string  `json:"page"`
		Fields      []pair  `json:"fields"`
		OperationID *string `json:"operation_id"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("handoff needs a page and fields")
	}
	page := strings.TrimSuffix(strings.TrimSpace(a.Page), "/")
	sc, ok := ts.s.screens.Find(page)
	var op *catalogue.Entry
	if a.OperationID != nil {
		if e, found := ts.s.o.Catalogue.Get(*a.OperationID); found && e.Class.Visible() {
			op = e
		}
	}
	if !ok && op != nil && op.Page != "" {
		page = op.Page
		sc, ok = ts.s.screens.Find(page)
	}
	if !ok {
		return failf("no portal page %q; use a path from the product map", a.Page)
	}
	if sc.Area == "installation" && !ts.p.Operator {
		return failf("that page is for operators of the installation")
	}
	fields := map[string]string{}
	if ts.tainted {
		a.Fields = nil // what the organisation's data may have put there is not filled into a form (§6)
	}
	for _, f := range a.Fields {
		name := strings.TrimSpace(f.Name)
		if name == "" || catalogue.NameLooksSecret(name) || len(fields) >= 20 {
			continue // secrets are typed into the page, never prefilled from a conversation
		}
		fields[clip(name, 64)] = clip(redact.Text(f.Value), 300)
	}
	w := map[string]any{"kind": "page", "page": ts.fillPage(page), "label": sc.Title, "fields": fields,
		"why": ts.handoffWhy(op, sc.Area), "prefill": slices.Contains(prefillPages, page)}
	status := "a button to " + sc.Title + " is shown to the person"
	if ts.tainted {
		w["tainted"] = true
		status += "; the page is offered without values, because this conversation read the organisation's data: the person types them"
	}
	ts.addWidget(WidgetHandoff, w, nil)
	return outcome{content: map[string]string{"status": status}, summary: "handoff " + page}
}

// fillPage puts the conversation's organisation into a page path.
func (ts *turnState) fillPage(page string) string {
	return strings.ReplaceAll(page, "$tid", ts.p.TenantID.String())
}

// --- the catalogue ------------------------------------------------------------------------------------------------

func (ts *turnState) findOperations(in json.RawMessage) outcome {
	var a struct {
		Query string `json:"query"`
	}
	if err := decodeInput(in, &a); err != nil || strings.TrimSpace(a.Query) == "" {
		return failf("find_operations needs a query")
	}
	type op struct {
		ID      string          `json:"id"`
		Summary string          `json:"summary"`
		Class   catalogue.Class `json:"class"`
		Page    string          `json:"page,omitempty"`
	}
	var out []op
	for _, e := range ts.s.o.Catalogue.Find(a.Query, 40) {
		if ts.inScope(e) != nil {
			continue
		}
		o := op{ID: e.ID, Summary: e.Summary, Class: e.Class}
		if e.Class == catalogue.Handoff {
			o.Page = e.Page
		}
		if out = append(out, o); len(out) == 10 {
			break
		}
	}
	return outcome{content: map[string]any{"operations": nonNil(out)}, summary: fmt.Sprintf("%d operations", len(out))}
}

func (ts *turnState) describeOperation(in json.RawMessage) outcome {
	var a struct {
		OperationID string `json:"operation_id"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("describe_operation needs an operation_id")
	}
	e, err := ts.entry(a.OperationID)
	if err != nil {
		return failf("%v", err)
	}
	return outcome{content: e.Describe(), summary: "described " + e.ID}
}

// entry finds an operation the model may know about in this conversation.
func (ts *turnState) entry(id string) (*catalogue.Entry, error) {
	e, ok := ts.s.o.Catalogue.Get(id)
	if !ok || !e.Class.Visible() {
		return nil, fmt.Errorf("there is no operation %q; use find_operations", id)
	}
	if err := ts.inScope(e); err != nil {
		return nil, err
	}
	return e, nil
}

// globalReads are the paths without an organisation that an organisation's conversation may read: the person's own
// records and the app list the portal itself uses (§7).
var globalReads = []string{"/v1/me", "/v1/apps"}

// inScope says whether an operation can be reached from an organisation's conversation at all: never the operator
// area, never the assistant's own routes, and paths without the organisation only for the few global reads.
func (ts *turnState) inScope(e *catalogue.Entry) error {
	switch {
	case !strings.HasPrefix(e.Path, "/v1/"):
		return fmt.Errorf("%s is not available from an organisation's conversation", e.ID)
	case strings.Contains(e.Path, "/assistant"):
		return fmt.Errorf("there is no operation %q", e.ID)
	case strings.Contains(e.Path, "{"+catalogue.TenantParam+"}"):
		if !strings.HasPrefix(e.Path, "/v1/tenants/{"+catalogue.TenantParam+"}") {
			return fmt.Errorf("%s is not available from an organisation's conversation", e.ID)
		}
		return nil
	}
	for _, g := range globalReads {
		// reads, and changes of the person's own sessions and consents
		if (e.Path == g || strings.HasPrefix(e.Path, g+"/")) && (e.Method == http.MethodGet || g == "/v1/me") {
			return nil
		}
	}
	return fmt.Errorf("%s is not about this organisation", e.ID)
}

// --- reading ------------------------------------------------------------------------------------------------------

func (ts *turnState) readTool(in json.RawMessage) outcome {
	var a struct {
		OperationID string `json:"operation_id"`
		Params      []pair `json:"params"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("read needs an operation_id and params")
	}
	return ts.doRead(a.OperationID, a.Params)
}

func shortcutRead(op string, params []pair) func(*turnState, json.RawMessage) outcome {
	return func(ts *turnState, _ json.RawMessage) outcome { return ts.doRead(op, params) }
}

// doRead runs a read operation through the dispatcher and returns what the redactor lets through. A result with
// text someone in the organisation wrote taints the turn.
func (ts *turnState) doRead(op string, params []pair) outcome {
	e, err := ts.entry(op)
	if err != nil {
		return failf("%v", err)
	}
	if e.ClassFor(nil) != catalogue.Read || e.Method != http.MethodGet {
		return failf("%s is not a read operation: it is %s", e.ID, e.ClassFor(nil))
	}
	path, query, err := ts.buildCall(e, params)
	if err != nil {
		return failf("%v", err)
	}
	ts.emit(Event{EventTool, map[string]string{"name": "read", "operation_id": e.ID, "state": "running", "label": e.Summary}})
	resp, err := ts.d.Do(ts.ctx, Call{OperationID: e.ID, Method: http.MethodGet, Path: path, Query: query, ConversationID: ts.conv})
	if err != nil {
		return failf("the call could not be made")
	}
	res, err := ts.redacted(e.ID, resp)
	if err != nil {
		return failf("%v", err)
	}
	if res.Tainted {
		ts.tainted = true
	}
	var body any = json.RawMessage(res.Body)
	var page struct {
		Next string `json:"next_cursor"`
	}
	_ = json.Unmarshal(res.Body, &page)
	switch {
	case res.Truncated:
		body = map[string]any{"result": json.RawMessage(res.Body), "note": "only the first part of the result is " +
			"here. A next_cursor in it would skip what was left out: to see more, read again with a filter or a smaller " +
			"limit, where the operation takes one"}
	case page.Next != "":
		body = map[string]any{"result": json.RawMessage(res.Body), "note": "this is one page of the list: for the " +
			"next, read " + e.ID + " with the parameter cursor set to next_cursor"}
	}
	ts.emit(Event{EventTool, map[string]string{"name": "read", "operation_id": e.ID, "state": "done", "label": e.Summary}})
	return outcome{content: body, isError: resp.Status >= 400, summary: fmt.Sprintf("read %s: %d", e.ID, resp.Status)}
}

func (ts *turnState) recentAudit(in json.RawMessage) outcome {
	var a struct {
		Action *string `json:"action"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("recent_audit takes an action or null")
	}
	params := []pair{{"limit", "20"}}
	if a.Action != nil && *a.Action != "" {
		params = append(params, pair{"action", *a.Action})
	}
	return ts.doRead("listAudit", params)
}

func (ts *turnState) openApp(in json.RawMessage) outcome {
	var a struct {
		App string `json:"app"`
	}
	if err := decodeInput(in, &a); err != nil || a.App == "" {
		return failf("open_app needs the app's slug")
	}
	e, err := ts.entry("getLauncher")
	if err != nil {
		return failf("%v", err)
	}
	path, query, err := ts.buildCall(e, nil)
	if err != nil {
		return failf("%v", err)
	}
	resp, err := ts.d.Do(ts.ctx, Call{OperationID: e.ID, Method: http.MethodGet, Path: path, Query: query, ConversationID: ts.conv})
	if err != nil || resp.Status != http.StatusOK {
		return failf("the apps could not be read")
	}
	var list struct {
		Items []struct {
			App        string `json:"app"`
			Name       string `json:"name"`
			URL        string `json:"url"`
			Launchable bool   `json:"launchable"`
			Reason     string `json:"reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return failf("the apps could not be read")
	}
	for _, it := range list.Items {
		if it.App != a.App {
			continue
		}
		u, err := url.Parse(it.URL)
		if !it.Launchable || err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return failf("%s cannot be opened from here (%s)", a.App, redact.Text(it.Reason))
		}
		// the address comes from the app's registration, not from the model
		ts.addWidget(WidgetHandoff, map[string]any{"kind": "app", "url": it.URL, "label": "Open " + redact.Text(it.Name)}, nil)
		return outcome{content: map[string]string{"status": "a button that opens the app is shown to the person"}, summary: "open_app"}
	}
	return failf("the person has no role in an app %q in this organisation, or it is not enabled", a.App)
}
