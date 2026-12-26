// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestDuplicatesAreRefusedInWords: what a person can do twice is refused with a sentence, never with the name of a
// database constraint, and a name of nothing but spaces is no name.
func TestDuplicatesAreRefusedInWords(t *testing.T) {
	srv, _, _, _ := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + aid
	alice.must(http.StatusOK, "PUT", base+"/apps/devflow", nil)
	role := op.must(http.StatusOK, "GET", "/v1/apps/devflow/roles", nil)["items"].([]any)[0].(map[string]any)["name"]
	for _, c := range []struct {
		who  client
		path string
		body map[string]any
		want string
	}{
		{alice, base + "/domains", map[string]any{"domain": "acme.test"}, "this domain was already added"},
		{alice, base + "/grants", map[string]any{"app": "devflow", "user_id": alice.user, "role": role}, "this role was already granted there"},
		{op, "/admin/v1/apps/devflow/roles", map[string]any{"name": "auditor", "permissions": []string{}}, "the app already has a role with this name"},
		{alice, base + "/role-collections", map[string]any{"name": "Sales", "items": []any{}}, `a role collection named "Sales" already exists`},
	} {
		c.who.do("POST", c.path, c.body)
		code, out := c.who.do("POST", c.path, c.body)
		if out["detail"] != c.want || code != http.StatusConflict {
			t.Errorf("%s twice: %d %v, want 409 %q", c.path, code, out["detail"], c.want)
		}
	}
	for _, name := range []string{"", "   "} {
		code, out := alice.do("POST", base+"/workspaces", map[string]any{"name": name})
		if d, _ := out["detail"].(string); code != http.StatusUnprocessableEntity || !strings.Contains(d, "name is required") {
			t.Errorf("a workspace named %q: %d %v", name, code, out)
		}
	}
}

// TestFrontDoorAndBadRequests: the bare address leads to the portal; a null character in an address is the caller's
// mistake; and a JSON value of the wrong kind is named without Go's types.
func TestFrontDoorAndBadRequests(t *testing.T) {
	srv, _, _, _ := setupPool(t)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]int{"/": http.StatusFound, "/nothing": http.StatusNotFound, "/v1/portal/%00": http.StatusBadRequest} {
		res, err := noFollow.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want || (path == "/" && res.Header.Get("Location") != "/portal/") {
			t.Errorf("%s: %d to %q, want %d", path, res.StatusCode, res.Header.Get("Location"), want)
		}
	}
	alice := client{t: t, srv: srv, user: ids.New()}
	for want, body := range map[string]any{
		`"name" must be a string, not number`:   map[string]any{"name": 1},
		"the body must be an object, not array": []any{},
		`unknown field "colour"`:                map[string]any{"colour": "red"},
	} {
		if code, out := alice.do("POST", "/v1/tenants", body); code != http.StatusBadRequest || out["detail"] != "invalid JSON body: "+want {
			t.Errorf("%v: %d %v, want %q", body, code, out["detail"], want)
		}
	}
}

// TestUnchangedPolicyIsNotAudited: a security policy saved as it was is no change, for the audit log or its version.
func TestUnchangedPolicyIsNotAudited(t *testing.T) {
	srv, _, _, _ := setupPool(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	path := "/v1/tenants/" + aid + "/security-policy"
	policy := map[string]any{"require_mfa": false, "session_max_age": 3600, "allowed_email_domains": []string{"acme.test"}}
	first := alice.must(http.StatusOK, "PUT", path, policy)
	if again := alice.must(http.StatusOK, "PUT", path, policy); again["version"] != first["version"] {
		t.Errorf("saved unchanged: version %v became %v", first["version"], again["version"])
	}
	policy["session_max_age"] = 7200
	if changed := alice.must(http.StatusOK, "PUT", path, policy); changed["version"] == first["version"] || changed["session_max_age"] != 7200.0 {
		t.Errorf("a change was not saved: %v", changed)
	}
	events := alice.must(http.StatusOK, "GET", "/v1/tenants/"+aid+"/audit?action=security_policy.updated", nil)["items"].([]any)
	if len(events) != 2 {
		t.Errorf("%d events of the policy, want 2", len(events))
	}
}
