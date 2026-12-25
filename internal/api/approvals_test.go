// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/store"
)

// approvals is an organisation, Acme, whose member Ana may send notes, as its agent may; Ben may only write them, and
// Olga owns it.
type approvals struct {
	t             *testing.T
	srv           *httptest.Server
	pool          *pgxpool.Pool
	st            *store.Store
	op            client
	olga, ana     client
	ben           client
	app, other    appClient
	tid, agent    string
	path, tenants string
}

var senderManifest = map[string]any{
	"slug": "notes", "name": "Notes",
	"auth":        map[string]any{"redirect_uris": []string{"http://localhost:9000/cb"}, "public_client": true},
	"permissions": []map[string]any{{"name": "note.read"}, {"name": "note.write"}, {"name": "note.send"}},
	"roles": []map[string]any{{"name": "owner", "permissions": []string{"*"}},
		{"name": "sender", "permissions": []string{"note.read", "note.send"}},
		{"name": "writer", "permissions": []string{"note.read", "note.write"}}},
	"default_role": "writer", "owner_role": "owner",
	"tenancy": map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}},
}

func newApprovals(t *testing.T, mail bool) *approvals {
	srv, _, pool := setupAgentsPool(t, func(s *api.Server) { s.SetReadiness(readiness.Install{SMTPConfigured: mail}) })
	person := func(name string) client { return client{t: t, srv: srv, user: ids.New(), name: name} }
	e := &approvals{t: t, srv: srv, pool: pool, st: store.New(pool), op: client{t: t, srv: srv, user: ids.New(), op: true},
		olga: person("Olga Berg"), ana: person("Ana Ito"), ben: person("Ben Okoro")}
	register := func(m map[string]any) appClient {
		slug := m["slug"].(string)
		e.op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, m)
		sec := e.op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
		return appClient{t: t, srv: srv, clientID: slug, pass: sec["secret"].(string)}
	}
	e.app = register(senderManifest)
	other := map[string]any{}
	for k, v := range senderManifest {
		other[k] = v
	}
	other["slug"], other["name"] = "mailer", "Mailer"
	e.other = register(other)
	e.tid = e.organisation("acme", "Acme")
	e.agent = e.newAgent(e.tid, "Report bot", "sender")
	e.path = "/v1/apps/notes/tenants/" + e.tid + "/approvals"
	return e
}

// organisation makes one that Olga owns, with Ana as sender and Ben as writer in both apps.
func (e *approvals) organisation(slug, name string) string {
	e.t.Helper()
	tid := e.olga.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": name})["id"].(string)
	for _, app := range []string{"notes", "mailer"} {
		e.olga.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+app, nil)
	}
	for _, c := range []client{e.ana, e.ben} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		e.olga.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
			map[string]any{"user_id": c.user, "tenant_role": "member"})
	}
	for _, app := range []string{"notes", "mailer"} {
		e.olga.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/grants",
			map[string]any{"user_id": e.ana.user, "app": app, "role": "sender"})
	}
	return tid
}

func (e *approvals) newAgent(tid, name, role string) string {
	e.t.Helper()
	return e.olga.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/agents", map[string]any{"kind": "agent", "name": name,
		"grants": []map[string]any{{"app": "notes", "role": role}, {"app": "mailer", "role": role}}})["id"].(string)
}

func (e *approvals) body(id string, change ...any) map[string]any {
	b := map[string]any{"id": id, "person_id": e.ana.user, "agent_id": e.agent, "permission": "note.send",
		"summary": "Send the weekly report to the board"}
	for i := 0; i < len(change); i += 2 {
		b[change[i].(string)] = change[i+1]
	}
	return b
}

func (e *approvals) ask(want int, id string, change ...any) map[string]any {
	e.t.Helper()
	code, out := appCall(e.app, "POST", e.path, e.body(id, change...))
	if code != want {
		e.t.Fatalf("asking for %s: %d %v, want %d", id, code, out, want)
	}
	return out
}

// waiting is the id Ana answers a request by.
func (e *approvals) waiting(requestID string) string {
	e.t.Helper()
	for _, it := range e.ana.must(http.StatusOK, "GET", "/v1/me/approvals?state=pending", nil)["items"].([]any) {
		if a := it.(map[string]any); a["request_id"] == requestID {
			return a["id"].(string)
		}
	}
	e.t.Fatalf("%s does not wait for Ana", requestID)
	return ""
}

func (e *approvals) use(want int, id string) map[string]any {
	e.t.Helper()
	code, out := appCall(e.app, "POST", e.path+"/"+id+":use", nil)
	if code != want {
		e.t.Fatalf("using %s: %d %v, want %d", id, code, out, want)
	}
	return out
}

func (e *approvals) oversight() []map[string]any {
	e.t.Helper()
	return auditItems(e.t, e.olga.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit?action=agent.oversight.", nil))
}

// exec changes rows as the operator scope may.
func (e *approvals) exec(sql string, args ...any) {
	e.t.Helper()
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		e.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
}

// appCall makes a call as an app's backend.
func appCall(c appClient, method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.srv.URL+path, bytes.NewReader(b))
	req.SetBasicAuth(c.clientID, c.pass)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Error(err) // not Fatal: some calls are made beside the test's goroutine
		return 0, nil
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func appMust(c appClient, want int, method, path string, body any) map[string]any {
	c.t.Helper()
	code, out := appCall(c, method, path, body)
	if code != want {
		c.t.Fatalf("%s %s: %d %v, want %d", method, path, code, out, want)
	}
	return out
}

func wantProblem(t *testing.T, out map[string]any, typ, state string) {
	t.Helper()
	if out["type"] != "urn:matura:problem:"+typ || (state != "" && out["state"] != state) {
		t.Errorf("problem %v (state %v), want %s (%s)", out["type"], out["state"], typ, state)
	}
}

func decided(t *testing.T, app appClient, slug string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, it := range appMust(app, http.StatusOK, "GET", "/v1/apps/"+slug+"/changes?limit=500", nil)["items"].([]any) {
		if ev := it.(map[string]any); ev["type"] == "matura.approval.decided" {
			found = append(found, ev)
		}
	}
	return found
}

func TestApprovalFlow(t *testing.T) {
	e := newApprovals(t, false)
	out := e.ask(http.StatusCreated, "run-42")
	id := e.waiting("run-42")
	if out["id"] != "run-42" || out["state"] != "pending" || out["url"] != "https://matura.example.test/portal/account?approval="+id {
		t.Fatalf("asked: %v", out)
	}
	wantProblem(t, e.use(http.StatusConflict, "run-42"), "approval-not-usable", "pending")
	mine := e.ana.must(http.StatusOK, "GET", "/v1/me/approvals", nil)["items"].([]any)[0].(map[string]any)
	for k, want := range map[string]string{"app_name": "Notes", "tenant_name": "Acme", "agent_name": "Report bot",
		"agent_kind": "agent", "permission": "note.send", "summary": "Send the weekly report to the board"} {
		if mine[k] != want {
			t.Errorf("%s is %v, want %s", k, mine[k], want)
		}
	}
	if got := e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+id+":approve", nil); got["state"] != "approved" || got["decided_at"] == nil {
		t.Errorf("approved: %v", got)
	}
	code, again := e.ana.do("POST", "/v1/me/approvals/"+id+":refuse", nil)
	if code != http.StatusConflict {
		t.Errorf("a second answer: %d", code)
	}
	wantProblem(t, again, "approval-not-pending", "approved")
	if got := appMust(e.app, http.StatusOK, "GET", e.path+"/run-42", nil); got["state"] != "approved" {
		t.Errorf("read: %v", got)
	}

	// of many at once, one goes on
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for range 6 {
		wg.Go(func() {
			code, _ := appCall(e.app, "POST", e.path+"/run-42:use", nil)
			mu.Lock()
			codes[code]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[http.StatusOK] != 1 || codes[http.StatusConflict] != 5 {
		t.Errorf("used: %v", codes)
	}
	wantProblem(t, e.use(http.StatusConflict, "run-42"), "approval-not-usable", "used")

	records := e.oversight()
	if len(records) != 1 || records[0]["action"] != "agent.oversight.approval" {
		t.Fatalf("oversight: %v", records)
	}
	actor, data := records[0]["actor"].(map[string]any), records[0]["data"].(map[string]any)
	details, _ := data["details"].(map[string]any)
	if actor["kind"] != "user" || actor["id"] != e.ana.user.String() || data["agent_id"] != e.agent ||
		data["action"] != "Send the weekly report to the board" || data["answered_in"] != "matura" ||
		details["permission"] != "note.send" || details["approval_id"] != id || details["request_id"] != "run-42" {
		t.Errorf("record: %v %v", actor, data)
	}
	listed := auditItems(t, e.olga.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/agents/"+e.agent+"/oversight", nil))
	if len(listed) != 1 || listed[0]["answered_in_matura"] != true || listed[0]["action"] != "Send the weekly report to the board" {
		t.Errorf("listed with the agent: %v", listed)
	}
	if v := e.olga.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit:verify?full=true", nil); v["ok"] != true {
		t.Errorf("chain: %v", v)
	}

	events := decided(t, e.app, "notes")
	if len(events) != 1 || len(decided(t, e.other, "mailer")) != 0 {
		t.Fatalf("events: %v", events)
	}
	d := events[0]["data"].(map[string]any)["approval"].(map[string]any)
	if d["request_id"] != "run-42" || d["state"] != "approved" || d["person_id"] != e.ana.user.String() || d["agent_id"] != e.agent {
		t.Errorf("event: %v", d)
	}
}

func TestApprovalOnlyByThePersonNamed(t *testing.T) {
	e := newApprovals(t, false)
	e.olga.must(http.StatusOK, "PATCH", "/v1/tenants/"+e.tid+"/members/"+e.ben.user.String(), map[string]any{"tenant_role": "admin"})
	e.ask(http.StatusCreated, "1")
	id := e.waiting("1")
	for name, c := range map[string]client{"the owner": e.olga, "an admin": e.ben, "an operator": e.op} {
		for _, answer := range []string{"approve", "refuse"} {
			if code, out := c.do("POST", "/v1/me/approvals/"+id+":"+answer, nil); code != http.StatusNotFound {
				t.Errorf("%s may %s: %d %v", name, answer, code, out)
			}
		}
		if items := c.must(http.StatusOK, "GET", "/v1/me/approvals", nil)["items"].([]any); len(items) != 0 {
			t.Errorf("%s sees %v", name, items)
		}
	}
	// the agent, for Ana and as itself
	for _, act := range []string{e.agent, ""} {
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/me/approvals/"+id+":approve", nil)
		user := e.ana.user.String()
		if act == "" {
			user = e.agent
			req.Header.Set("X-Matura-Dev-Kind", "agent")
		}
		req.Header.Set("X-Matura-Dev-User", user)
		req.Header.Set("X-Matura-Dev-Act", act)
		req.Header.Set("X-Matura-Dev-Tenant", e.tid)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("the agent (act %q) answers: %d", act, res.StatusCode)
		}
	}
	if code, _ := appCall(e.app, "POST", "/v1/me/approvals/"+id+":approve", nil); code == http.StatusOK {
		t.Error("the app answers its own request")
	}
	if len(e.oversight()) != 0 {
		t.Error("an oversight record without an answer")
	}
}

func TestApprovalNeedsThePermission(t *testing.T) {
	e := newApprovals(t, false)
	reader := e.newAgent(e.tid, "Reader", "writer")
	e.ask(http.StatusUnprocessableEntity, "1", "person_id", e.ben.user)
	e.ask(http.StatusUnprocessableEntity, "1", "person_id", ids.New())
	e.ask(http.StatusUnprocessableEntity, "1", "person_id", e.agent)
	e.ask(http.StatusUnprocessableEntity, "1", "agent_id", reader)
	e.ask(http.StatusUnprocessableEntity, "1", "agent_id", e.ana.user)
	for _, p := range []string{"note.shred", "*", ""} {
		e.ask(http.StatusUnprocessableEntity, "1", "permission", p)
	}
	e.ask(http.StatusCreated, "owner", "person_id", e.olga.user) // holds everything

	// Ana loses the role between the request and the answer, and between the answer and the use
	e.ask(http.StatusCreated, "1")
	e.ask(http.StatusCreated, "2")
	first, second := e.waiting("1"), e.waiting("2")
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+first+":approve", nil)
	revoke := func(user string) {
		for _, it := range e.olga.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/grants?app=notes&user_id="+user, nil)["items"].([]any) {
			e.olga.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+e.tid+"/grants/"+it.(map[string]any)["id"].(string), nil)
		}
	}
	revoke(e.ana.user.String())
	code, out := e.ana.do("POST", "/v1/me/approvals/"+second+":approve", nil)
	if code != http.StatusConflict || out["detail"] != "You no longer hold note.send in Notes." {
		t.Errorf("approving without the permission: %d %v", code, out)
	}
	wantProblem(t, out, "approval-not-yours-to-give", "pending")
	wantProblem(t, e.use(http.StatusConflict, "1"), "approval-not-usable", "approved")
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+second+":refuse", nil) // refusing takes no permission
}

func TestApprovalStopsWithTheAgent(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	e.ask(http.StatusCreated, "2")
	second := e.waiting("2")
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+e.waiting("1")+":approve", nil)
	e.olga.must(http.StatusOK, "PATCH", "/v1/tenants/"+e.tid+"/agents/"+e.agent, map[string]any{"status": "deactivated"})
	wantProblem(t, e.use(http.StatusConflict, "1"), "approval-not-usable", "approved")
	if code, out := e.ana.do("POST", "/v1/me/approvals/"+second+":approve", nil); code != http.StatusConflict {
		t.Errorf("approving for an agent that is off: %d %v", code, out)
	}
}

func TestApprovalExpires(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "waiting")
	e.ask(http.StatusCreated, "approved")
	waiting := e.waiting("waiting")
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+e.waiting("approved")+":approve", nil)
	e.exec(`UPDATE approval SET expires_at = now() - interval '1 second'`)
	code, out := e.ana.do("POST", "/v1/me/approvals/"+waiting+":approve", nil)
	if code != http.StatusConflict {
		t.Errorf("approving what ran out: %d", code)
	}
	wantProblem(t, out, "approval-not-pending", "expired")
	check := func() {
		t.Helper()
		for _, id := range []string{"waiting", "approved"} {
			if got := appMust(e.app, http.StatusOK, "GET", e.path+"/"+id, nil); got["state"] != "expired" {
				t.Errorf("%s: %v", id, got["state"])
			}
			wantProblem(t, e.use(http.StatusConflict, id), "approval-not-usable", "expired")
		}
	}
	check()
	if n := len(e.ana.must(http.StatusOK, "GET", "/v1/me/approvals?state=pending", nil)["items"].([]any)); n != 0 {
		t.Errorf("%d still wait", n)
	}
	if n := len(e.ana.must(http.StatusOK, "GET", "/v1/me/approvals", nil)["items"].([]any)); n != 2 {
		t.Errorf("%d are shown", n)
	}
	if n := len(e.oversight()); n != 1 { // of the one that was answered
		t.Errorf("%d records", n)
	}
	// housekeeping writes the state, and deletes the row after 90 days
	if n, err := e.st.PruneApprovals(context.Background()); err != nil || n != 0 {
		t.Fatalf("prune: %d %v", n, err)
	}
	check()
	e.exec(`UPDATE approval SET created_at = now() - interval '91 days' WHERE request_id = 'waiting'`)
	if n, err := e.st.PruneApprovals(context.Background()); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if code, _ := appCall(e.app, "GET", e.path+"/waiting", nil); code != http.StatusNotFound {
		t.Errorf("a pruned request: %d", code)
	}
}

func TestApprovalRefused(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+e.waiting("1")+":refuse", nil)
	wantProblem(t, e.use(http.StatusConflict, "1"), "approval-not-usable", "refused")
	if r := e.oversight(); len(r) != 1 || r[0]["action"] != "agent.oversight.rejection" {
		t.Errorf("records: %v", r)
	}
	if ev := decided(t, e.app, "notes"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// TestApprovalRecordCannotBeTaken: an app that has already recorded oversight under every id it knows does not keep
// the person's own answer out of the log, and its own word does not pass for an answer given here.
func TestApprovalRecordCannotBeTaken(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	id := e.waiting("1")
	for _, taken := range []string{"1", id} {
		appMust(e.app, http.StatusCreated, "POST", "/v1/apps/notes/tenants/"+e.tid+"/oversight", map[string]any{"id": taken,
			"kind": "approval", "agent_id": e.agent, "person_id": e.ana.user, "action": "x",
			"details": map[string]any{"approval_id": id, "answered_in": "matura"}})
	}
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+id+":refuse", nil)
	here := 0
	for _, r := range e.oversight() {
		if r["data"].(map[string]any)["answered_in"] == "matura" {
			here++
		}
	}
	if here != 1 {
		t.Errorf("%d answers given here", here)
	}
}

func TestApprovalSameIdOnce(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	e.ask(http.StatusOK, "1")
	e.ask(http.StatusOK, "1", "expires_in", 600)
	for k, v := range map[string]any{"summary": "Send it to everybody", "permission": "note.read", "person_id": e.olga.user,
		"expires_in": 3600, "agent_id": e.newAgent(e.tid, "Another", "sender")} {
		wantProblem(t, e.ask(http.StatusConflict, "1", k, v), "approval-differs", "pending")
	}
	if n := len(e.ana.must(http.StatusOK, "GET", "/v1/me/approvals", nil)["items"].([]any)); n != 1 {
		t.Errorf("%d requests", n)
	}
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+e.waiting("1")+":approve", nil)
	if out := e.ask(http.StatusOK, "1"); out["state"] != "approved" { // it is not asked for again
		t.Errorf("again: %v", out)
	}
}

func TestApprovalChecksTheRequest(t *testing.T) {
	e := newApprovals(t, false)
	for name, change := range map[string][]any{
		"no id": {"id", ""}, "a path as id": {"id", "../1"}, "dots as id": {"id", ".."}, "a long id": {"id", strings.Repeat("a", 201)},
		"no summary": {"summary", "  "}, "two lines": {"summary", "a\nb"}, "a separator": {"summary", "a\u2028b"},
		"a long summary": {"summary", strings.Repeat("é", 201)}, "text turned round": {"summary", "Send \u202eslla ot"},
		"too short": {"expires_in", 59}, "too long": {"expires_in", 86401},
	} {
		if code, out := appCall(e.app, "POST", e.path, e.body("1", change...)); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	e.ask(http.StatusCreated, "1", "summary", strings.Repeat("é", 200), "expires_in", 60)
	if code, _ := appCall(e.app, "POST", e.path, e.body("2", "colour", "red")); code != http.StatusBadRequest && code != http.StatusUnprocessableEntity {
		t.Errorf("an unknown field: %d", code)
	}
	if code, _ := e.ana.do("GET", "/v1/me/approvals?state=used", nil); code != http.StatusBadRequest {
		t.Errorf("an unknown state: %d", code)
	}
}

func TestApprovalLimitPerPerson(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "first")
	e.exec(`INSERT INTO approval (id, tenant_id, app_id, request_id, agent_id, person_id, permission, summary, state, expires_at)
		SELECT gen_random_uuid(), tenant_id, app_id, 'r' || n, agent_id, person_id, permission, summary, state, expires_at
		FROM approval, generate_series(1, 19) n`)
	out := e.ask(http.StatusConflict, "21st")
	wantProblem(t, out, "approval-limit", "")
	if out["detail"] != "Ana Ito has 20 requests waiting" {
		t.Errorf("detail: %v", out["detail"])
	}
	e.ask(http.StatusOK, "first")
	e.ask(http.StatusCreated, "olga", "person_id", e.olga.user)
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+e.waiting("first")+":refuse", nil)
	e.ask(http.StatusCreated, "21st")
}

func TestApprovalRateLimit(t *testing.T) {
	e := newApprovals(t, false)
	limited := 0
	for range 30 {
		if code, _ := appCall(e.app, "POST", e.path, e.body("1")); code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited < 4 || limited > 6 {
		t.Errorf("%d of 30 were limited", limited)
	}
	if code, _ := appCall(e.other, "POST", "/v1/apps/mailer/tenants/"+e.tid+"/approvals", e.body("1")); code != http.StatusCreated {
		t.Errorf("another app is held up: %d", code)
	}
}

func TestApprovalOtherOrganisation(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	// an app sees and uses its own only
	theirs := "/v1/apps/mailer/tenants/" + e.tid + "/approvals"
	if code, _ := appCall(e.other, "GET", theirs+"/1", nil); code != http.StatusNotFound {
		t.Errorf("another app reads it: %d", code)
	}
	if code, _ := appCall(e.other, "GET", e.path+"/1", nil); code == http.StatusOK {
		t.Error("another app reads it as this one")
	}
	// an organisation that does not use the app
	quiet := e.olga.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "quiet", "name": "Quiet"})["id"].(string)
	if code, _ := appCall(e.app, "POST", "/v1/apps/notes/tenants/"+quiet+"/approvals", e.body("1")); code != http.StatusNotFound {
		t.Errorf("asking where the app is not used: %d", code)
	}
	// another organisation's agent
	second := e.organisation("second", "Second")
	e.ask(http.StatusUnprocessableEntity, "2", "agent_id", e.newAgent(second, "Theirs", "sender"))
	// a member who left is not shown it, and cannot answer
	id := e.waiting("1")
	e.olga.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+e.tid+"/members/"+e.ana.user.String(), nil)
	if n := len(e.ana.must(http.StatusOK, "GET", "/v1/me/approvals", nil)["items"].([]any)); n != 0 {
		t.Errorf("a former member sees %d", n)
	}
	if code, _ := e.ana.do("POST", "/v1/me/approvals/"+id+":refuse", nil); code != http.StatusNotFound {
		t.Errorf("a former member answers: %d", code)
	}
}

// TestApprovalFollowsTheOrganisationsRules: an answer is an act in the organisation, whose allowed addresses and
// suspension count.
func TestApprovalFollowsTheOrganisationsRules(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	id := e.waiting("1")
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":suspend", map[string]any{"reason": "r"})
	if code, out := e.ana.do("POST", "/v1/me/approvals/"+id+":approve", nil); code != http.StatusForbidden {
		t.Errorf("in a suspended organisation: %d %v", code, out)
	}
	if code, out := appCall(e.app, "POST", e.path, e.body("2")); code != http.StatusConflict {
		t.Errorf("asking in a suspended organisation: %d %v", code, out)
	}
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":resume", nil)
	e.exec(`INSERT INTO security_policy (tenant_id, version, ip_allowlist) VALUES ($1, 1, '{203.0.113.0/24}')
		ON CONFLICT (tenant_id) DO UPDATE SET ip_allowlist = excluded.ip_allowlist`, e.tid)
	deadline := time.Now().Add(20 * time.Second)
	for { // the policy is cached for a moment
		code, out := e.ana.do("POST", "/v1/me/approvals/"+id+":bogus", nil)
		if code != http.StatusNotFound {
			t.Fatalf("an unknown answer: %d %v", code, out)
		}
		if code, _ := e.ana.do("GET", "/v1/tenants/"+e.tid, nil); code == http.StatusForbidden {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the allow-list never applied")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if code, out := e.ana.do("POST", "/v1/me/approvals/"+id+":approve", nil); code != http.StatusForbidden {
		t.Errorf("from outside the allowed addresses: %d %v", code, out)
	}
}

func (e *approvals) mails() []store.Email {
	e.t.Helper()
	out, err := e.st.DueEmails(context.Background(), 100)
	if err != nil {
		e.t.Fatal(err)
	}
	var some []store.Email
	for _, m := range out {
		if strings.Contains(m.Subject, "asks for your approval") {
			some = append(some, m)
		}
	}
	return some
}

func TestApprovalMail(t *testing.T) {
	e := newApprovals(t, true)
	e.ask(http.StatusCreated, "1", "summary", "Read https://evil.example.com/a.b and www.evil.test")
	id := e.waiting("1")
	got := e.mails()
	if len(got) != 1 || got[0].To != emailOf(e.ana) || got[0].Subject != "Notes asks for your approval" {
		t.Fatalf("mail: %+v", got)
	}
	want := "Hello,\n\nReport bot (an agent in Acme) wants to use note.send in Notes.\n\n" +
		"    Notes says: Read https[:]//evil[.]example[.]com/a[.]b and www[.]evil[.]test\n\n" +
		"Approve or refuse within 10 minutes:\nhttps://matura.example.test/portal/account?approval=" + id + "\n\n" +
		"If you did not expect this, refuse it or ignore this message.\n"
	if got[0].Body != want {
		t.Errorf("body:\n%s\nwant:\n%s", got[0].Body, want)
	}
	// one a minute, whichever app and organisation asks
	e.ask(http.StatusCreated, "2")
	second := e.organisation("second", "Second")
	if code, out := appCall(e.other, "POST", "/v1/apps/mailer/tenants/"+second+"/approvals",
		e.body("1", "agent_id", e.newAgent(second, "Bot", "sender"))); code != http.StatusCreated {
		t.Fatalf("asking in the second: %d %v", code, out)
	}
	if n := len(e.mails()); n != 1 {
		t.Errorf("%d messages within a minute", n)
	}
	e.exec(`UPDATE approval SET mailed_at = mailed_at - interval '61 seconds'`)
	e.ask(http.StatusCreated, "3")
	e.ask(http.StatusOK, "3")
	if n := len(e.mails()); n != 2 {
		t.Errorf("%d messages after a minute", n)
	}

	none := newApprovals(t, false)
	none.ask(http.StatusCreated, "1")
	if n := len(none.mails()); n != 0 {
		t.Errorf("%d messages without a mail server", n)
	}
}

// TestApprovalLeavesWithThePerson: their own export has what they were asked, and erasing them deletes it.
func TestApprovalLeavesWithThePerson(t *testing.T) {
	e := newApprovals(t, false)
	e.ask(http.StatusCreated, "1")
	e.ana.must(http.StatusOK, "POST", "/v1/me/approvals/"+e.waiting("1")+":approve", nil)
	out := e.ana.must(http.StatusOK, "GET", "/v1/me/export", nil)
	if list, _ := out["approvals"].([]any); len(list) != 1 || list[0].(map[string]any)["request_id"] != "1" {
		b, _ := json.Marshal(out["approvals"])
		t.Errorf("export: %s", b)
	}
	if code, out := e.ana.do("DELETE", "/v1/me", nil); code >= 300 {
		t.Fatal(fmt.Sprint(code, out))
	}
	if code, _ := appCall(e.app, "GET", e.path+"/1", nil); code != http.StatusNotFound {
		t.Errorf("after erasure: %d", code)
	}
	if len(e.oversight()) != 1 {
		t.Error("the record of the answer is gone")
	}
}
