// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
)

// operatorAccount is a Keycloak account that holds the operator role and has signed in to maturad once.
func operatorAccount(t *testing.T, e scimEnv, email string) client {
	t.Helper()
	c := keycloakPerson(t, e, email)
	e.fake.GrantRealmRole(c.user.String(), "matura-operator")
	return c
}

// keycloakPerson is a Keycloak account with a password and a second factor that has signed in to maturad once.
func keycloakPerson(t *testing.T, e scimEnv, email string) client {
	t.Helper()
	id := e.fake.AddAccount(email, "Op", "Erator")
	e.fake.AddCredential(id, "password", "")
	e.fake.AddCredential(id, "otp", "phone")
	e.fake.AddSession(id, "192.0.2.7")
	c := client{t: t, srv: e.srv, user: uuidOf(t, id), email: email}
	c.must(http.StatusOK, "GET", "/v1/me", nil)
	return c
}

// untouched fails the test when anything happened to the account in Keycloak: its address, credentials, sessions.
func untouched(t *testing.T, fake *keycloaktest.Server, id, email string) {
	t.Helper()
	a := fake.Account(id)
	fake.Lock()
	defer fake.Unlock()
	if a == nil || a["email"] != email || a["firstName"] != "Op" || len(fake.Credentials[id]) != 2 ||
		len(fake.Sessions[id]) != 1 || len(fake.Logouts) != 0 || len(fake.Deleted) != 0 {
		t.Fatalf("the account changed: %v, credentials %v, sessions %v, signed out %v, deleted %v", a,
			fake.Credentials[id], fake.Sessions[id], fake.Logouts, fake.Deleted)
	}
}

func scimPatch(op, path string, value any) map[string]any {
	return map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"},
		"Operations": []any{map[string]any{"op": op, "path": path, "value": value}}}
}

func scimNewUser(email string) map[string]any {
	return map[string]any{"userName": email, "name": map[string]any{"givenName": "New", "familyName": "Name"}}
}

func memberOf(t *testing.T, c client, tid, uid string) map[string]any {
	t.Helper()
	for _, m := range c.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/members", nil)["items"].([]any) {
		if m.(map[string]any)["user_id"] == uid {
			return m.(map[string]any)
		}
	}
	return nil
}

// TestOperatorAccountsAreOutsideTenantGovernance: verifying the domain of an operator's address gives a tenant no
// say over the operator's account (§16.3): its owner can make the operator a member, but cannot see or end their
// sessions, reset their second factors or have SCIM link the account. Operators still can.
func TestOperatorAccountsAreOutsideTenantGovernance(t *testing.T) {
	e := setupSCIM(t)
	ops := operatorAccount(t, e, "ops@acme.test")
	id := ops.user.String()

	code, out, _ := e.scim.call("POST", "/Users", scimNewUser("ops@acme.test"))
	if code != http.StatusConflict || !strings.Contains(out["detail"].(string), "managed by its operators") {
		t.Fatalf("SCIM linking an operator's account: %d %v", code, out)
	}
	if got := memberStatus(t, e.owner, e.tid, id); got != "none" {
		t.Fatalf("the refused provisioning made a member: %s", got)
	}
	untouched(t, e.fake, id, "ops@acme.test")

	e.owner.must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members", map[string]any{"email": "ops@acme.test"})
	base := "/v1/tenants/" + e.tid + "/members/" + id
	for _, call := range [][2]string{{"GET", base + "/sessions"}, {"POST", base + ":sign-out"},
		{"POST", base + ":reset-mfa"}} {
		out := e.owner.must(http.StatusForbidden, call[0], call[1], nil)
		if !strings.HasSuffix(out["type"].(string), "not-governed") ||
			!strings.Contains(out["detail"].(string), "managed by its operators") {
			t.Fatalf("%s %s: %v", call[0], call[1], out)
		}
	}
	untouched(t, e.fake, id, "ops@acme.test")

	// an operator who is an owner of the tenant may
	boss := e.owner.asOperator()
	if l := boss.must(http.StatusOK, "GET", base+"/sessions", nil)["items"].([]any); len(l) != 1 {
		t.Fatalf("sessions for an operator: %v", l)
	}
	boss.must(http.StatusNoContent, "POST", base+":sign-out", nil)
	if n := boss.must(http.StatusOK, "POST", base+":reset-mfa", nil)["removed"]; n != 1.0 {
		t.Fatalf("reset by an operator: %v", n)
	}

	// anyone else in the domain stays governed
	bob := keycloakPerson(t, e, "bob@acme.test")
	e.owner.must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members", map[string]any{"email": "bob@acme.test"})
	e.owner.must(http.StatusOK, "POST", "/v1/tenants/"+e.tid+"/members/"+bob.user.String()+":reset-mfa", nil)
}

// TestSCIMLeavesOperatorAccountsAlone: a person SCIM provisioned (it even created the account) who is an operator now:
// updates, deactivation and deletion change the tenant's record and membership, never the account.
func TestSCIMLeavesOperatorAccountsAlone(t *testing.T) {
	e := setupSCIM(t)
	id := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ops@acme.test"))["id"].(string)
	e.fake.AddCredential(id, "password", "")
	e.fake.AddCredential(id, "otp", "phone")
	e.fake.AddSession(id, "192.0.2.7")
	e.fake.GrantRealmRole(id, "matura-operator")
	before := memberOf(t, e.owner, e.tid, id)
	kept := func() {
		t.Helper()
		a := e.fake.Account(id)
		e.fake.Lock()
		defer e.fake.Unlock()
		if a == nil || a["email"] != "ops@acme.test" || a["firstName"] != "New" || len(e.fake.Credentials[id]) != 2 ||
			len(e.fake.Sessions[id]) != 1 || len(e.fake.Logouts) != 0 || len(e.fake.Deleted) != 0 {
			t.Fatalf("the account changed: %v, signed out %v, deleted %v", a, e.fake.Logouts, e.fake.Deleted)
		}
	}

	out := e.scim.must(http.StatusOK, "PATCH", "/Users/"+id,
		scimPatch("replace", "emails", []any{map[string]any{"value": "ops-tmp@acme.test", "primary": true}}))
	if out["emails"].([]any)[0].(map[string]any)["value"] != "ops-tmp@acme.test" {
		t.Fatalf("the SCIM record follows: %v", out)
	}
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, scimPatch("replace", "name.givenName", "Mallory"))
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, scimPatch("replace", "displayName", "Mallory"))
	kept()
	if m := memberOf(t, e.owner, e.tid, id); m["email"] != before["email"] || m["display_name"] != before["display_name"] {
		t.Fatalf("Matura's record of the operator changed: %v, was %v", m, before)
	}

	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, scimPatch("replace", "active", false))
	if got := memberStatus(t, e.owner, e.tid, id); got != "deactivated" {
		t.Fatalf("membership: %s", got)
	}
	kept()
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, scimPatch("replace", "active", true))
	e.scim.must(http.StatusNoContent, "DELETE", "/Users/"+id, nil)
	kept()
}

// TestSCIMWhenKeycloakCannotSayWhoseAccount: when maturad cannot read an account's roles it does nothing to the
// account and answers 503, so the directory retries.
func TestSCIMWhenKeycloakCannotSayWhoseAccount(t *testing.T) {
	e := setupSCIM(t)
	id := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	e.fake.AddAccount("cat@acme.test", "Cat", "Linked")
	rolesDown := func(down bool) {
		e.fake.Lock()
		defer e.fake.Unlock()
		e.fake.RolesDown = down
	}
	nothingDone := func() {
		t.Helper()
		a := e.fake.Account(id)
		e.fake.Lock()
		defer e.fake.Unlock()
		if a == nil || a["email"] != "ann@acme.test" || len(e.fake.Logouts) != 0 || len(e.fake.Deleted) != 0 {
			t.Fatalf("the account changed: %v, signed out %v, deleted %v", a, e.fake.Logouts, e.fake.Deleted)
		}
	}
	rolesDown(true)
	e.scim.must(http.StatusServiceUnavailable, "POST", "/Users", scimNewUser("cat@acme.test"))
	newMail := scimPatch("replace", "emails", []any{map[string]any{"value": "ann2@acme.test", "primary": true}})
	e.scim.must(http.StatusServiceUnavailable, "PATCH", "/Users/"+id, newMail)
	if got := e.scim.must(http.StatusOK, "GET", "/Users/"+id, nil); got["userName"] != "ann@acme.test" ||
		got["emails"].([]any)[0].(map[string]any)["value"] != "ann@acme.test" {
		t.Fatalf("saved all the same: %v", got)
	}
	nothingDone()
	// what concerns the organisation alone goes on
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, scimPatch("replace", "title", "Engineer"))
	// a deactivation takes effect at once, and the retry signs the person out
	off := scimPatch("replace", "active", false)
	e.scim.must(http.StatusServiceUnavailable, "PATCH", "/Users/"+id, off)
	if got := memberStatus(t, e.owner, e.tid, id); got != "deactivated" {
		t.Fatalf("membership: %s", got)
	}
	nothingDone()
	e.scim.must(http.StatusServiceUnavailable, "DELETE", "/Users/"+id, nil)
	e.scim.must(http.StatusOK, "GET", "/Users/"+id, nil)
	nothingDone()

	rolesDown(false)
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, off)
	e.fake.Lock()
	signedOut := len(e.fake.Logouts)
	e.fake.Unlock()
	if signedOut != 1 {
		t.Fatalf("the retry signs out: %d", signedOut)
	}
	// and the member actions answer the same way
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, scimPatch("replace", "active", true))
	rolesDown(true)
	out := e.owner.must(http.StatusServiceUnavailable, "POST", "/v1/tenants/"+e.tid+"/members/"+id+":reset-mfa", nil)
	if !strings.HasSuffix(out["type"].(string), "keycloak-unavailable") {
		t.Fatalf("reset-mfa: %v", out)
	}
	rolesDown(false)
	e.scim.must(http.StatusNoContent, "DELETE", "/Users/"+id, nil)
}
