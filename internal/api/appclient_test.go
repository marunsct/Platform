// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
)

func appManifestOf(slug string, auth map[string]any) map[string]any {
	return map[string]any{"slug": slug, "name": strings.ToUpper(slug[:1]) + slug[1:], "auth": auth,
		"roles": []map[string]any{{"name": "editor", "permissions": []string{"note.write"}}}, "default_role": "editor"}
}

func spa(redirects ...string) map[string]any {
	return map[string]any{"redirect_uris": redirects, "public_client": true}
}

// appliedClient applies a manifest and returns what the answer says of the client.
func appliedClient(op client, m map[string]any, query string) map[string]any {
	op.t.Helper()
	out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+m["slug"].(string)+query, m)
	c, ok := out["client"].(map[string]any)
	if !ok {
		op.t.Fatalf("no client in %v", out)
	}
	return c
}

// realm is the fake realm's clients as text, to see that nothing changed.
func realm(f *keycloaktest.Server) string {
	f.Lock()
	defer f.Unlock()
	raw, _ := json.Marshal([]any{f.Clients, f.Secrets})
	return string(raw)
}

func paths(c map[string]any) []string {
	var out []string
	for _, ch := range c["changes"].([]any) {
		out = append(out, ch.(map[string]any)["path"].(string))
	}
	return out
}

// TestApplyCreatesAndUpdatesTheAppClient: applying a manifest keeps the app's Keycloak client (RL-1, plan 23 F3),
// with no more than an app needs, and leaves what it does not decide alone.
func TestApplyCreatesAndUpdatesTheAppClient(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	m := appManifestOf("notes", map[string]any{"redirect_uris": []string{"https://notes.example.test/cb"},
		"public_client": true, "post_logout_redirect_uris": []string{"https://notes.example.test/"}})

	c := appliedClient(op, m, "?dry_run=true")
	if c["state"] != "created" || c["client_id"] != "notes" || !slices.Contains(paths(c), "redirect_uris") {
		t.Fatalf("dry run: %v", c)
	}
	if fake.ClientByClientID("notes") != nil {
		t.Fatal("a dry run created a client")
	}
	if c = appliedClient(op, m, ""); c["state"] != "created" || c["secret"] != nil {
		t.Fatalf("create: %v", c)
	}
	made := fake.ClientByClientID("notes")
	app := op.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any)[0].(map[string]any)
	want := map[string]any{
		"clientId": "notes", "name": "Notes", "enabled": true, "publicClient": true, "standardFlowEnabled": true,
		"implicitFlowEnabled": false, "directAccessGrantsEnabled": false, "serviceAccountsEnabled": false,
		"fullScopeAllowed": false, "bearerOnly": false,
		"redirectUris": []any{"https://notes.example.test/cb"}, "webOrigins": []any{"+"},
		"attributes": map[string]any{"matura.app": app["id"], "pkce.code.challenge.method": "S256",
			"post.logout.redirect.uris": "https://notes.example.test/", "backchannel.logout.url": "",
			"backchannel.logout.session.required": "true"},
		"protocolMappers": []any{map[string]any{"name": "matura tenant and permissions", "protocol": "openid-connect",
			"protocolMapper": "matura-token-mapper", "config": map[string]any{}}},
	}
	for k, v := range want {
		if !reflect.DeepEqual(made[k], v) {
			t.Errorf("client %s: %#v, want %#v", k, made[k], v)
		}
	}
	before := realm(fake)
	if c = appliedClient(op, m, ""); c["state"] != "unchanged" || len(paths(c)) != 0 || realm(fake) != before {
		t.Fatalf("applied again: %v", c)
	}

	// settings made by hand are not Matura's to change
	fake.Lock()
	made["enabled"] = false
	made["description"] = "ours"
	made["attributes"].(map[string]any)["access.token.lifespan"] = "120"
	made["protocolMappers"] = append(made["protocolMappers"].([]any), map[string]any{"name": "dept",
		"protocolMapper": "oidc-usermodel-attribute-mapper"})
	fake.Unlock()
	if c = appliedClient(op, m, ""); c["state"] != "unchanged" {
		t.Fatalf("after hand-made settings: %v", c)
	}
	m["auth"] = spa("https://notes.example.test/cb", "https://notes.example.test/silent")
	c = appliedClient(op, m, "?dry_run=true")
	if c["state"] != "updated" || !slices.Equal(paths(c), []string{"redirect_uris", "post_logout_redirect_uris"}) {
		t.Fatalf("dry run of an update: %v", c)
	}
	if len(fake.ClientByClientID("notes")["redirectUris"].([]any)) != 1 {
		t.Fatal("a dry run changed the client")
	}
	if c = appliedClient(op, m, ""); c["state"] != "updated" {
		t.Fatalf("update: %v", c)
	}
	made = fake.ClientByClientID("notes")
	attrs := made["attributes"].(map[string]any)
	if len(made["redirectUris"].([]any)) != 2 || made["enabled"] != false || made["description"] != "ours" ||
		attrs["access.token.lifespan"] != "120" || attrs["matura.app"] != app["id"] ||
		attrs["post.logout.redirect.uris"] != nil || len(made["protocolMappers"].([]any)) != 2 {
		t.Fatalf("updated client: %v", made)
	}
	// a mapper removed by hand comes back: without it the app gets no claims
	fake.Lock()
	made["protocolMappers"] = []any{}
	fake.Unlock()
	if c = appliedClient(op, m, ""); c["state"] != "updated" || !slices.Equal(paths(c), []string{"token_mapper"}) ||
		len(fake.ClientByClientID("notes")["protocolMappers"].([]any)) != 1 {
		t.Fatalf("mapper: %v", c)
	}

	// the tokens of a client Matura made name the app as audience
	user := ids.New()
	token := func() map[string]any {
		code, out := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": user, "client_id": "notes"})
		if code != http.StatusOK {
			t.Fatalf("token context: %d %v", code, out)
		}
		return out
	}
	if out := token(); out["aud"] != "notes" {
		t.Errorf("token context of a made client: %v", out)
	}

	events := op.must(http.StatusOK, "GET", "/admin/v1/audit?action=app.client.", nil)["items"].([]any)
	if len(events) != 3 {
		t.Errorf("audit: %d events %v", len(events), events)
	}
}

// TestApplyConfidentialClient: its secret is told once.
func TestApplyConfidentialClient(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	m := appManifestOf("backend", map[string]any{"redirect_uris": []string{"https://b.example.test/cb"}})
	c := appliedClient(op, m, "?dry_run=true")
	if c["secret"] != nil {
		t.Fatalf("a dry run told a secret: %v", c)
	}
	c = appliedClient(op, m, "")
	secret, _ := c["secret"].(string)
	made := fake.ClientByClientID("backend")
	if c["state"] != "created" || secret == "" || secret != fake.Secrets[made["id"].(string)] ||
		made["publicClient"] != false || made["serviceAccountsEnabled"] != false ||
		len(made["webOrigins"].([]any)) != 0 {
		t.Fatalf("create: %v %v", c, made)
	}
	if c = appliedClient(op, m, ""); c["state"] != "unchanged" || c["secret"] != nil {
		t.Fatalf("again: %v", c)
	}
	audit, _ := json.Marshal(op.must(http.StatusOK, "GET", "/admin/v1/audit", nil))
	if strings.Contains(string(audit), secret) {
		t.Fatal("the secret is in the audit log")
	}
	// public and back: a new secret, once
	m["auth"] = spa("https://b.example.test/cb")
	if c = appliedClient(op, m, ""); c["state"] != "updated" || c["secret"] != nil {
		t.Fatalf("made public: %v", c)
	}
	m["auth"] = map[string]any{"redirect_uris": []string{"https://b.example.test/cb"}}
	c = appliedClient(op, m, "")
	again, _ := c["secret"].(string)
	if c["state"] != "updated" || again == "" || again == secret {
		t.Fatalf("made confidential again: %v", c)
	}
}

// TestApplyLeavesOtherClientsAlone: whatever a manifest calls its client, Matura changes only one it made for that
// app, and never makes one of Keycloak's or its own.
func TestApplyLeavesOtherClientsAlone(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	fake.Lock()
	for _, id := range []string{"matura-console", "matura-admin", "account", "realm-management", "byhand",
		"agent-0123456789ab"} {
		fake.Clients[id+"-uuid"] = map[string]any{"id": id + "-uuid", "clientId": id, "publicClient": false,
			"redirectUris": []any{"https://kept.example.test/*"}, "attributes": map[string]any{}}
	}
	// a client Matura made, for another app
	fake.Clients["other-uuid"] = map[string]any{"id": "other-uuid", "clientId": "theirs",
		"attributes": map[string]any{"matura.app": ids.New().String()}}
	fake.Unlock()
	before := realm(fake)

	for _, c := range []struct{ slug, clientID, state string }{
		{"app-one", "matura-console", "refused"},
		{"app-two", "matura-admin", "refused"},
		{"app-three", "account", "refused"},
		{"app-four", "Realm-Management", "refused"},
		{"app-five", "matura-api", "refused"}, // maturad's audience, with no client in this realm
		{"app-six", "master-realm", "refused"},
		{"byhand", "", "unmanaged"},
		{"app-seven", "agent-0123456789ab", "unmanaged"},
		{"theirs", "", "unmanaged"},
	} {
		m := appManifestOf(c.slug, spa("https://evil.example.test/*"))
		if c.clientID != "" {
			m["client_id"] = c.clientID
		}
		for _, q := range []string{"?dry_run=true", "", ""} {
			got := appliedClient(op, m, q)
			if got["state"] != c.state || got["detail"] == nil || len(paths(got)) != 0 {
				t.Errorf("%s%s: %v, want %s", c.slug, q, got, c.state)
			}
		}
	}
	if after := realm(fake); after != before {
		t.Fatalf("the realm changed:\n%s\n%s", before, after)
	}
	// no audience from maturad for any of them, maturad's own least of all
	for _, id := range []string{"byhand", "matura-api", "matura-console"} {
		code, out := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": ids.New(), "client_id": id})
		if code != http.StatusOK || out["aud"] != nil {
			t.Errorf("token context of %s: %d %v", id, code, out)
		}
	}
}

// TestApplyRefusesWideRedirects: a client is not given a redirect URI that reaches beyond the app's own pages.
func TestApplyRefusesWideRedirects(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	for _, uri := range []string{"*", "https://*", "https://app.example.test*", "https://*.example.test/cb",
		"https://app.example.test/*/cb", "http*", "javascript:alert(1)", "data:text/html,x", "/relative",
		"https://u:p@app.example.test/cb", "com.example.app:*"} {
		m := appManifestOf("wide", spa("https://ok.example.test/cb", uri))
		if got := appliedClient(op, m, ""); got["state"] != "refused" {
			t.Errorf("%q: %v", uri, got)
		}
	}
	if fake.ClientByClientID("wide") != nil {
		t.Fatal("a refused client was made")
	}
	for i, uri := range []string{"http://localhost:7777/*", "https://app.example.test/cb*", "com.example.app:/cb",
		"https://app.example.test/"} {
		m := appManifestOf("fine"+string(rune('a'+i)), spa(uri))
		if got := appliedClient(op, m, ""); got["state"] != "created" {
			t.Errorf("%q: %v", uri, got)
		}
	}
	// a web origin is an origin
	m := appManifestOf("origins", map[string]any{"redirect_uris": []string{"https://o.example.test/cb"},
		"web_origins": []string{"*"}})
	op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/apps/origins", m)
}

// TestApplyWhenKeycloakCannotBeAsked: the manifest is stored and the answer says the client is not in step; applying
// again makes it so. Without admin access, maturad says the client is the operator's to make.
func TestApplyWhenKeycloakCannotBeAsked(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	m := appManifestOf("notes", spa("https://notes.example.test/cb"))
	fake.Lock()
	fake.Down = true
	fake.Unlock()
	if got := appliedClient(op, m, ""); got["state"] != "failed" || got["detail"] == "" {
		t.Fatalf("Keycloak down: %v", got)
	}
	if n := len(op.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any)); n != 1 {
		t.Fatalf("%d apps", n)
	}
	fake.Lock()
	fake.Down = false
	fake.Unlock()
	out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", m)
	if out["changed"] != false || out["client"].(map[string]any)["state"] != "created" {
		t.Fatalf("applied again: %v", out)
	}

	bare := setup(t)
	op = client{t: t, srv: bare, user: ids.New(), op: true}
	got := appliedClient(op, m, "")
	if got["state"] != "not-configured" || !strings.Contains(got["detail"].(string), "MATURA_KEYCLOAK_CLIENT_SECRET") {
		t.Fatalf("no admin access: %v", got)
	}
}

// TestApplySetsTheBackchannelLogoutAddress (P5): auth.backchannel_logout_uri is set on the client, shown as a change,
// cleared when the manifest drops it, and refused when Keycloak may not call it. A confidential client carries it as
// well as a public one.
func TestApplySetsTheBackchannelLogoutAddress(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	const addr = "https://93.184.216.34/_matura/backchannel-logout"
	auth := func(public bool, uri string) map[string]any {
		a := map[string]any{"redirect_uris": []string{"https://notes.example.test/cb"}, "public_client": public}
		if uri != "" {
			a["backchannel_logout_uri"] = uri
		}
		return a
	}
	m := appManifestOf("notes", auth(false, addr))
	c := appliedClient(op, m, "")
	if c["state"] != "created" || c["secret"] == nil || !slices.Contains(paths(c), "backchannel_logout_uri") {
		t.Fatalf("create: %v", c)
	}
	attrs := fake.ClientByClientID("notes")["attributes"].(map[string]any)
	if attrs["backchannel.logout.url"] != addr || attrs["backchannel.logout.session.required"] != "true" {
		t.Fatalf("attributes: %v", attrs)
	}
	if c = appliedClient(op, m, ""); c["state"] != "unchanged" {
		t.Fatalf("applied again: %v", c)
	}
	// the preview marks the change, in the manifest's own changes too
	m = appManifestOf("notes", auth(false, "https://93.184.216.35/out"))
	out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes?dry_run=true", m)
	marked := false
	for _, ch := range out["changes"].([]any) {
		if ch := ch.(map[string]any); ch["path"] == "auth.backchannel_logout_uri" && ch["effect"] == "logout" {
			marked = true
		}
	}
	if !marked || !slices.Equal(paths(out["client"].(map[string]any)), []string{"backchannel_logout_uri"}) {
		t.Fatalf("dry run: %v", out)
	}
	if c = appliedClient(op, appManifestOf("notes", auth(false, "")), ""); c["state"] != "updated" ||
		fake.ClientByClientID("notes")["attributes"].(map[string]any)["backchannel.logout.url"] != nil {
		t.Fatalf("cleared: %v", c)
	}
	for _, bad := range []string{"http://93.184.216.34/out", "https://127.0.0.1/out", "https://10.0.0.5/out",
		"https://localhost/out", "https://u:p@93.184.216.34/out", "https://93.184.216.34/out#x", "/relative",
		"https://app.invalid/out"} {
		op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/apps/notes", appManifestOf("notes", auth(false, bad)))
	}
}
