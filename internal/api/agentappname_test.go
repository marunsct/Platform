// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAgentTokenNamesAppBySlug: the app a token request names is found by its client id or a resource, and only when
// no app answers to the name by those, by the slug of an app the agent holds a role in. The token's audience is the
// app's client id either way.
func TestAgentTokenNamesAppBySlug(t *testing.T) {
	srv, _ := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	register := func(slug, clientID string) {
		t.Helper()
		op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, map[string]any{"slug": slug, "name": slug, "client_id": clientID,
			"auth":        map[string]any{"redirect_uris": []string{"http://localhost:7777/cb"}, "public_client": true},
			"permissions": []map[string]any{{"name": "note.read"}}, "roles": []map[string]any{{"name": "reader", "permissions": []string{"note.read"}}},
			"default_role": "reader", "tenancy": map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}}})
	}
	alice := client{t: t, srv: srv, user: ids.New()}
	base := "/v1/tenants/" + alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	apps := map[string]string{"notes": "notes-web", "wiki": "wiki-web", "ledger": "books", "books": "books-web"}
	for slug, clientID := range apps { // the client id of ledger is the slug of books
		register(slug, clientID)
		alice.must(http.StatusOK, "PUT", base+"/apps/"+slug, nil)
	}
	newAgent := func(slugs ...string) func(string) (int, map[string]any) {
		grants := []map[string]any{}
		for _, s := range slugs {
			grants = append(grants, map[string]any{"app": s, "role": "reader"})
		}
		ag := alice.must(http.StatusCreated, "POST", base+"/agents", map[string]any{"kind": "agent", "name": "Bot", "grants": grants})
		return func(app string) (int, map[string]any) {
			return tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": uuid.MustParse(ag["id"].(string)),
				"client_id": ag["client_id"], "audience": app})
		}
	}
	gets := func(ask func(string) (int, map[string]any), app, aud string, roles int) {
		t.Helper()
		if code, c := ask(app); code != http.StatusOK || c["aud"] != aud || len(c["roles"].([]any)) != roles {
			t.Errorf("%s: %d %v, want audience %s with %d roles", app, code, c, aud, roles)
		}
	}
	refused := func(ask func(string) (int, map[string]any), app string) {
		t.Helper()
		if code, c := ask(app); code != http.StatusForbidden || c["error_description"] != "unknown_audience" {
			t.Errorf("%s: %d %v, want unknown_audience", app, code, c)
		}
	}

	ask := newAgent("notes", "books")
	gets(ask, "notes", "notes-web", 1)
	gets(ask, "notes-web", "notes-web", 1)
	refused(ask, "wiki") // it holds no role there
	refused(ask, "nothing")

	// "books" is ledger's client id, whatever the agent holds: the app of that slug is asked for by its client id
	gets(ask, "books", "books", 0)
	gets(ask, "books-web", "books-web", 1)
	gets(newAgent("books", "ledger"), "books", "books", 1)
	gets(newAgent("ledger"), "ledger", "books", 1)
}
