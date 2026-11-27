// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
)

// TestDirectAddNeedsAVerifiedDomain (D1): only operators, and tenants that verified the account's email domain, add
// an existing account without its consent; the refusal says nothing about whether there is an account.
func TestDirectAddNeedsAVerifiedDomain(t *testing.T) {
	srv, _, dns := setupIdentity(t)
	mallory := client{t: t, srv: srv, user: ids.New()}
	victim := client{t: t, srv: srv, user: ids.New()} // <x>@example.test, in no organisation
	victim.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := mallory.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "evil", "name": "Evil"})["id"].(string)
	members := "/v1/tenants/" + tid + "/members"

	var first map[string]any
	for _, body := range []map[string]any{
		{"email": emailOf(victim)}, {"email": "nobody@example.test"},
		{"user_id": victim.user}, {"user_id": ids.New()},
	} {
		out := mallory.must(http.StatusForbidden, "POST", members, body)
		if first == nil {
			first = out
		}
		if out["type"] != "https://matura.dev/problems/domain-not-verified" || out["detail"] != first["detail"] {
			t.Fatalf("%v: %v", body, out)
		}
	}
	if n := len(mallory.must(http.StatusOK, "GET", members, nil)["items"].([]any)); n != 1 {
		t.Fatalf("members: %d", n)
	}
	// an unverified claim to the domain is not enough
	d := mallory.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/domains", map[string]any{"domain": "example.test"})
	mallory.must(http.StatusForbidden, "POST", members, map[string]any{"user_id": victim.user})
	dns.set(d["record_name"].(string), d["record_value"].(string))
	mallory.must(http.StatusOK, "POST", "/v1/tenants/"+tid+"/domains/example.test:verify", nil)
	mallory.must(http.StatusUnprocessableEntity, "POST", members, map[string]any{"email": "nobody@example.test"})
	mallory.must(http.StatusForbidden, "POST", members, map[string]any{"email": "someone@elsewhere.test"})
	mallory.must(http.StatusCreated, "POST", members, map[string]any{"email": emailOf(victim)})
}

// TestGovernanceNeedsDomainOrCreation (S3): belonging to no other organisation does not let a tenant touch a
// member's sessions or second factors.
func TestGovernanceNeedsDomainOrCreation(t *testing.T) {
	srv, fake, _ := setupIdentity(t)
	mallory := client{t: t, srv: srv, user: ids.New()}
	victim := client{t: t, srv: srv, user: ids.New()}
	victim.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := mallory.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "evil", "name": "Evil"})["id"].(string)
	base := "/v1/tenants/" + tid
	// even a member added by email (here with the operator's right to) is not thereby governed
	mallory.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"email": emailOf(victim)})
	fake.AddSession(victim.user.String(), "198.51.100.1", "agentcanvas")
	fake.AddCredential(victim.user.String(), keycloak.CredentialOTP, "phone")
	m := base + "/members/" + victim.user.String()
	for _, call := range [][2]string{{"GET", m + "/sessions"}, {"POST", m + ":sign-out"}, {"POST", m + ":reset-mfa"}} {
		out := mallory.must(http.StatusForbidden, call[0], call[1], nil)
		if out["type"] != "https://matura.dev/problems/not-governed" {
			t.Fatalf("%v: %v", call, out)
		}
		// the victim belongs to this organisation alone: the reason given must be the true one
		detail, _ := out["detail"].(string)
		if strings.Contains(detail, "other organisations") || !strings.Contains(detail, "does not govern this account") {
			t.Fatalf("%v: the refusal says %q", call, detail)
		}
	}
	fake.Lock()
	if len(fake.Logouts) != 0 || len(fake.Credentials[victim.user.String()]) != 1 {
		t.Fatalf("the victim's account was touched: %v %v", fake.Logouts, fake.Credentials[victim.user.String()])
	}
	fake.Unlock()

	// an account the tenant created (temporary password) is governed, verified domain or not
	op := mallory.asOperator()
	made := op.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": "new@elsewhere.test",
		"delivery": "temp_password"})["account_id"].(string)
	if code, c := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": made, "client_id": "nope",
		"email": "new@elsewhere.test", "email_verified": true}); code != http.StatusForbidden {
		t.Fatalf("first sign-in: %d %v", code, c)
	}
	mallory.must(http.StatusNoContent, "POST", base+"/members/"+made+":sign-out", nil)
}

// TestSCIMDoesNotGovernForeignAccounts (S3): SCIM changes an account only while the tenant verified its domain or
// created it; a record left from earlier gives no hold over an account that has moved elsewhere.
func TestSCIMDoesNotGovernForeignAccounts(t *testing.T) {
	e := setupSCIM(t)
	kid := e.fake.AddAccount("linda@acme.test", "Linda", "L")
	e.scim.must(http.StatusCreated, "POST", "/Users", map[string]any{"userName": "linda@acme.test"})
	linda := client{t: t, srv: e.srv, user: uuid.MustParse(kid)} // now signs in with her own address
	linda.must(http.StatusOK, "GET", "/v1/me", nil)

	e.scim.must(http.StatusOK, "PUT", "/Users/"+kid, map[string]any{"userName": "linda@acme.test",
		"displayName": "Renamed", "name": map[string]any{"givenName": "Re", "familyName": "Named"},
		"emails": []any{map[string]any{"value": "linda@testuser.com", "primary": true}}})
	if a := e.fake.Account(kid); a["email"] != "linda@acme.test" || a["lastName"] == "Named" {
		t.Fatalf("keycloak account changed: %v", a)
	}
	if u := linda.must(http.StatusOK, "GET", "/v1/me", nil)["user"].(map[string]any); u["email"] != emailOf(linda) ||
		u["display_name"] == "Renamed" {
		t.Fatalf("profile changed: %v", u)
	}
	e.owner.must(http.StatusForbidden, "POST", "/v1/tenants/"+e.tid+"/members/"+kid+":sign-out", nil)
	e.scim.must(http.StatusNoContent, "DELETE", "/Users/"+kid, nil)
	e.fake.Lock()
	defer e.fake.Unlock()
	if slices.Contains(e.fake.Logouts, kid) {
		t.Fatal("a foreign account was signed out")
	}
}

// TestOnlyOwnersSetSupportAccess (S4): operators cannot open the door to themselves.
func TestOnlyOwnersSetSupportAccess(t *testing.T) {
	srv := setup(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	base := "/v1/tenants/" + alice.must(http.StatusCreated, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	setting := func() any { return alice.must(http.StatusOK, "GET", base, nil)["support_access"] }

	op.must(http.StatusForbidden, "PATCH", base, map[string]any{"support_access": "allowed"})
	op.must(http.StatusForbidden, "PATCH", base, map[string]any{"support_access": "allowed", "name": "Taken"})
	if got := alice.must(http.StatusOK, "GET", base, nil); got["support_access"] != "approval" || got["name"] != "Acme" {
		t.Fatalf("changed by an operator: %v", got)
	}
	op.must(http.StatusOK, "PATCH", base, map[string]any{"name": "Acme Inc"}) // operators still manage the record
	// an operator who is only an admin of the tenant is not an owner either
	op.must(http.StatusOK, "GET", "/v1/me", nil)
	alice.asOperator().must(http.StatusCreated, "POST", base+"/members",
		map[string]any{"user_id": op.user, "tenant_role": "admin"})
	op.must(http.StatusForbidden, "PATCH", base, map[string]any{"support_access": "allowed"})
	if got := setting(); got != "approval" {
		t.Fatalf("support_access: %v", got)
	}
	alice.must(http.StatusOK, "PATCH", base, map[string]any{"support_access": "off"})
	// an operator who is an owner decides as an owner
	alice.must(http.StatusOK, "PATCH", base+"/members/"+op.user.String(), map[string]any{"tenant_role": "owner"})
	op.must(http.StatusOK, "PATCH", base, map[string]any{"support_access": "approval"})
}

// TestTemporaryPasswordsNeedAVerifiedDomain (S9, D1): whoever creates an account knows its password, so a tenant
// does it only in domains it verified; operators may anywhere.
func TestTemporaryPasswordsNeedAVerifiedDomain(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	mallory := client{t: t, srv: srv, user: ids.New()}
	tid := mallory.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "evil", "name": "Evil"})["id"].(string)
	base := "/v1/tenants/" + tid
	fake.AddAccount("known@victim.test", "Known", "Person")
	accounts := func() int {
		fake.Lock()
		defer fake.Unlock()
		return len(fake.Accounts)
	}
	before := accounts()
	for _, email := range []string{"new@victim.test", "known@victim.test"} {
		out := mallory.must(http.StatusForbidden, "POST", base+"/invitations", map[string]any{"email": email,
			"delivery": "temp_password", "deliver_to": "mallory@evil.test"})
		if out["type"] != "https://matura.dev/problems/domain-not-verified" {
			t.Fatalf("%s: %v", email, out)
		}
	}
	if n := accounts(); n != before {
		t.Fatalf("accounts made: %d", n-before)
	}
	verifyDomain(t, mallory, dns, tid, "evil.test")
	mallory.must(http.StatusCreated, "POST", base+"/invitations",
		map[string]any{"email": "staff@evil.test", "delivery": "temp_password"})
	mallory.asOperator().must(http.StatusCreated, "POST", base+"/invitations",
		map[string]any{"email": "new@victim.test", "delivery": "temp_password"})
}

// TestUnverifiedEmailIdentifiesNobody (S9): an account that has not verified an address cannot accept its
// invitations, read them, be added by it, or be linked to it by SCIM.
func TestUnverifiedEmailIdentifiesNobody(t *testing.T) {
	e := setupSCIM(t)
	squatter := client{t: t, srv: e.srv, user: ids.New(), unverified: true}
	squatter.must(http.StatusOK, "GET", "/v1/me", nil)
	gina := client{t: t, srv: e.srv, user: ids.New()}
	gid := gina.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	inv := gina.must(http.StatusCreated, "POST", "/v1/tenants/"+gid+"/invitations",
		map[string]any{"email": emailOf(squatter)})
	accept := map[string]any{"token": tokenOf(t, inv["accept_url"].(string))}
	if out := squatter.must(http.StatusForbidden, "POST", "/v1/invitations:accept", accept); out["type"] != "https://matura.dev/problems/email-not-verified" {
		t.Fatalf("accept: %v", out)
	}
	if mine := squatter.must(http.StatusOK, "GET", "/v1/me/export", nil); len(mine["invitations"].([]any)) != 0 {
		t.Fatalf("invitations to an unproved address: %v", mine["invitations"])
	}
	verifyDomain(t, e.owner, e.dns, e.tid, "example.test")
	e.owner.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants/"+e.tid+"/members",
		map[string]any{"email": emailOf(squatter)})
	e.owner.must(http.StatusForbidden, "POST", "/v1/tenants/"+e.tid+"/members", map[string]any{"user_id": squatter.user})

	kid := e.fake.AddAccount("ana@acme.test", "Not", "Ana")
	e.fake.Lock()
	e.fake.Accounts[kid]["emailVerified"] = false
	e.fake.Unlock()
	if code, out, _ := e.scim.call("POST", "/Users", map[string]any{"userName": "ana@acme.test"}); code != http.StatusConflict {
		t.Fatalf("SCIM linked an unverified account: %d %v", code, out)
	}
	if a := e.fake.Account(kid); a["emailVerified"] != false || a["firstName"] != "Not" {
		t.Fatalf("account changed: %v", a)
	}
	// once verified, the person is who the address says
	squatter.unverified = false
	squatter.must(http.StatusOK, "POST", "/v1/invitations:accept", accept)
}
