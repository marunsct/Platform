// SPDX-License-Identifier: Apache-2.0

package keycloak_test

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/keycloak"
)

// TestRefreshAfterAnOutageAgainstKeycloak: while maturad is away a refresh is answered 503, and the refresh token still
// works when it is back, though the realm takes each one only once. docs/guide/sizing.md and the sign-in kits, which
// keep the session at a 503, count on it. It serves maturad's place at MATURA_TEST_KEYCLOAK_MATURA_ADDR.
func TestRefreshAfterAnOutageAgainstKeycloak(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MATURA_TEST_KEYCLOAK_URL"), "/")
	addr := os.Getenv("MATURA_TEST_KEYCLOAK_MATURA_ADDR")
	if base == "" || addr == "" {
		t.Skip("needs MATURA_TEST_KEYCLOAK_URL and MATURA_TEST_KEYCLOAK_MATURA_ADDR")
	}
	var away atomic.Bool
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen on %s: %v", addr, err)
	}
	maturad := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away.Load() || r.URL.Path != "/internal/v1/token-context" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"tid": "0b0e7a52-5b1c-4c39-9f0c-6a1f5f0f3b11", "tenant": "acme", "kind": "human"}`)
	}))
	maturad.Listener.Close()
	maturad.Listener = ln
	maturad.Start()
	t.Cleanup(maturad.Close)

	adm, export := masterAdmin(t, base), realmExport(t)
	realm := "matura-it-" + randomHex(4)
	rep := map[string]any{"realm": realm, "enabled": true,
		"clients": []any{map[string]any{"clientId": "it-app", "enabled": true, "publicClient": true,
			"directAccessGrantsEnabled": true, "standardFlowEnabled": false,
			"protocolMappers": []any{map[string]any{"name": "matura", "protocol": "openid-connect",
				"protocolMapper": keycloak.MapperID, "config": map[string]string{}}}}},
		"users": []any{map[string]any{"username": "ana@acme.test", "email": "ana@acme.test", "emailVerified": true,
			"enabled": true, "firstName": "Ana", "lastName": "Test",
			"credentials": []any{map[string]any{"type": "password", "value": "ana-password-123", "temporary": false}}}}}
	for _, k := range []string{"accessTokenLifespan", "ssoSessionIdleTimeout", "revokeRefreshToken", "refreshTokenMaxReuse"} {
		if export[k] == nil {
			t.Fatalf("keycloak/realm/matura-realm.json has no %s", k)
		}
		rep[k] = export[k]
	}
	adm.call(t, "POST", "/admin/realms", rep, nil, http.StatusCreated)
	t.Cleanup(func() { adm.call(t, "DELETE", "/admin/realms/"+realm, nil, nil, http.StatusNoContent) })

	type answer struct {
		status      int
		Access      string `json:"access_token"`
		Refresh     string `json:"refresh_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	ask := func(form url.Values) (a answer) {
		t.Helper()
		form.Set("client_id", "it-app")
		res, err := http.PostForm(base+"/realms/"+realm+"/protocol/openid-connect/token", form)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if err := json.NewDecoder(res.Body).Decode(&a); err != nil {
			t.Fatalf("%d: %v", res.StatusCode, err)
		}
		a.status = res.StatusCode
		return a
	}
	refresh := func(token string) answer {
		t.Helper()
		return ask(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}})
	}

	first := ask(url.Values{"grant_type": {"password"}, "username": {"ana@acme.test"}, "password": {"ana-password-123"}})
	if first.status != http.StatusOK || first.Refresh == "" {
		t.Fatalf("sign-in: %d %s %s", first.status, first.Error, first.Description)
	}
	away.Store(true)
	time.Sleep(6 * time.Second) // the extension keeps maturad's answer for five
	for range 2 {               // the kits ask again at each request
		if a := refresh(first.Refresh); a.status != http.StatusServiceUnavailable || a.Error != "temporarily_unavailable" {
			t.Fatalf("a refresh while maturad is away: %d %s %s", a.status, a.Error, a.Description)
		}
	}
	away.Store(false)
	second := refresh(first.Refresh)
	if second.status != http.StatusOK || second.Access == "" {
		t.Fatalf("the same refresh token when maturad is back: %d %s %s", second.status, second.Error, second.Description)
	}
	if a := refresh(first.Refresh); a.Error != "invalid_grant" { // it had not been used up before
		t.Fatalf("its second use: %d %s %s", a.status, a.Error, a.Description)
	}
}
