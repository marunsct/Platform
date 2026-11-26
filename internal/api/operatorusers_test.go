// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestOperatorUser: an operator reads which organisations a user belongs to (and nothing of what the user is in
// them), and a user they deactivate gets no token for any of them.
func TestOperatorUser(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	ann := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	tenant := func(c client, slug string) string {
		id := c.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
		c.must(http.StatusOK, "PUT", "/v1/tenants/"+id+"/apps/devflow", nil)
		return id
	}
	zeta, acme, left, gone := tenant(ann, "zeta"), tenant(ann, "acme"), tenant(ann, "left"), tenant(ann, "gone")
	for _, id := range []string{zeta, acme, left, gone} {
		ann.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+id+"/members", map[string]any{"user_id": bob.user})
	}
	// a deactivated membership is still one; a removed one, and an organisation past its purge, are not
	ann.must(http.StatusOK, "PATCH", "/v1/tenants/"+acme+"/members/"+bob.user.String(), map[string]any{"status": "deactivated"})
	ann.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+left+"/members/"+bob.user.String(), nil)
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+zeta+":suspend", map[string]any{"reason": "unpaid"})
	ann.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+gone, nil)

	path := "/admin/v1/users/" + bob.user.String()
	ann.must(http.StatusForbidden, "GET", path, nil)
	got := op.must(http.StatusOK, "GET", path, nil)
	if got["id"] != bob.user.String() || got["status"] != "active" {
		t.Fatalf("user: %v", got)
	}
	var list []string
	items, _ := got["tenants"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		list = append(list, m["slug"].(string)+" "+m["status"].(string))
		for k := range m {
			if !slices.Contains([]string{"id", "slug", "name", "status"}, k) {
				t.Errorf("a tenant of a user says %q", k)
			}
		}
	}
	if want := []string{"acme active", "gone pending_deletion", "zeta suspended"}; !slices.Equal(list, want) {
		t.Fatalf("tenants: %v, want %v", list, want)
	}
	if got := op.must(http.StatusOK, "GET", "/admin/v1/users/"+op.user.String(), nil)["tenants"]; len(got.([]any)) != 0 {
		t.Fatalf("no organisations: %v", got)
	}
	op.must(http.StatusNotFound, "GET", "/admin/v1/users/"+ids.New().String(), nil)

	// deactivated: refused everywhere, whichever organisation is asked for
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+zeta+":resume", nil)
	ann.must(http.StatusOK, "PATCH", "/v1/tenants/"+acme+"/members/"+bob.user.String(), map[string]any{"status": "active"})
	ask := func(tenant string) (int, map[string]any) {
		return tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": bob.user, "client_id": "devflow",
			"tenant": tenant, "email": emailOf(bob), "email_verified": true})
	}
	for _, name := range []string{"acme", "zeta"} {
		if code, c := ask(name); code != http.StatusOK {
			t.Fatalf("%s before: %d %v", name, code, c)
		}
	}
	op.must(http.StatusOK, "PATCH", path, map[string]any{"status": "deactivated"})
	for _, name := range []string{"acme", "zeta", ""} {
		if code, c := ask(name); code != http.StatusForbidden || c["error_description"] != "user_inactive" {
			t.Fatalf("%q deactivated: %d %v", name, code, c)
		}
	}
	if code, _ := bob.do("GET", "/v1/me", nil); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("a deactivated user's API call: %d", code)
	}
}
