// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/portal"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/social"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

func socialLogin(t *testing.T, srv string, body map[string]any) (int, map[string]any) {
	t.Helper()
	return internalCall(t, srv, "/internal/v1/social-login", body)
}

func socialAllowed(t *testing.T, srv string, why string, body map[string]any) {
	t.Helper()
	if code, out := socialLogin(t, srv, body); code != http.StatusOK {
		t.Errorf("%s: %d %v, want allowed", why, code, out)
	}
}

func socialRefused(t *testing.T, srv string, why, want, says string, body map[string]any) {
	t.Helper()
	code, out := socialLogin(t, srv, body)
	if code != http.StatusForbidden || out["error"] != "access_denied" || out["error_description"] != want {
		t.Errorf("%s: %d %v, want %s", why, code, out, want)
		return
	}
	if d, _ := out["detail"].(string); !strings.Contains(d, says) {
		t.Errorf("%s: the page says %q, want it to say %q", why, d, says)
	}
}

// TestSocialLoginRules: the rules of a first sign-in with Google or GitHub, one case per row of access features §2.3.
func TestSocialLoginRules(t *testing.T) {
	srv := setup(t)
	open := func(email string) map[string]any {
		return map[string]any{"provider": "google", "email": email, "registration_allowed": true}
	}

	socialRefused(t, srv.URL, "no address", "social_no_email", "GitHub account shows no email",
		map[string]any{"provider": "github", "email": "", "registration_allowed": true})
	socialRefused(t, srv.URL, "not an address", "social_no_email", "Google",
		map[string]any{"provider": "google", "email": "no-at-sign", "registration_allowed": true})

	unconfirmed := open("ann@acme.test")
	unconfirmed["account_exists"], unconfirmed["account_email_verified"] = true, false
	socialRefused(t, srv.URL, "an account that never confirmed its address", "account_unconfirmed",
		"Forgot password", unconfirmed)
	unconfirmed["registration_allowed"] = false
	socialRefused(t, srv.URL, "the same with registration closed", "account_unconfirmed", "then add Google",
		unconfirmed)

	confirmed := open("ann@acme.test")
	confirmed["account_exists"], confirmed["account_email_verified"] = true, true
	socialAllowed(t, srv.URL, "a confirmed account (Keycloak asks for proof of it)", confirmed)
	confirmed["registration_allowed"] = false
	socialAllowed(t, srv.URL, "a confirmed account with registration closed", confirmed)

	socialAllowed(t, srv.URL, "a new account where registration is open", open("new@acme.test"))

	closed := open("stranger@acme.test")
	closed["registration_allowed"] = false
	socialRefused(t, srv.URL, "a new account where registration is closed", "registration_closed",
		"Ask for an invitation", closed)
	closed["signup"] = "not-a-code"
	socialRefused(t, srv.URL, "a dead sign-up code", "registration_closed", "invitation", closed)

	if code, _ := socialLogin(t, srv.URL, map[string]any{"email": "x@acme.test"}); code != http.StatusBadRequest {
		t.Errorf("no provider: %d", code)
	}
}

// TestSocialLoginInvitationsAndSignupCodes: where registration is closed, an invitation for exactly the address, or a
// usable sign-up code, lets a first social sign-in make the account.
func TestSocialLoginInvitationsAndSignupCodes(t *testing.T) {
	srv := setup(t)
	o := newSignupOrg(t, srv)
	invited := "invited-" + ids.New().String()[:8] + "@example.test"
	o.owner.must(http.StatusCreated, "POST", "/v1/tenants/"+o.tid+"/invitations", map[string]any{"email": invited})
	body := func(email string) map[string]any {
		return map[string]any{"provider": "google", "email": email, "registration_allowed": false}
	}
	socialAllowed(t, srv.URL, "an invited address", body(strings.ToUpper(invited)))
	socialRefused(t, srv.URL, "another address", "registration_closed", "invitation", body("other@example.test"))

	code := codeOf(t, o.link(o.owner, map[string]any{"label": "demo"}))
	withCode := body("demo-guest@example.test")
	withCode["signup"] = code
	socialAllowed(t, srv.URL, "a usable sign-up code", withCode)

	// the code stops working when its link ends
	for _, l := range o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)["items"].([]any) {
		o.owner.must(http.StatusOK, "DELETE", "/v1/tenants/"+o.tid+"/signup-links/"+l.(map[string]any)["id"].(string), nil)
	}
	socialRefused(t, srv.URL, "an ended link's code", "registration_closed", "invitation", withCode)
}

// TestSocialLoginSSOOnly: an address in a verified domain of an organisation with single sign-on only cannot make an
// account with Google or GitHub, owners' addresses included.
func TestSocialLoginSSOOnly(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	aid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	verifyDomain(t, owner, dns, aid, "acme.test")
	fake.Lock()
	fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login.acme.test/", "authorizationUrl": "https://login.acme.test/authorize",
		"tokenUrl": "https://login.acme.test/token", "jwksUrl": "https://login.acme.test/jwks"}
	fake.Unlock()
	base := "/v1/tenants/" + aid + "/sso"
	conn := owner.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "oidc",
		"discovery_url": "https://login.acme.test/", "client_id": "matura", "client_secret": "s3cret-value"})
	if alias, _ := conn["alias"].(string); social.Reserved(alias) || !strings.HasPrefix(alias, "t-") {
		t.Fatalf("an organisation's provider took alias %q", alias)
	}
	socialAllowed(t, srv.URL, "single sign-on that is not 'only'", map[string]any{"provider": "google",
		"email": "new@acme.test", "registration_allowed": true})
	owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": true})
	for _, email := range []string{"new@acme.test", "Owner@ACME.test"} {
		for _, exists := range []bool{false, true} {
			socialRefused(t, srv.URL, email, "sso_required", "single sign-on", map[string]any{"provider": "github",
				"email": email, "account_exists": exists, "account_email_verified": true, "registration_allowed": true})
		}
	}
	socialAllowed(t, srv.URL, "another domain", map[string]any{"provider": "google", "email": "someone@home.test",
		"registration_allowed": true})
}

// TestSocialProvidersAreReported: the reconciler's outcome reaches GET /admin/v1/stats, the portal's config and the
// join page's preview, and no secret reaches the log.
func TestSocialProvidersAreReported(t *testing.T) {
	pool := testdb.New(t)
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	fake := keycloaktest.New(t)
	fake.MaskSecrets = true
	fake.Flows = append(fake.Flows, social.FirstLoginFlow, social.PostLoginFlow)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	var logs syncBuffer
	server := api.New(store.New(pool), api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(&logs, nil)))
	server.EnableInternal(internalToken)
	server.SetKeycloak(kc, "https://id.example.test/realms/matura")
	const secret = "GOCSPX-api-test-secret-value"
	server.SetSocial(api.SocialSettings{Google: api.SocialProvider{ClientID: "g.apps", ClientSecret: secret}})
	server.SetPortal(portal.Config{Auth: "oidc", Issuer: "https://id.example.test/realms/matura", ClientID: "matura-console"})
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	op := client{t: t, srv: srv, user: ids.New(), op: true}

	configSocial := func() []any {
		res, err := http.Get(srv.URL + "/portal/config.json")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if out["client_id"] != "matura-console" {
			t.Fatalf("config.json lost its fields: %v", out)
		}
		s, _ := out["social"].([]any)
		return s
	}
	if got := op.must(http.StatusOK, "GET", "/admin/v1/stats", nil)["social"]; got.(map[string]any)["google"] != "off" {
		t.Fatalf("before the reconciler: %v", got)
	}
	if s := configSocial(); len(s) != 0 {
		t.Fatalf("config.json before the reconciler: %v", s)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { server.RunSocial(ctx, nil); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Contains(configSocial(), any("google")) {
		if time.Now().After(deadline) {
			t.Fatalf("google never on: %v", op.must(http.StatusOK, "GET", "/admin/v1/stats", nil))
		}
		time.Sleep(20 * time.Millisecond)
	}
	stats := op.must(http.StatusOK, "GET", "/admin/v1/stats", nil)["social"].(map[string]any)
	if stats["google"] != "on" || stats["github"] != "off" {
		t.Fatalf("stats: %v", stats)
	}
	if s := configSocial(); len(s) != 1 {
		t.Fatalf("config.json lists %v", s)
	}
	res, err := http.Get(srv.URL + "/invitations/accept")
	if err != nil {
		t.Fatal(err)
	}
	page := new(bytes.Buffer)
	_, _ = page.ReadFrom(res.Body)
	res.Body.Close()
	if !strings.Contains(page.String(), `"social":["google"]`) {
		t.Fatalf("the accept page is not told about Google")
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(page.String(), secret) {
		t.Fatal("the secret leaked into the log or the accept page")
	}
}

// syncBuffer is a log that the reconciler's goroutine writes while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
