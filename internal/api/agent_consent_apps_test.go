// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAgentConsentPerApp (technical specification §20.5): two apps share a permission name; what a person allows in
// one app says nothing about the other. A consent without apps, as every one given before they existed, means the
// same names in every app.
func TestAgentConsentPerApp(t *testing.T) {
	srv, _, pool := setupAgentsPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", map[string]any{
		"slug": "notes", "name": "Notes", "client_id": "notes-web", // the client id is not the slug
		"auth":        map[string]any{"redirect_uris": []string{"http://localhost:7778/cb"}, "public_client": true},
		"permissions": []map[string]any{{"name": "workflow.read"}, {"name": "note.write"}},
		"roles": []map[string]any{{"name": "admin", "permissions": []string{"*"}},
			{"name": "editor", "permissions": []string{"workflow.read", "note.write"}}},
		"default_role": "editor", "owner_role": "admin",
		"tenancy": map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}}})
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	base := "/v1/tenants/" + alice.must(http.StatusCreated, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": bob.user})
	grants := []map[string]any{}
	for _, app := range []string{"agentcanvas", "notes"} {
		alice.must(http.StatusOK, "PUT", base+"/apps/"+app, nil)
		alice.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": app, "user_id": bob.user, "role": "editor"})
		grants = append(grants, map[string]any{"app": app, "role": "editor"})
	}
	ag := alice.must(http.StatusCreated, "POST", base+"/agents", map[string]any{"kind": "agent", "name": "Bot",
		"consent": "required", "grants": grants})
	clientID := ag["client_id"].(string)
	wants := func(when, audience string, perms ...string) {
		t.Helper()
		code, c := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": bob.user, "client_id": clientID,
			"email": "bob@example.test", "audience": audience})
		got := []string{} // a token without permissions leaves the list out
		if c["perms"] != nil {
			got = strs(c["perms"])
		}
		if code != http.StatusOK || !slices.Equal(got, perms) || len(strs(c["roles"])) != 0 {
			t.Errorf("%s, a token for %s: %d perms %v roles %v, want %v", when, audience, code, c["perms"], c["roles"], perms)
		}
	}
	consent := func(want int, extra map[string]any) map[string]any {
		t.Helper()
		extra["client_id"] = clientID
		return bob.must(want, "POST", "/v1/me/consents", extra)
	}
	app := func(slug string, perms ...string) map[string]any {
		return map[string]any{"app": slug, "permissions": perms}
	}

	// the flat list, as before: the names in every app
	flat := consent(http.StatusCreated, map[string]any{"permissions": []string{"workflow.read"}})
	if _, set := flat["apps"]; set || !slices.Equal(strs(flat["permissions"]), []string{"workflow.read"}) {
		t.Errorf("a consent for every app: %v", flat)
	}
	wants("a flat list", "agentcanvas", "workflow.read")
	wants("a flat list", "notes-web", "workflow.read")

	// workflow.read unticked in agentcanvas and ticked in notes
	out := consent(http.StatusCreated, map[string]any{"apps": []any{app("agentcanvas", "run.start"),
		app("notes", "workflow.read", "note.write")}})
	check := func(what string, c map[string]any) {
		t.Helper()
		apps, _ := c["apps"].([]any)
		if len(apps) != 2 || apps[0].(map[string]any)["app"] != "agentcanvas" ||
			!slices.Equal(strs(apps[0].(map[string]any)["permissions"]), []string{"run.start"}) ||
			apps[1].(map[string]any)["app"] != "notes" ||
			!slices.Equal(strs(apps[1].(map[string]any)["permissions"]), []string{"note.write", "workflow.read"}) ||
			!slices.Equal(strs(c["permissions"]), []string{"note.write", "run.start", "workflow.read"}) {
			t.Errorf("%s: %v", what, c)
		}
	}
	check("the answer", out)
	check("my consents", bob.must(http.StatusOK, "GET", "/v1/me/consents", nil)["items"].([]any)[0].(map[string]any))
	check("the agent's consents", alice.must(http.StatusOK, "GET", base+"/agents/"+ag["id"].(string)+"/consents",
		nil)["items"].([]any)[0].(map[string]any))
	req := bob.must(http.StatusOK, "GET", "/v1/me/consent-request?client_id="+clientID, nil)
	check("the consent screen's current consent", req["current"].(map[string]any))
	slugs := []any{}
	for _, a := range req["apps"].([]any) {
		slugs = append(slugs, a.(map[string]any)["slug"])
	}
	if !slices.Equal(slugs, []any{"agentcanvas", "notes"}) {
		t.Errorf("the consent screen names the apps %v", slugs)
	}
	// a maturad that does not know app_permissions reads permissions, which must not allow it more
	var stored []string
	asOperator(t, pool, `SELECT permissions FROM agent_consent WHERE status = 'active'`, nil, &stored)
	if stored == nil || len(stored) != 0 {
		t.Errorf("permissions of a consent per app is stored as %v, want an empty list", stored)
	}
	wants("per app", "agentcanvas", "run.start")
	wants("per app", "https://canvas.example.test/mcp", "run.start") // named by its resource, the same app
	wants("per app", "notes-web", "note.write", "workflow.read")

	// an app that is not named gets nothing
	consent(http.StatusCreated, map[string]any{"apps": []any{app("notes", "note.write"), app("agentcanvas")}})
	wants("notes only", "agentcanvas")
	wants("notes only", "notes-web", "note.write")

	// each name is checked against its own app, and there is one way to say it at a time
	for what, bad := range map[string]map[string]any{
		"a permission of another app":   {"apps": []any{app("agentcanvas", "note.write")}},
		"everything, which bob may not": {"apps": []any{app("notes", "*")}},
		"an unknown app":                {"apps": []any{app("nope", "workflow.read")}},
		"an app twice":                  {"apps": []any{app("notes", "note.write"), app("notes", "workflow.read")}},
		"no app":                        {"apps": []any{}},
		"no permission":                 {"apps": []any{app("notes")}},
		"both forms":                    {"apps": []any{app("notes", "note.write")}, "permissions": []string{"note.write"}},
	} {
		bad["client_id"] = clientID
		if code, _ := bob.do("POST", "/v1/me/consents", bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", what, code)
		}
	}
	wants("after refused requests", "notes-web", "note.write")

	// "*" in one app stays in that app
	alice.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": "notes", "user_id": bob.user, "role": "admin"})
	alice.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": "notes", "user_id": ag["id"], "role": "admin"})
	consent(http.StatusCreated, map[string]any{"apps": []any{app("notes", "*"), app("agentcanvas", "workflow.read")}})
	wants("everything in notes", "notes-web", "*")
	wants("everything in notes", "agentcanvas", "workflow.read")
}
