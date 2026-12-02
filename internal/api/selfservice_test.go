// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestSelfServiceOrganisationLimits (finding A4): one account owns only so many organisations, whatever races, and an
// organisation someone creates for themself gets the installation's default plan, whose limits hold. Operators are held
// to neither.
func TestSelfServiceOrganisationLimits(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/free", map[string]any{"name": "Free",
		"limits": map[string]any{"max_members": 1, "max_workspaces": 2}})
	st.SetSelfServiceTenants("free", 2)

	alice := client{t: t, srv: srv, user: ids.New()}
	create := func(c client, slug string) (int, map[string]any) {
		return c.do("POST", "/v1/tenants", map[string]any{"slug": slug, "name": "Org " + slug})
	}
	code, first := create(alice, "first-one")
	if code != http.StatusCreated || first["plan"] != "free" {
		t.Fatalf("the first: %d %v", code, first)
	}
	one := "/v1/tenants/" + first["id"].(string)
	// the default plan's limits hold
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	if code, out := alice.asOperator().do("POST", one+"/members", map[string]any{"user_id": bob.user}); code != http.StatusPaymentRequired ||
		out["limit"] != "max_members" {
		t.Errorf("a second member on a plan of one: %d %v", code, out)
	}
	alice.must(http.StatusCreated, "POST", one+"/workspaces", map[string]any{"name": "Two"})
	if code, out := alice.do("POST", one+"/workspaces", map[string]any{"name": "Three"}); code != http.StatusPaymentRequired {
		t.Errorf("a third workspace on a plan of two: %d %v", code, out)
	}

	second := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "second-one", "name": "Two"})
	code, out := create(alice, "third-one")
	if code != http.StatusPaymentRequired || problemType(out) != "plan-limit" || out["limit"] != "max_tenants" ||
		out["max"] != 2.0 || out["used"] != 2.0 {
		t.Fatalf("the third: %d %v", code, out)
	}
	// another person has a count of their own, and being a member of an organisation does not use it up
	if code, out := create(bob, "bobs-own"); code != http.StatusCreated {
		t.Fatalf("another person: %d %v", code, out)
	}
	// a deleted organisation, which can still be restored, counts until it is purged
	two := "/v1/tenants/" + second["id"].(string)
	alice.must(http.StatusAccepted, "DELETE", two, nil)
	if code, out := create(alice, "third-one"); code != http.StatusPaymentRequired {
		t.Errorf("while the deleted one can be restored: %d %v", code, out)
	}
	sqlAsOperator(t, pool, `UPDATE tenant SET status = 'deleted' WHERE id = $1`, second["id"])
	if code, out := create(alice, "third-one"); code != http.StatusCreated {
		t.Errorf("after the deleted one is gone: %d %v", code, out)
	}

	// operators: no count, no default plan, on their own behalf and on someone else's
	for i, body := range []map[string]any{
		{"slug": "ops-one", "name": "One"}, {"slug": "ops-two", "name": "Two"}, {"slug": "ops-three", "name": "Three"},
		{"slug": "for-alice", "name": "For Alice", "owner_id": alice.user},
	} {
		got := op.must(http.StatusCreated, "POST", "/v1/tenants", body)
		if got["plan"] != nil {
			t.Errorf("operator's tenant %d has plan %v", i, got["plan"])
		}
	}

	// requests that race are counted one after another
	carol := client{t: t, srv: srv, user: ids.New()}
	carol.must(http.StatusOK, "GET", "/v1/me", nil)
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := range 8 {
		wg.Go(func() {
			code, _ := create(carol, "race-"+string(rune('a'+i))+"-org")
			codes <- code
		})
	}
	wg.Wait()
	close(codes)
	made := 0
	for code := range codes {
		switch code {
		case http.StatusCreated:
			made++
		case http.StatusPaymentRequired:
		default:
			t.Errorf("a racing request: %d", code)
		}
	}
	if made != 2 {
		t.Errorf("%d racing requests created an organisation, want 2", made)
	}

	// 0: any number
	st.SetSelfServiceTenants("", 0)
	if code, out := create(carol, "carols-more"); code != http.StatusCreated || out["plan"] != nil {
		t.Errorf("with no cap and no default plan: %d %v", code, out)
	}
}

// TestNameBounds (finding A4): the names of organisations and workspaces are 1 to 120 characters without control
// characters.
func TestNameBounds(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	longest := strings.Repeat("é", 120)
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": longest})
	base := "/v1/tenants/" + acme["id"].(string)
	ws := alice.must(http.StatusCreated, "POST", base+"/workspaces", map[string]any{"name": longest})
	one := base + "/workspaces/" + ws["id"].(string)
	for _, bad := range []string{"", strings.Repeat("a", 121), strings.Repeat("a", 200), "two\nlines", "tab\there",
		"nul\x00", "del\x7f", "next\u0085line"} {
		for _, c := range []struct {
			who          client
			method, path string
			body         map[string]any
		}{
			{alice, "POST", "/v1/tenants", map[string]any{"slug": "other-org", "name": bad}},
			{op, "POST", "/v1/tenants", map[string]any{"slug": "other-org", "name": bad, "owner_email": "o@x.test"}},
			{alice, "PATCH", base, map[string]any{"name": bad}},
			{alice, "POST", base + "/workspaces", map[string]any{"name": bad}},
			{alice, "PATCH", one, map[string]any{"name": bad}},
		} {
			if code, out := c.who.do(c.method, c.path, c.body); code != http.StatusUnprocessableEntity {
				t.Errorf("%s %s with name %q: %d %v", c.method, c.path, bad, code, out)
			}
		}
	}
	alice.must(http.StatusOK, "PATCH", base, map[string]any{"name": "Acme"})
	alice.must(http.StatusOK, "PATCH", one, map[string]any{"name": "Research"})
}
