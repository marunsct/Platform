// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestAppTokenReadsItsUsersOrganisationsOnly: an app may read GET /v1/me/tenants with its own user's token, which
// answers for that app and that user; the same token is refused on every other route (technical specification §6).
func TestAppTokenReadsItsUsersOrganisationsOnly(t *testing.T) {
	// the data is made through a maturad in development authentication; the tokens are verified by a second one that
	// shares its database
	dev, st, keys := setupFull(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://id.example.test/realms/matura"
	server := api.New(st, api.JWTAuthenticator{Keyfunc: func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
		Issuer: issuer, Audience: "matura-api", OperatorRole: "matura-operator"}, keys,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.EnableInternal(internalToken)
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)

	op := client{t: t, srv: dev, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	alice := client{t: t, srv: dev, user: ids.New()}
	sam := client{t: t, srv: dev, user: ids.New()}
	sam.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := map[string]string{}
	for _, slug := range []string{"acme", "noapp", "stranger"} {
		tid[slug] = alice.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": slug, "name": strings.ToUpper(slug[:1]) + slug[1:] + " Ltd"})["id"].(string)
		if slug != "noapp" {
			alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid[slug]+"/apps/devflow", nil)
		}
		if slug != "stranger" {
			alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid[slug]+"/members",
				map[string]any{"user_id": sam.user})
		}
	}

	sign := func(mod func(jwt.MapClaims)) string {
		c := jwt.MapClaims{"iss": issuer, "aud": "devflow", "azp": "devflow", "typ": "Bearer", "sub": sam.user.String(),
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "tid": tid["acme"],
			"realm_access": map[string]any{"roles": []string{"matura-operator"}}}
		if mod != nil {
			mod(c)
		}
		s, err := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	call := func(token, method, path string) (int, map[string]any, string) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return res.StatusCode, out, string(raw)
	}
	list := func(token, query string, want ...string) {
		t.Helper()
		code, out, raw := call(token, "GET", "/v1/me/tenants"+query)
		if code != http.StatusOK {
			t.Fatalf("GET /v1/me/tenants%s: %d %s", query, code, raw)
		}
		wantChoices(t, "app token "+query, out, want...)
		if strings.Contains(raw, "stranger") || strings.Contains(raw, "Stranger") || strings.Contains(raw, tid["stranger"]) {
			t.Errorf("%s names an organisation the person is not in: %s", query, raw)
		}
		for _, it := range out["items"].([]any) {
			m := it.(map[string]any)
			if _, has := m["app_enabled"]; !has {
				t.Errorf("%s: no app_enabled: %v", query, it)
			}
			// nothing of a tenant's record beyond what a chooser shows
			for k := range m {
				if !slices.Contains([]string{"id", "slug", "name", "status", "tenant_role", "last_used", "app_enabled",
					"selectable", "reason", "requires_mfa"}, k) {
					t.Errorf("%s: an app is told %q: %v", query, k, m)
				}
			}
		}
	}

	// the person's own sign-in to maturad still gets the whole record
	whole := sam.must(http.StatusOK, "GET", "/v1/me/tenants", nil)["items"].([]any)[0].(map[string]any)
	if _, plan := whole["plan"]; !plan || whole["support_access"] == nil {
		t.Errorf("maturad's own list lost fields: %v", whole)
	}

	mine := sign(nil)
	// the app is the token's, named or not
	for _, q := range []string{"", "?app=devflow"} {
		list(mine, q, "acme", "noapp no app_not_enabled")
	}
	list(mine, "?q=stranger")
	list(mine, "?q=noa", "noapp no app_not_enabled")
	// an audience list and a client that is not the app's own: the app among the audiences
	list(sign(func(c jwt.MapClaims) { c["aud"], c["azp"] = []string{"account", "devflow"}, "something-else" }), "",
		"acme", "noapp no app_not_enabled")
	// it cannot ask about another app, whether that exists or not
	for _, name := range []string{"agentcanvas", "nope"} {
		if code, _, raw := call(mine, "GET", "/v1/me/tenants?app="+name); code != http.StatusForbidden {
			t.Errorf("app=%s: %d %s", name, code, raw)
		}
	}
	// reading with an app's token changes nothing about the account
	if u := sam.must(http.StatusOK, "GET", "/v1/me", nil)["user"].(map[string]any); u["email"] == "" {
		t.Errorf("the app's token emptied the profile: %v", u)
	}

	// an agent acting for the person learns of its token's organisation only, as with maturad's own audience
	agent := ids.New()
	if _, err := st.UpsertUser(context.Background(), store.UserProfile{ID: agent}); err != nil {
		t.Fatal(err)
	}
	delegated := sign(func(c jwt.MapClaims) {
		c["act"] = map[string]any{"sub": agent.String(), "kind": "agent", "client_id": "agent-x"}
		c["azp"] = "agent-x"
	})
	// every other route refuses it
	routes := server.Routes()
	tried := 0
	for _, pattern := range routes {
		method, path, _ := strings.Cut(pattern, " ")
		if !strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/admin/v1/") &&
			!strings.HasPrefix(path, "/scim/") && !strings.HasPrefix(path, "/internal/") {
			continue
		}
		// the second and the fourth are public, the third a CORS preflight, which carries no token
		if pattern == "GET /v1/me/tenants" || pattern == "GET /v1/sso/discover" || pattern == "OPTIONS /v1/portal/" ||
			pattern == "GET /v1/launch" {
			continue
		}
		for strings.Contains(path, "{") {
			i, j := strings.Index(path, "{"), strings.Index(path, "}")
			value := uuid.Nil.String()
			if path[i:j+1] == "{tid}" || path[i:j+1] == "{tenantId}" {
				value = tid["acme"]
			}
			path = path[:i] + value + path[j+1:]
		}
		tried++
		if code, _, raw := call(mine, method, path); code != http.StatusUnauthorized {
			t.Errorf("%s with an app's token: %d %s", pattern, code, raw)
		}
	}
	if tried < 100 {
		t.Fatalf("only %d routes tried", tried)
	}
	// nor the same path with another method, or a path near it
	for _, c := range [][2]string{{"HEAD", "/v1/me/tenants"}, {"POST", "/v1/me/tenants"}, {"DELETE", "/v1/me/tenants"},
		{"GET", "/v1/me/tenants/"}, {"GET", "/v1/me"}, {"GET", "/v1/me/export"}} {
		if code, _, raw := call(mine, c[0], c[1]); code != http.StatusUnauthorized {
			t.Errorf("%s %s with an app's token: %d %s", c[0], c[1], code, raw)
		}
	}

	// tokens that are not an active app's access token for this realm
	for name, token := range map[string]string{
		"ID token":                         sign(func(c jwt.MapClaims) { c["typ"] = "ID" }),
		"refresh token":                    sign(func(c jwt.MapClaims) { c["typ"] = "Refresh" }),
		"expired":                          sign(func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }),
		"no expiry":                        sign(func(c jwt.MapClaims) { delete(c, "exp") }),
		"another issuer":                   sign(func(c jwt.MapClaims) { c["iss"] = "https://evil.test" }),
		"unknown audience":                 sign(func(c jwt.MapClaims) { c["aud"] = "nope" }),
		"no audience":                      sign(func(c jwt.MapClaims) { delete(c, "aud") }),
		"azp only":                         sign(func(c jwt.MapClaims) { c["aud"] = "account" }),
		"app's slug but not its client id": sign(func(c jwt.MapClaims) { c["aud"] = "DevFlow" }),
		"unsigned":                         mine[:strings.LastIndex(mine, ".")+1],
	} {
		if code, _, raw := call(token, "GET", "/v1/me/tenants"); code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}

	list(delegated, "", "acme")
	list(sign(func(c jwt.MapClaims) { c["kind"] = "agent" }), "", "acme")
	list(sign(func(c jwt.MapClaims) { c["kind"] = "agent"; delete(c, "tid") }), "")

	// a person Matura does not know, then a deactivated one and a revoked token
	if code, _, raw := call(sign(func(c jwt.MapClaims) { c["sub"] = ids.New().String() }), "GET", "/v1/me/tenants"); code != http.StatusForbidden {
		t.Errorf("unknown person: %d %s", code, raw)
	}
	op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+sam.user.String(), map[string]any{"status": "deactivated"})
	time.Sleep(1100 * time.Millisecond) // the other maturad's revocation list
	if code, _, raw := call(sign(func(c jwt.MapClaims) { c["iat"] = time.Now().Add(time.Hour).Unix() }), "GET", "/v1/me/tenants"); code != http.StatusForbidden {
		t.Errorf("deactivated: %d %s", code, raw)
	}
	op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+sam.user.String(), map[string]any{"status": "active"})
	op.must(http.StatusNoContent, "POST", "/admin/v1/users/"+sam.user.String()+":revoke-tokens", nil)
	time.Sleep(1100 * time.Millisecond)
	if code, out, raw := call(mine, "GET", "/v1/me/tenants"); code != http.StatusUnauthorized ||
		out["type"] != "urn:matura:problem:token-revoked" {
		t.Errorf("revoked: %d %s", code, raw)
	}
	later := sign(func(c jwt.MapClaims) { c["iat"] = time.Now().Add(10 * time.Second).Unix() })
	list(later, "", "acme", "noapp no app_not_enabled")
}
