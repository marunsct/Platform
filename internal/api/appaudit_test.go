// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// appAudit is an organisation with an app that writes into its audit log, a member and an agent.
type appAudit struct {
	t           *testing.T
	srv         *httptest.Server
	op, ana     client
	ben         client
	app         appClient
	tid, agent  string
	path, audit string
}

func newAppAudit(t *testing.T) *appAudit {
	srv, _ := setupAgents(t)
	e := &appAudit{t: t, srv: srv, op: client{t: t, srv: srv, user: ids.New(), op: true},
		ana: client{t: t, srv: srv, user: ids.New(), name: "Ana Ito"}, ben: client{t: t, srv: srv, user: ids.New(), name: "Ben Okoro"}}
	e.app = e.register(notesManifest)
	e.tid = e.ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	e.ben.must(http.StatusOK, "GET", "/v1/me", nil)
	e.ana.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members",
		map[string]any{"user_id": e.ben.user, "tenant_role": "member"})
	e.ana.must(http.StatusOK, "PUT", "/v1/tenants/"+e.tid+"/apps/notes", nil)
	e.agent = e.newAgent(e.ana, e.tid, "agent", "Report bot")
	e.path, e.audit = "/v1/apps/notes/tenants/"+e.tid+"/audit", "/v1/tenants/"+e.tid+"/audit"
	return e
}

func (e *appAudit) register(m map[string]any) appClient {
	e.t.Helper()
	slug := m["slug"].(string)
	e.op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, m)
	sec := e.op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
	return appClient{t: e.t, srv: e.srv, clientID: slug, pass: sec["secret"].(string)}
}

func (e *appAudit) newAgent(by client, tid, kind, name string) string {
	e.t.Helper()
	return by.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/agents", map[string]any{"kind": kind, "name": name})["id"].(string)
}

// send posts a body as it is, with an Idempotency-Key when one is given.
func (e *appAudit) send(app appClient, path, key, body string) (*http.Response, map[string]any) {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
	req.SetBasicAuth(app.clientID, app.pass)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return res, out
}

func (e *appAudit) record(events ...map[string]any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"events": events})
	res, out := e.send(e.app, e.path, "", string(b))
	return res.StatusCode, out
}

func (e *appAudit) events(query string) []map[string]any {
	e.t.Helper()
	return auditItems(e.t, e.ana.must(http.StatusOK, "GET", e.audit+"?"+query, nil))
}

func (e *appAudit) verify() {
	e.t.Helper()
	if v := e.ana.must(http.StatusOK, "GET", e.audit+":verify", nil); v["ok"] != true {
		e.t.Fatalf("chain: %v", v)
	}
}

func TestAppAuditRecorded(t *testing.T) {
	e := newAppAudit(t)
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	code, out := e.record(map[string]any{"id": "run-42/export", "name": "workflow.exported", "summary": "Exported workflow 12 as PDF",
		"for": e.ben.user, "agent": e.agent, "time": at.Format(time.RFC3339), "data": map[string]any{"workflow": 12, "app": "devflow"}})
	if code != http.StatusOK || out["recorded"] != float64(1) {
		t.Fatalf("record: %d %v", code, out)
	}
	for _, who := range []string{e.agent, e.ben.user.String()} {
		found := e.events("action=app.event.&actor=" + who)
		if len(found) != 1 {
			t.Fatalf("?actor=%s finds %d events", who, len(found))
		}
		ev := found[0]
		actor, data := ev["actor"].(map[string]any), ev["data"].(map[string]any)
		if ev["action"] != "app.event.notes.workflow.exported" || ev["target"] != "tenants/"+e.tid+"/apps/notes/events/run-42%2Fexport" {
			t.Errorf("event: %v %v", ev["action"], ev["target"])
		}
		if actor["kind"] != "agent" || actor["id"] != e.agent || actor["on_behalf_of"] != e.ben.user.String() {
			t.Errorf("actor: %v", actor)
		}
		details, _ := data["details"].(map[string]any)
		if data["app"] != "notes" || data["id"] != "run-42/export" || data["summary"] != "Exported workflow 12 as PDF" ||
			data["for"] != e.ben.user.String() || data["agent"] != e.agent || data["outcome"] != "ok" ||
			data["occurred_at"] != at.Format(time.RFC3339) || details["workflow"] != float64(12) || details["app"] != "devflow" {
			t.Errorf("data: %v", data)
		}
	}
	page := e.ana.must(http.StatusOK, "GET", e.audit+"?action=app.event.&include=names", nil)
	if namesOf(t, page, "apps")["notes"] != "Notes" || namesOf(t, page, "agents")[e.agent] != "Report bot" ||
		namesOf(t, page, "users")[e.ben.user.String()] != "Ben Okoro" {
		t.Errorf("names: %v", page["names"])
	}
	e.verify()
}

func TestAppAuditActorRules(t *testing.T) {
	e := newAppAudit(t)
	service := e.newAgent(e.ana, e.tid, "service", "Nightly job")
	if code, out := e.record(
		map[string]any{"id": "1", "name": "import.finished"},
		map[string]any{"id": "2", "name": "note.deleted", "for": e.ben.user, "outcome": "refused"},
		map[string]any{"id": "3", "name": "note.archived", "agent": service},
	); code != http.StatusOK || out["recorded"] != float64(3) {
		t.Fatalf("record: %d %v", code, out)
	}
	found := e.events("action=app.event.") // newest first
	if len(found) != 3 {
		t.Fatalf("%d events", len(found))
	}
	for i, want := range []struct{ kind, id, email, outcome string }{
		{"service", service, "", "ok"}, {"user", e.ben.user.String(), emailOf(e.ben), "refused"}, {"app", "", "", "ok"},
	} {
		actor := found[i]["actor"].(map[string]any)
		if actor["kind"] != want.kind || (want.id != "" && actor["id"] != want.id) || actor["id"] == nil ||
			actor["email"] != want.email || actor["on_behalf_of"] != nil {
			t.Errorf("event %d: actor %v, want %v", i, actor, want)
		}
		if got := found[i]["data"].(map[string]any)["outcome"]; got != want.outcome {
			t.Errorf("event %d: outcome %v", i, got)
		}
	}
}

// TestAppAuditCannotImitate: whatever an app is called, its events are not actions of Matura's own.
func TestAppAuditCannotImitate(t *testing.T) {
	e := newAppAudit(t)
	role := map[string]any{}
	for k, v := range notesManifest {
		role[k] = v
	}
	role["slug"], role["name"] = "role", "Role"
	app := e.register(role)
	e.ana.must(http.StatusOK, "PUT", "/v1/tenants/"+e.tid+"/apps/role", nil)
	if res, out := e.send(app, "/v1/apps/role/tenants/"+e.tid+"/audit", "", `{"events": [{"id": "1", "name": "created",
		"data": {"app": "notes", "name": "admin"}}]}`); res.StatusCode != http.StatusOK {
		t.Fatalf("record: %d %v", res.StatusCode, out)
	}
	if n := len(e.events("action=app.role.")); n != 0 {
		t.Errorf("%d events under app.role.", n)
	}
	if n := len(e.events("action=app.event.role.created")); n != 1 {
		t.Errorf("%d events under app.event.role.created", n)
	}
}

func TestAppAuditRefusals(t *testing.T) {
	e := newAppAudit(t)
	carol := client{t: t, srv: e.srv, user: ids.New()}
	globex := carol.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	theirs := e.newAgent(carol, globex, "agent", "Their bot")
	// two apps by turns: the limit of one app in an organisation is not what is tested here
	tasks := map[string]any{}
	for k, v := range notesManifest {
		tasks[k] = v
	}
	tasks["slug"], tasks["name"] = "tasks", "Tasks"
	other := e.register(tasks)
	otherPath := "/v1/apps/tasks/tenants/" + e.tid + "/audit"
	if res, _ := e.send(other, otherPath, "", `{"events": [{"id": "1", "name": "a"}]}`); res.StatusCode != http.StatusNotFound {
		t.Errorf("an app that is not enabled: %d", res.StatusCode)
	}
	e.ana.must(http.StatusOK, "PUT", "/v1/tenants/"+e.tid+"/apps/tasks", nil)
	if res, _ := e.send(other, e.path, "", `{"events": [{"id": "1", "name": "a"}]}`); res.StatusCode != http.StatusNotFound {
		t.Errorf("another app's secret: %d", res.StatusCode)
	}
	if res, _ := e.send(e.app, "/v1/apps/notes/tenants/"+globex+"/audit", "", `{"events": [{"id": "1", "name": "a"}]}`); res.StatusCode != http.StatusNotFound {
		t.Errorf("an organisation that does not use the app: %d", res.StatusCode)
	}

	// each case goes with a good event before it, which must not be recorded either
	for _, c := range []struct{ name, field, event string }{
		{"no id", "id", `{"name": "a"}`},
		{"blank id", "id", `{"id": " ", "name": "a"}`},
		{"long id", "id", `{"id": "` + strings.Repeat("x", 201) + `", "name": "a"}`},
		{"line break in the id", "id", `{"id": "a\nb", "name": "a"}`},
		{"no name", "name", `{"id": "1"}`},
		{"capital", "name", `{"id": "1", "name": "Note.read"}`},
		{"five words", "name", `{"id": "1", "name": "a.b.c.d.e"}`},
		{"empty word", "name", `{"id": "1", "name": "a..b"}`},
		{"line break after the name", "name", `{"id": "1", "name": "a\n"}`},
		{"long summary", "summary", `{"id": "1", "name": "a", "summary": "` + strings.Repeat("é", 201) + `"}`},
		{"line break in the summary", "summary", `{"id": "1", "name": "a", "summary": "a\nb"}`},
		{"line separator in the summary", "summary", `{"id": "1", "name": "a", "summary": "a\u2028b"}`},
		{"outcome", "outcome", `{"id": "1", "name": "a", "outcome": "maybe"}`},
		{"old", "time", `{"id": "1", "name": "a", "time": "2020-01-01T00:00:00Z"}`},
		{"ahead", "time", `{"id": "1", "name": "a", "time": "` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`},
		{"no time", "time", `{"id": "1", "name": "a", "time": "yesterday"}`},
		{"large data", "data", `{"id": "1", "name": "a", "data": {"a": "` + strings.Repeat("x", 4097-len(`{"a":""}`)) + `"}}`},
		{"data that is a list", "data", `{"id": "1", "name": "a", "data": [1]}`},
		{"a number too large", "data", `{"id": "1", "name": "a", "data": {"a": 1e400}}`},
		{"a null character in data", "data", `{"id": "1", "name": "a", "data": {"a": ["\u0000"]}}`},
		{"a null character in a key", "data", `{"id": "1", "name": "a", "data": {"a\u0000": 1}}`},
		{"not a person", "for", `{"id": "1", "name": "a", "for": "ana"}`},
		{"another organisation's agent", "agent", `{"id": "1", "name": "a", "agent": "` + theirs + `"}`},
		{"a person as agent", "agent", `{"id": "1", "name": "a", "agent": "` + e.ben.user.String() + `"}`},
		{"unknown field", "", `{"id": "1", "name": "a", "actor": "x"}`},
		{"wrong type", "", `{"id": 1, "name": "a"}`},
	} {
		e.app, other, e.path, otherPath = other, e.app, otherPath, e.path
		res, out := e.send(e.app, e.path, "", `{"events": [{"id": "ok", "name": "note.read"}, `+c.event+`]}`)
		detail, _ := out["detail"].(string)
		if res.StatusCode != http.StatusUnprocessableEntity || out["event"] != float64(1) ||
			!strings.HasPrefix(detail, strings.TrimSuffix("events[1]."+c.field, ".")) {
			t.Errorf("%s: %d %v", c.name, res.StatusCode, out)
		}
	}
	for name, body := range map[string]string{
		"no events": `{"events": []}`,
		"51 events": `{"events": [` + strings.TrimSuffix(strings.Repeat(`{"id": "1", "name": "a"},`, 51), ",") + `]}`,
	} {
		if res, out := e.send(e.app, e.path, "", body); res.StatusCode != http.StatusUnprocessableEntity || out["event"] != nil {
			t.Errorf("%s: %d %v", name, res.StatusCode, out)
		}
	}
	if found := e.events("action=app.event."); len(found) != 0 {
		t.Errorf("refused requests recorded %d events", len(found))
	}

	// what is just within the limits
	if code, out := e.record(map[string]any{"id": strings.Repeat("é", 200), "name": "a1.b_2.c.d", "summary": strings.Repeat("é", 200),
		"data": map[string]any{"a": strings.Repeat("x", 4096-len(`{"a":""}`))}}); code != http.StatusOK {
		t.Errorf("an event of the largest size: %d %v", code, out)
	}
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":suspend", map[string]any{"reason": "unpaid"})
	if code, out := e.record(map[string]any{"id": "1", "name": "a"}); code != http.StatusConflict || out["type"] != "urn:matura:problem:tenant-suspended" {
		t.Errorf("a suspended organisation: %d %v", code, out)
	}
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":resume", nil)
	e.ana.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+e.tid+"/apps/"+e.app.clientID, nil)
	if code, _ := e.record(map[string]any{"id": "1", "name": "a"}); code != http.StatusNotFound {
		t.Errorf("after the app was disabled: %d", code)
	}
}

// TestAppAuditNumbers: the database keeps numbers in its own way, and the chain must verify whatever an app sent.
func TestAppAuditNumbers(t *testing.T) {
	e := newAppAudit(t)
	if res, out := e.send(e.app, e.path, "", `{"events": [{"id": "1", "name": "a", "data": {"n": [1e6, 1000000.0, -0.0, -0, -1e-400,
		1e18, 9007199254740993, 9223372036854775808, 1e19, 1e21, 1e300, 5e-324, 1234567.5, 0.1000000000000000000001],
		"text": "<é \ud800>"}}]}`); res.StatusCode != http.StatusOK {
		t.Fatalf("record: %d %v", res.StatusCode, out)
	}
	e.verify()
	status, _, body := e.ana.raw("GET", e.audit+"?action=app.event.", nil)
	if status != http.StatusOK || !strings.Contains(string(body), "9007199254740993") {
		t.Errorf("a whole number was changed: %s", body)
	}
}

func TestAppAuditOnce(t *testing.T) {
	e := newAppAudit(t)
	body := `{"events": [{"id": "1", "name": "note.read"}, {"id": "2", "name": "note.read"}]}`
	first, out := e.send(e.app, e.path, "k1", body)
	again, same := e.send(e.app, e.path, "k1", body)
	if first.StatusCode != http.StatusOK || again.StatusCode != http.StatusOK || again.Header.Get("Idempotency-Replayed") != "true" ||
		out["recorded"] != float64(2) || same["recorded"] != float64(2) {
		t.Fatalf("%d %v, again %d %v", first.StatusCode, out, again.StatusCode, same)
	}
	if n := len(e.events("action=app.event.")); n != 2 {
		t.Fatalf("%d events", n)
	}
	// without a key an app gets what it sends
	e.send(e.app, e.path, "", body)
	if n := len(e.events("action=app.event.")); n != 4 {
		t.Fatalf("%d events after a request without a key", n)
	}
}

func TestAppAuditRateLimit(t *testing.T) {
	e := newAppAudit(t)
	accepted := 0
	for i := range 60 { // a slow machine earns a request every five seconds meanwhile
		res, out := e.send(e.app, e.path, "", fmt.Sprintf(`{"events": [{"id": "%d", "name": "note.read"}]}`, i))
		if res.StatusCode == http.StatusOK {
			accepted++
			continue
		}
		if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" || out["type"] != "urn:matura:problem:rate-limited" {
			t.Fatalf("request %d: %d %v", i+1, res.StatusCode, out)
		}
		break
	}
	if accepted < 24 || accepted == 60 {
		t.Fatalf("%d requests at once were accepted", accepted)
	}
	if n := len(e.events("limit=200&action=app.event.")); n != accepted {
		t.Errorf("%d events of %d accepted requests", n, accepted)
	}
	// another organisation has a limit of its own
	globex := e.ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	e.ana.must(http.StatusOK, "PUT", "/v1/tenants/"+globex+"/apps/notes", nil)
	if res, out := e.send(e.app, "/v1/apps/notes/tenants/"+globex+"/audit", "", `{"events": [{"id": "1", "name": "a"}]}`); res.StatusCode != http.StatusOK {
		t.Errorf("another organisation: %d %v", res.StatusCode, out)
	}
}

func TestAppAuditErasedPerson(t *testing.T) {
	e := newAppAudit(t)
	if code, out := e.record(map[string]any{"id": "1", "name": "note.read", "for": e.ben.user, "data": map[string]any{"by": emailOf(e.ben), "called": "Ben Okoro"}}); code != http.StatusOK {
		t.Fatalf("record: %d %v", code, out)
	}
	e.ben.must(http.StatusNoContent, "DELETE", "/v1/me", nil)
	page := e.ana.must(http.StatusOK, "GET", e.audit+"?action=app.event.&include=names", nil)
	b, _ := json.Marshal(page)
	pseudonym := store.Pseudonym(e.ben.user)
	if strings.Contains(string(b), emailOf(e.ben)) || strings.Contains(string(b), "Ben Okoro") {
		t.Errorf("the erased person is named: %s", b)
	}
	ev := auditItems(t, page)[0]
	if ev["actor"].(map[string]any)["email"] != pseudonym || namesOf(t, page, "users")[ev["data"].(map[string]any)["for"].(string)] != pseudonym {
		t.Errorf("event: %v, names %v", ev, page["names"])
	}
	e.verify()
}

// TestAppAuditFormerPeople: what someone did is not lost because they left, or were locked out, before it arrived; and
// the app cannot tell from the answers whom the organisation knows.
func TestAppAuditFormerPeople(t *testing.T) {
	e := newAppAudit(t)
	join := func(name string) client {
		c := client{t: t, srv: e.srv, user: ids.New(), name: name}
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		e.ana.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members", map[string]any{"user_id": c.user, "tenant_role": "member"})
		return c
	}
	removed, deactivated, locked, erased, moved := join("Rita"), join("Dan"), join("Lou"), join("Eve"), join("Mo")
	stranger := client{t: t, srv: e.srv, user: ids.New()}
	stranger.must(http.StatusOK, "GET", "/v1/me", nil)
	time.Sleep(20 * time.Millisecond)
	during := time.Now().UTC().Format(time.RFC3339Nano)
	time.Sleep(20 * time.Millisecond)
	members := "/v1/tenants/" + e.tid + "/members/"
	e.ana.must(http.StatusNoContent, "DELETE", members+removed.user.String(), nil)
	e.ana.must(http.StatusNoContent, "DELETE", members+moved.user.String(), nil)
	e.op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+moved.user.String(), map[string]any{"status": "deactivated"}) // changed since
	e.ana.must(http.StatusOK, "PATCH", members+deactivated.user.String(), map[string]any{"status": "deactivated"})
	e.op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+locked.user.String(), map[string]any{"status": "deactivated"})
	erased.must(http.StatusNoContent, "DELETE", "/v1/me", nil)
	time.Sleep(20 * time.Millisecond)
	after := time.Now().UTC().Format(time.RFC3339Nano)
	before := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano) // before any of them joined

	var app any // the app's id, as the actor of what names nobody
	e.record(map[string]any{"id": "0", "name": "a"})
	app = e.events("action=app.event.")[0]["actor"].(map[string]any)["id"]
	for _, c := range []struct {
		name, who, at string
		confirmed     bool
		email         string
	}{
		{"removed", removed.user.String(), during, true, emailOf(removed)},
		{"deactivated", deactivated.user.String(), during, true, emailOf(deactivated)},
		{"account deactivated", locked.user.String(), during, true, emailOf(locked)},
		{"erased", erased.user.String(), during, true, ""},
		{"account changed since they left", moved.user.String(), during, true, ""},
		{"after the removal", removed.user.String(), after, false, ""},
		{"after the deactivation", deactivated.user.String(), after, false, ""},
		{"after the account was deactivated", locked.user.String(), after, false, ""},
		{"before they joined", removed.user.String(), before, false, ""},
		{"never a member", stranger.user.String(), during, false, ""},
		{"nobody", ids.New().String(), during, false, ""},
		{"an agent", e.agent, during, false, ""},
	} {
		code, out := e.record(map[string]any{"id": c.name, "name": "a", "for": c.who, "time": c.at})
		if code != http.StatusOK || len(out) != 1 || out["recorded"] != float64(1) { // one answer for all of them
			t.Errorf("%s: %d %v", c.name, code, out)
			continue
		}
		ev := e.events("limit=1&action=app.event.")[0]
		actor, data := ev["actor"].(map[string]any), ev["data"].(map[string]any)
		if c.confirmed {
			if actor["kind"] != "user" || actor["id"] != c.who || actor["email"] != c.email || data["for"] != c.who || data["unconfirmed_for"] != nil {
				t.Errorf("%s: actor %v, data %v", c.name, actor, data)
			}
		} else if actor["kind"] != "app" || actor["id"] != app || data["for"] != nil || data["unconfirmed_for"] != c.who {
			t.Errorf("%s: actor %v, data %v", c.name, actor, data)
		}
	}
	// an agent that is the organisation's stays the actor, for nobody
	if code, out := e.record(map[string]any{"id": "bot", "name": "a", "agent": e.agent, "for": stranger.user}); code != http.StatusOK {
		t.Fatalf("an agent for a stranger: %d %v", code, out)
	}
	ev := e.events("limit=1&action=app.event.")[0]
	if actor := ev["actor"].(map[string]any); actor["id"] != e.agent || actor["on_behalf_of"] != nil ||
		ev["data"].(map[string]any)["unconfirmed_for"] != stranger.user.String() {
		t.Errorf("an agent for a stranger: %v", ev)
	}
	e.verify()
}
