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
