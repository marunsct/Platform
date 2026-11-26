// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
)

// TestSSOOnly: when a tenant requires single sign-on, Keycloak is told to refuse every other way in for addresses in
// the tenant's verified domains, except for its owners (break-glass), who need a second factor and are audited (TS13).
func TestSSOOnly(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	owner := client{t: t, srv: srv, user: ids.New()} // owner@..., break-glass
	admin := client{t: t, srv: srv, user: ids.New()}
	member := client{t: t, srv: srv, user: ids.New()}
	gina := client{t: t, srv: srv, user: ids.New()}
	for _, c := range []client{admin, member} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	acme := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})
	aid := acme["id"].(string)
	base := "/v1/tenants/" + aid + "/sso"
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/members", map[string]any{"user_id": admin.user, "tenant_role": "admin"})
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/members", map[string]any{"user_id": member.user})
	globex := gina.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})

	check := func(user uuid.UUID, email, method string) (int, map[string]any) {
		t.Helper()
		body := map[string]any{"email": email, "method": method}
		if user != uuid.Nil {
			body["user_id"] = user
		}
		return internalCall(t, srv.URL, "/internal/v1/sign-in-policy", body)
	}
	allowed := func(user uuid.UUID, email, method string, mfa, breakGlass bool) {
		t.Helper()
		code, out := check(user, email, method)
		if code != 200 || out["mfa_required"] != mfa || out["break_glass"] != breakGlass {
			t.Errorf("%s by %s: %d %v, want allowed with mfa %v, break-glass %v", method, email, code, out, mfa, breakGlass)
		}
	}
	refused := func(user uuid.UUID, email, method string) {
		t.Helper()
		if code, out := check(user, email, method); code != 403 || out["error_description"] != "sso_required" {
			t.Errorf("%s by %s: %d %v, want sso_required", method, email, code, out)
		}
	}

	owner.must(http.StatusNotFound, "PATCH", base, map[string]any{"sso_only": true}) // no connection yet
	verifyDomain(t, owner, dns, aid, "acme.test")
	fake.Lock()
	fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login.acme.test/", "authorizationUrl": "https://login.acme.test/authorize",
		"tokenUrl": "https://login.acme.test/token", "jwksUrl": "https://login.acme.test/jwks"}
	fake.Unlock()
	c := owner.must(http.StatusCreated, "POST", base, map[string]any{"protocol": "oidc",
		"discovery_url": "https://login.acme.test/", "client_id": "matura", "client_secret": "s3cret-value"})
	if c["sso_only"] != false {
		t.Fatalf("a new connection requires nothing: %v", c)
	}
	allowed(member.user, "member@acme.test", "password", false, false)

	member.must(http.StatusForbidden, "PATCH", base, map[string]any{"sso_only": true})
	gina.must(http.StatusNotFound, "PATCH", base, map[string]any{"sso_only": true})
	owner.must(http.StatusUnprocessableEntity, "PATCH", base, map[string]any{})
	// a realm without the flows that ask maturad would enforce nothing
	fake.Lock()
	flows := fake.Flows
	fake.Flows = []string{"matura browser", "matura post broker login"}
	fake.Unlock()
	if code, out := owner.do("PATCH", base, map[string]any{"sso_only": true}); code != 422 ||
		out["type"] != "https://matura.dev/problems/realm-outdated" {
		t.Fatalf("outdated realm: %d %v", code, out)
	}
	fake.Lock()
	fake.Flows = flows
	fake.Unlock()
	admin.must(http.StatusForbidden, "PATCH", base, map[string]any{"sso_only": true})
	on := owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": true})
	if on["sso_only"] != true || on["version"] == c["version"] {
		t.Fatalf("enabled: %v", on)
	}
	if again := owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": true}); again["version"] != on["version"] {
		t.Fatalf("no change keeps the version: %v", again)
	}

	for _, method := range []string{"password", "social", "reset", "direct_grant"} {
		refused(member.user, "member@acme.test", method)
		refused(admin.user, "Admin@ACME.test", method) // an admin is not a break-glass account
		refused(gina.user, "gina@acme.test", method)   // another tenant's owner with an address in the domain
	}
	refused(uuid.Nil, "newcomer@acme.test", "registration")
	// the owner keeps the password and the forgotten-password link, with a second factor; nothing else
	allowed(owner.user, "owner@acme.test", "password", true, true)
	allowed(owner.user, "owner@acme.test", "reset", true, true)
	refused(owner.user, "owner@acme.test", "social")
	refused(owner.user, "owner@acme.test", "direct_grant")
	refused(uuid.Nil, "owner@acme.test", "registration")
	// other domains are untouched, and MFA follows the tenant policy
	allowed(member.user, "member@home.test", "password", false, false)
	allowed(uuid.Nil, "someone@home.test", "registration", false, false)
	gina.must(http.StatusOK, "PUT", "/v1/tenants/"+globex["id"].(string)+"/security-policy", map[string]any{"require_mfa": true})
	allowed(gina.user, "gina@globex.test", "social", true, false)

	if code, _ := check(member.user, "member@acme.test", "carrier-pigeon"); code != 400 {
		t.Errorf("unknown method: %d", code)
	}
	if code, _ := check(uuid.Nil, "member@acme.test", "password"); code != 400 {
		t.Errorf("password without a user: %d", code)
	}

	// each break-glass use is in the tenant's audit log
	events := owner.must(http.StatusOK, "GET", "/v1/tenants/"+aid+"/audit?action=sso.break_glass", nil)["items"].([]any)
	if len(events) != 2 {
		t.Fatalf("break-glass events: %v", events)
	}
	if e := events[0].(map[string]any); e["actor"].(map[string]any)["id"] != owner.user.String() {
		t.Fatalf("event: %v", e)
	}

	// a suspended organisation cannot be signed in to through its IdP, so it requires nothing
	owner.asOperator().must(http.StatusOK, "POST", "/admin/v1/tenants/"+aid+":suspend", map[string]any{"reason": "unpaid"})
	allowed(member.user, "member@acme.test", "password", false, false)
	owner.asOperator().must(http.StatusOK, "POST", "/admin/v1/tenants/"+aid+":resume", nil)
	refused(member.user, "member@acme.test", "password")

	owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": false})
	allowed(member.user, "member@acme.test", "password", false, false)
}
