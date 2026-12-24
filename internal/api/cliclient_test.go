// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// signInClients are the clients of the installation itself that people sign in to: the portal's, and the command
// line's. maturad treats their tokens alike.
var signInClients = []string{"matura-console", store.CLIClientID}

// TestCommandLineTokensCountAsThePortals: a token of the command line's client is taken where the portal's is, on the
// same terms (audience, a person's session, the operator role, the second factor), and nowhere else.
func TestCommandLineTokensCountAsThePortals(t *testing.T) {
	if store.CLIClientID != "matura-cli" {
		t.Fatalf("the realm file's client is matura-cli, not %q", store.CLIClientID)
	}
	s := setupJWT(t)
	for _, azp := range signInClients {
		t.Run(azp, func(t *testing.T) {
			s := s
			s.t = t
			sub := ids.New()
			as := func(more ...map[string]any) string {
				return s.token(append([]map[string]any{person(sub, "op-"+azp), {"azp": azp}}, more...)...)
			}
			if me := s.call(http.StatusOK, as(operatorRole), "GET", "/v1/me", nil); me["operator"] != true {
				t.Errorf("an operator with a second factor: %v", me)
			}
			s.call(http.StatusOK, as(operatorRole), "GET", "/admin/v1/stats", nil)
			s.call(http.StatusOK, as(operatorRole), "GET", "/admin/v1/operator-tokens", nil)

			// the second factor is asked of it too, and the role, and a person's own session
			for name, c := range map[string]struct {
				token, problem string
			}{
				"no second factor":   {as(operatorRole, map[string]any{"acr": "1"}), "operator-second-factor-required"},
				"no acr":             {as(operatorRole, map[string]any{"acr": nil}), "operator-second-factor-required"},
				"not an operator":    {as(), "operator-only"},
				"no sign-in session": {as(operatorRole, map[string]any{"sid": nil}), "operator-service-account"},
			} {
				out := s.call(http.StatusForbidden, c.token, "GET", "/admin/v1/stats", nil)
				if out["type"] != "urn:matura:problem:"+c.problem {
					t.Errorf("%s: %v", name, out)
				}
			}

			// the client's name opens nothing: the audience must be maturad's, on every kind of route
			for name, aud := range map[string]any{"its own name": azp, "none": nil, "an app": []string{"notes", azp}} {
				token := as(operatorRole, map[string]any{"aud": aud})
				for _, path := range []string{"/v1/me", "/v1/me/tenants", "/admin/v1/stats", "/v1/portal/acme"} {
					if got, out := bearer(t, s.srv, token, "GET", path, nil); got != http.StatusUnauthorized {
						t.Errorf("audience %s, %s: %d %v", name, path, got, out)
					}
				}
			}
			for name, claims := range map[string]map[string]any{"an ID token": {"typ": "ID"}, "a refresh token": {"typ": "Refresh"},
				"another issuer": {"iss": "https://evil.example.test"}} {
				if got, out := bearer(t, s.srv, as(operatorRole, claims), "GET", "/v1/me", nil); got != http.StatusUnauthorized {
					t.Errorf("%s: %d %v", name, got, out)
				}
			}
		})
	}
}

// TestCommandLineClientIsMaturasOwn: no app may take the client, its token context is the portal client's (none), and a
// sign-in to it has no organisation to choose.
func TestCommandLineClientIsMaturasOwn(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	fake.Lock()
	for _, id := range signInClients {
		fake.Clients[id+"-uuid"] = map[string]any{"id": id + "-uuid", "clientId": id, "publicClient": true,
			"redirectUris": []any{"http://127.0.0.1/*"}, "attributes": map[string]any{}}
	}
	fake.Unlock()
	before := realm(fake)
	for i, id := range signInClients {
		code, out := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": ids.New(), "client_id": id})
		if code != http.StatusForbidden || out["error_description"] != "unknown_client" {
			t.Errorf("token context of %s: %d %v", id, code, out)
		}
		m := appManifestOf([]string{"app-one", "app-two"}[i], spa("https://app.example.test/*"))
		m["client_id"] = id
		if got := appliedClient(op, m, ""); got["state"] != "refused" || len(paths(got)) != 0 {
			t.Errorf("an app that calls its client %s: %v", id, got)
		}
	}
	if after := realm(fake); after != before {
		t.Fatalf("the realm changed:\n%s\n%s", before, after)
	}
}
