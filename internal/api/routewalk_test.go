// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
)

// The walks below call every route the server registers, so a new one is held to the same rules without being added to
// a list. A route that reads its request before it looks at who asks needs a request that passes: walkBodies.

// walkBodies are the bodies of the routes that check them before they look at who asks; every other gets {}.
var walkBodies = map[string]any{
	"POST /v1/tenants/{tid}/grants:revoke": map[string]any{"ids": []uuid.UUID{uuid.Nil}},
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

// walkPaths returns the paths to call for a registered pattern: with an action where the route takes one ({id}:end),
// each documented one, and with value's answer in place of every parameter.
func walkPaths(pattern string, value func(param string) string) (method string, paths []string) {
	method, path, _ := strings.Cut(pattern, " ")
	forms := []string{path}
	if method == http.MethodPost {
		var actions []string
		for documented, served := range openAPIAliases {
			if served == pattern {
				_, p, _ := strings.Cut(documented, " ")
				actions = append(actions, p)
			}
		}
		if len(actions) > 0 {
			forms = actions
		}
	}
	for _, f := range forms {
		paths = append(paths, pathParam.ReplaceAllStringFunc(f, value))
	}
	return method, paths
}

func walkBody(method, pattern string) any {
	if b, ok := walkBodies[pattern]; ok {
		return b
	}
	if method == http.MethodGet || method == http.MethodDelete {
		return nil
	}
	return map[string]any{}
}

// walkServer is a server with everything on that adds routes or answers before a route looks at who asks.
func walkServer(t *testing.T) (client, *api.Server) {
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	var server *api.Server
	srv, _, _, _ := setupPool(t, func(s *api.Server) {
		server = s
		s.SetKeycloak(kc, "https://id.example.test/realms/matura")
		if err := s.EnableAssistant(context.Background(), api.AssistantConfig{Development: true, Build: (&modelBox{}).build,
			KeepAlive: time.Second, Poll: time.Second}); err != nil {
			t.Fatal(err)
		}
	})
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	op.must(http.StatusOK, "PATCH", "/admin/v1/assistant", map[string]any{"enabled": true, "provider": "fake",
		"label": "Model: a test double", "tenant_default": "on"})
	return op, server
}

// TestEveryTenantRouteIsTheTenants (TN-4): on every route of an organisation, the owner of another one gets 404, and
// that one's agent 403 token-tenant-mismatch. The agent's answer comes from the check of the tenant alone, so it also
// shows that the 404 is not that of a record that happens to be missing.
func TestEveryTenantRouteIsTheTenants(t *testing.T) {
	op, server := walkServer(t)
	alice := client{t: t, srv: op.srv, user: ids.New()}
	bob := client{t: t, srv: op.srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	globex := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+acme+"/apps/devflow", nil)
	wid := alice.must(http.StatusOK, "GET", "/v1/tenants/"+acme+"/workspaces", nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	agentID := bob.must(http.StatusCreated, "POST", "/v1/tenants/"+globex+"/agents",
		map[string]any{"kind": "agent", "name": "Bot"})["id"].(string)
	agent := devToken{t: t, srv: op.srv.URL, sub: uuid.MustParse(agentID), tid: globex}

	// the assistant is for people: an agent is refused before the tenant is looked at
	people := map[string]bool{
		"GET /v1/tenants/{tid}/assistant/conversations":                       true,
		"POST /v1/tenants/{tid}/assistant/conversations":                      true,
		"DELETE /v1/tenants/{tid}/assistant/conversations":                    true,
		"GET /v1/tenants/{tid}/assistant/conversations/{id}":                  true,
		"DELETE /v1/tenants/{tid}/assistant/conversations/{id}":               true,
		"POST /v1/tenants/{tid}/assistant/conversations/{id}/turns":           true,
		"POST /v1/tenants/{tid}/assistant/conversations/{id}/turn:stop":       true,
		"GET /v1/tenants/{tid}/assistant/conversations/{id}/options":          true,
		"POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks":           true,
		"POST /v1/tenants/{tid}/assistant/conversations/{id}/tasks/{form_id}": true,
		"POST /v1/tenants/{tid}/assistant/actions/{id}":                       true,
		"POST /v1/tenants/{tid}/assistant/actions:confirm":                    true,
	}

	value := func(param string) string {
		switch param {
		case "{tid}":
			return acme
		case "{uid}":
			return alice.user.String()
		case "{wid}":
			return wid
		case "{app}":
			return "devflow"
		case "{service}":
			return "main"
		case "{domain}":
			return "acme.example"
		}
		return uuid.Nil.String()
	}
	tried := 0
	walked := map[string]bool{}
	for _, pattern := range server.Routes() {
		if _, path, _ := strings.Cut(pattern, " "); !strings.HasPrefix(path, "/v1/tenants/{tid}") {
			continue
		}
		walked[pattern] = true
		method, paths := walkPaths(pattern, value)
		for _, path := range paths {
			tried++
			body := walkBody(method, pattern)
			if code, out := bob.do(method, path, body); code != http.StatusNotFound || out["type"] != "urn:matura:problem:not-found" {
				t.Errorf("%s as another organisation's owner: %d, want 404 (%v)", pattern, code, out)
			}
			want := "token-tenant-mismatch"
			if people[pattern] {
				want = "forbidden"
			}
			if code, out := agent.do(method, path, body); code != http.StatusForbidden || out["type"] != "urn:matura:problem:"+want {
				t.Errorf("%s as another organisation's agent: %d, want 403 %s (%v)", pattern, code, want, out)
			}
		}
	}
	if tried < 120 {
		t.Fatalf("only %d requests", tried)
	}
	for pattern := range people {
		if !walked[pattern] {
			t.Errorf("the exception %q is no route", pattern)
		}
	}
	if got := alice.must(http.StatusOK, "GET", "/v1/tenants/"+acme, nil); got["name"] != "Acme" || got["status"] != "active" {
		t.Fatalf("acme changed: %v", got)
	}
}

// TestEveryOperatorRouteIsTheOperators: whoever is not an operator gets 403 on every route under /admin/v1.
func TestEveryOperatorRouteIsTheOperators(t *testing.T) {
	op, server := walkServer(t)
	alice := client{t: t, srv: op.srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	tried := 0
	for _, pattern := range server.Routes() {
		if _, path, _ := strings.Cut(pattern, " "); !strings.HasPrefix(path, "/admin/v1/") {
			continue
		}
		method, paths := walkPaths(pattern, func(param string) string {
			switch param {
			case "{tid}":
				return acme
			case "{app}", "{slug}":
				return "devflow"
			}
			return uuid.Nil.String()
		})
		for _, path := range paths {
			tried++
			if code, out := alice.do(method, path, walkBody(method, pattern)); code != http.StatusForbidden {
				t.Errorf("%s as an organisation's owner: %d, want 403 (%v)", pattern, code, out)
			}
		}
	}
	if tried < 90 {
		t.Fatalf("only %d requests", tried)
	}
}

// TestEveryAppRouteIsTheApps: an app's client gets 404 on every route of another app, and so does a person.
func TestEveryAppRouteIsTheApps(t *testing.T) {
	op, server := walkServer(t)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	secret := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})["secret"].(string)
	alice := client{t: t, srv: op.srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	for _, app := range []string{"devflow", "notes"} {
		alice.must(http.StatusOK, "PUT", "/v1/tenants/"+acme+"/apps/"+app, nil)
	}
	tried := 0
	for _, pattern := range server.Routes() {
		if _, path, _ := strings.Cut(pattern, " "); !strings.HasPrefix(path, "/v1/apps/{app}/") {
			continue
		}
		method, paths := walkPaths(pattern, func(param string) string {
			switch param {
			case "{tid}":
				return acme
			case "{app}":
				return "devflow"
			case "{service}":
				return "main"
			}
			return uuid.Nil.String()
		})
		for _, path := range paths {
			tried++
			req := (client{t: t, srv: op.srv}).request(method, path, walkBody(method, pattern))
			req.SetBasicAuth("notes", secret)
			if code, out := send(t, req); code != http.StatusNotFound {
				t.Errorf("%s with another app's secret: %d, want 404 (%v)", pattern, code, out)
			}
			if code, out := alice.do(method, path, walkBody(method, pattern)); code != http.StatusNotFound {
				t.Errorf("%s as a person: %d, want 404 (%v)", pattern, code, out)
			}
		}
	}
	if tried < 25 {
		t.Fatalf("only %d requests", tried)
	}
}

func send(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}
