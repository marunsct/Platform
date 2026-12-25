// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
)

// activity is an organisation with one agent, its owner alice, and bob, a member; carol belongs to nobody.
type activity struct {
	t                 *testing.T
	url, tid, base    string
	op                client
	alice, bob, carol client
	app               appClient
	pool              *pgxpool.Pool
	agent, clientID   string
}

func setupActivity(t *testing.T, consent string) activity {
	srv, _, pool := setupAgentsPool(t)
	a := activity{t: t, url: srv.URL, pool: pool}
	a.op = client{t: t, srv: srv, user: ids.New(), op: true}
	a.op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	sec := a.op.must(http.StatusCreated, "POST", "/admin/v1/apps/agentcanvas/secrets", map[string]any{"label": "b"})
	a.app = appClient{t: t, srv: srv, clientID: "agentcanvas", pass: sec["secret"].(string)}
	a.alice, a.bob, a.carol = client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	a.bob.must(http.StatusOK, "GET", "/v1/me", nil)
	a.carol.must(http.StatusOK, "GET", "/v1/me", nil)
	a.tid = a.alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	a.base = "/v1/tenants/" + a.tid
	a.alice.must(http.StatusOK, "PUT", a.base+"/apps/agentcanvas", nil)
	a.alice.asOperator().must(http.StatusCreated, "POST", a.base+"/members", map[string]any{"user_id": a.bob.user})
	ag := a.newAgent("Report bot", consent)
	a.agent, a.clientID = ag["id"].(string), ag["client_id"].(string)
	return a
}

func (a activity) newAgent(name, consent string) map[string]any {
	return a.alice.must(http.StatusCreated, "POST", a.base+"/agents", map[string]any{"kind": "agent", "name": name,
		"consent": consent, "grants": []map[string]any{{"app": "agentcanvas", "role": "runner"}}})
}

// ask asks for a token as the agent's client does, for the agent itself or for a person.
func (a activity) ask(user string, more map[string]any) (int, map[string]any) {
	body := map[string]any{"user_id": user, "client_id": a.clientID}
	if user != a.agent {
		body["email"] = user[24:] + "@example.test"
	}
	for k, v := range more {
		body[k] = v
	}
	return tokenContext(a.t, a.url, internalToken, body)
}

// refused are the agent's refused token requests in the audit log, newest first.
func (a activity) refused() []map[string]any {
	return auditItems(a.t, a.alice.must(http.StatusOK, "GET", a.base+"/audit?limit=1000&action=agent.token_refused&actor="+a.agent, nil))
}

// TestAgentLastToken: an agent says when it last got a token, noted every five minutes at most and without a new version.
func TestAgentLastToken(t *testing.T) {
	a := setupActivity(t, "implicit")
	read := func() (last any, version any, xmin string) {
		t.Helper()
		ag := a.alice.must(http.StatusOK, "GET", a.base+"/agents/"+a.agent, nil)
		if err := superuser(t, a.pool).QueryRow(t.Context(), `SELECT xmin::text FROM agent WHERE id = $1`, a.agent).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		listed := a.alice.must(http.StatusOK, "GET", a.base+"/agents", nil)["items"].([]any)[0].(map[string]any)
		if listed["last_token_at"] != ag["last_token_at"] {
			t.Errorf("the list says %v, the agent %v", listed["last_token_at"], ag["last_token_at"])
		}
		return ag["last_token_at"], ag["version"], xmin
	}
	last, version, _ := read()
	if last != nil {
		t.Fatalf("last token before the first: %v", last)
	}
	if code, c := a.ask(a.agent, map[string]any{"audience": "billing"}); code != http.StatusForbidden {
		t.Fatalf("unknown audience: %d %v", code, c)
	}
	if last, _, _ := read(); last != nil {
		t.Fatalf("a refused request counts as a token: %v", last)
	}
	for _, c := range []struct {
		name, user string
		more       map[string]any
	}{{"its own", a.agent, nil}, {"for a person", a.bob.user.String(), nil}, {"for maturad", a.agent, map[string]any{"audience": "matura-api"}}} {
		if _, err := superuser(t, a.pool).Exec(t.Context(), `UPDATE agent SET last_token_at = now() - interval '6 minutes' WHERE id = $1`, a.agent); err != nil {
			t.Fatal(err)
		}
		before, _, _ := read()
		if code, out := a.ask(c.user, c.more); code != http.StatusOK {
			t.Fatalf("%s: %d %v", c.name, code, out)
		}
		first, v, row := read()
		if first == before || first == nil || v != version {
			t.Errorf("%s: last token %v (was %v), version %v (was %v)", c.name, first, before, v, version)
		}
		a.ask(c.user, c.more)
		if again, _, now := read(); again != first || now != row {
			t.Errorf("%s: a second token at once wrote the row again", c.name)
		}
	}
}

// TestAgentTokenRefusedIsRecorded: the organisation's log says that an agent was refused a token, why, for which app and
// for whom, five times at once for each reason and person, and the answer to Keycloak is what it was.
func TestAgentTokenRefusedIsRecorded(t *testing.T) {
	a := setupActivity(t, "required")
	code, out := a.ask(a.bob.user.String(), map[string]any{"audience": "agentcanvas"})
	if code != http.StatusForbidden || len(out) != 3 || out["error"] != "access_denied" ||
		out["error_description"] != "consent_required" || !strings.HasPrefix(out["detail"].(string), "approve Report bot to act for you first") {
		t.Fatalf("the refusal: %d %v", code, out)
	}
	got := a.refused()
	if len(got) != 1 {
		t.Fatalf("refusals recorded: %d, want 1", len(got))
	}
	actor, data := got[0]["actor"].(map[string]any), got[0]["data"].(map[string]any)
	if actor["kind"] != "agent" || actor["id"] != a.agent || actor["on_behalf_of"] != a.bob.user.String() ||
		got[0]["target"] != "tenants/"+a.tid+"/agents/"+a.agent || data["reason"] != "consent_required" ||
		data["app"] != "agentcanvas" || data["asked"] != "agentcanvas" || data["delegated"] != true || data["user_id"] != a.bob.user.String() {
		t.Errorf("the record: %v", got[0])
	}
	if n := len(auditItems(t, a.alice.must(http.StatusOK, "GET", a.base+"/audit?action=agent.token_refused&actor="+a.bob.user.String(), nil))); n != 1 {
		t.Errorf("found by the person's id: %d, want 1", n)
	}
	for range 10 {
		a.ask(a.bob.user.String(), nil)
	}
	if n := len(a.refused()); n != 5 {
		t.Errorf("after eleven refusals %d are recorded, want 5", n)
	}
	// another reason has an allowance of its own; what was asked is the caller's text
	if code, _ := a.ask(a.agent, map[string]any{"audience": "=no\x00such\n" + strings.Repeat("é", 300)}); code < 400 {
		t.Fatalf("a token for no app: %d", code)
	}
	a.ask(a.agent, map[string]any{"audience": "=nosuch\n" + strings.Repeat("é", 300)})
	a.alice.must(http.StatusOK, "PATCH", a.base+"/agents/"+a.agent, map[string]any{"status": "deactivated"})
	a.ask(a.agent, map[string]any{"audience": "no\x00such"})
	var reasons []string
	for _, e := range a.refused()[:2] {
		d := e["data"].(map[string]any)
		reasons = append(reasons, d["reason"].(string))
		if asked := d["asked"].(string); len(asked) > 200 || strings.ContainsAny(asked, "\x00\n") || d["app"] != nil ||
			d["delegated"] != false || e["actor"].(map[string]any)["on_behalf_of"] != nil {
			t.Errorf("a refusal of its own: %v", e)
		}
	}
	if !slices.Equal(reasons, []string{"agent_inactive", "unknown_audience"}) {
		t.Errorf("reasons: %v", reasons)
	}
	if v := a.alice.must(http.StatusOK, "GET", a.base+"/audit:verify?full=true", nil); v["ok"] != true {
		t.Fatalf("chain: %v", v)
	}
}

// TestAgentTokenRefusedForAStranger: a person who is not a member is not named in the organisation's log, and asking for
// many of them does not get past the limit.
func TestAgentTokenRefusedForAStranger(t *testing.T) {
	a := setupActivity(t, "implicit")
	strangers := []string{a.carol.user.String()}
	for range 9 {
		strangers = append(strangers, ids.New().String())
	}
	for _, s := range strangers {
		if code, c := a.ask(s, nil); code != http.StatusForbidden || c["error_description"] != "not_a_member" {
			t.Fatalf("a stranger: %d %v", code, c)
		}
	}
	got := a.refused()
	if len(got) != 5 {
		t.Errorf("recorded: %d, want 5", len(got))
	}
	_, _, body := a.alice.raw("GET", a.base+"/audit?limit=1000&include=names", nil)
	for _, s := range strangers {
		if strings.Contains(string(body), s[24:]) { // in the id and in the address
			t.Errorf("the log names %s, who is not a member", s)
		}
	}
	if d := got[0]["data"].(map[string]any); d["delegated"] != true || d["reason"] != "not_a_member" {
		t.Errorf("the record: %v", d)
	}
}

// TestAgentTokenRefusalsAreBounded: an agent that is refused for one member after another cannot fill the log either.
func TestAgentTokenRefusalsAreBounded(t *testing.T) {
	a := setupActivity(t, "required")
	for range 70 {
		u := ids.New()
		client{t: t, srv: a.alice.srv, user: u}.must(http.StatusOK, "GET", "/v1/me", nil)
		a.alice.asOperator().must(http.StatusCreated, "POST", a.base+"/members", map[string]any{"user_id": u})
		if code, _ := a.ask(u.String(), nil); code != http.StatusForbidden {
			t.Fatalf("without consent: %d", code)
		}
	}
	if n := len(a.refused()); n < 60 || n > 65 {
		t.Errorf("recorded: %d, want about 60", n)
	}
}

// TestAgentOversightList: what people decided about one agent, newest first and by name, for owners and admins only.
func TestAgentOversightList(t *testing.T) {
	a := setupActivity(t, "implicit")
	other := a.newAgent("Other bot", "implicit")["id"].(string)
	for _, r := range []struct{ id, kind, agent, time string }{{"one", "approval", a.agent, ""}, {"two", "stop", a.agent, ""}, {"three", "stop", other, ""}} {
		if code, out := a.app.post("/v1/apps/agentcanvas/tenants/"+a.tid+"/oversight", map[string]any{"id": r.id, "kind": r.kind,
			"agent_id": r.agent, "person_id": a.bob.user, "action": "did " + r.id}); code != http.StatusCreated {
			t.Fatalf("record %s: %d %v", r.id, code, out)
		}
	}
	path := a.base + "/agents/" + a.agent + "/oversight"
	page := a.alice.must(http.StatusOK, "GET", path+"?include=names", nil)
	items := auditItems(t, page)
	if len(items) != 2 || items[0]["id"] != "two" || items[1]["id"] != "one" || page["next_cursor"] != nil {
		t.Fatalf("the list: %v", page)
	}
	if it := items[1]; it["kind"] != "approval" || it["person_id"] != a.bob.user.String() || it["app"] != "agentcanvas" ||
		it["action"] != "did one" || it["answered_in_matura"] != false || it["occurred_at"] == nil {
		t.Errorf("a record: %v", it)
	}
	if namesOf(t, page, "apps")["agentcanvas"] != "AgentCanvas" || namesOf(t, page, "users")[a.bob.user.String()] == nil {
		t.Errorf("names: %v", page["names"])
	}
	first := a.alice.must(http.StatusOK, "GET", path+"?limit=1", nil)
	if _, has := first["names"]; has {
		t.Error("names were not asked for")
	}
	second := a.alice.must(http.StatusOK, "GET", path+"?limit=1&cursor="+first["next_cursor"].(string), nil)
	if got := auditItems(t, second); len(got) != 1 || got[0]["id"] != "one" || second["next_cursor"] != nil {
		t.Errorf("the second page: %v", second)
	}

	a.bob.must(http.StatusForbidden, "GET", path, nil) // no admin
	a.carol.must(http.StatusNotFound, "GET", path, nil)
	theirs := "/v1/tenants/" + a.carol.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "umbrella", "name": "Umbrella"})["id"].(string)
	a.carol.must(http.StatusNotFound, "GET", theirs+"/agents/"+a.agent+"/oversight", nil)
	a.alice.must(http.StatusBadRequest, "GET", path+"?include=people", nil)
	a.alice.must(http.StatusBadRequest, "GET", path+"?cursor=x", nil)
	// what was decided about an agent stays readable when the agent is gone
	a.alice.must(http.StatusNoContent, "DELETE", a.base+"/agents/"+a.agent, nil)
	if n := len(auditItems(t, a.alice.must(http.StatusOK, "GET", path, nil))); n != 2 {
		t.Errorf("after the agent was deleted: %d records", n)
	}
}

// TestAuditOutcomeRefused: outcome=refused finds refused requests, refused tokens and what apps say they refused.
func TestAuditOutcomeRefused(t *testing.T) {
	a := setupActivity(t, "required")
	a.ask(a.bob.user.String(), nil)
	for id, outcome := range map[string]string{"e1": "ok", "e2": "refused"} {
		if code, out := a.app.post("/v1/apps/agentcanvas/tenants/"+a.tid+"/audit", map[string]any{"events": []map[string]any{{"id": id,
			"name": "report.sent", "agent": a.agent, "for": uuid.UUID(a.bob.user).String(), "outcome": outcome,
			"data": map[string]any{"outcome": "refused"}}}}); code >= 300 {
			t.Fatalf("app event: %d %v", code, out)
		}
	}
	a.bob.must(http.StatusForbidden, "GET", a.base+"/audit", nil)
	got := actions(auditItems(t, a.alice.must(http.StatusOK, "GET", a.base+"/audit?outcome=refused", nil)))
	if !slices.Equal(got, []string{"authz.denied", "app.event.agentcanvas.report.sent", "agent.token_refused"}) {
		t.Errorf("refused: %v", got)
	}
	got = actions(auditItems(t, a.alice.must(http.StatusOK, "GET", a.base+"/audit?outcome=refused&actor="+a.agent, nil)))
	if !slices.Equal(got, []string{"app.event.agentcanvas.report.sent", "agent.token_refused"}) {
		t.Errorf("refused to the agent: %v", got)
	}
	a.alice.must(http.StatusBadRequest, "GET", a.base+"/audit?outcome=ok", nil)
}
