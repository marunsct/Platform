// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
)

// TestDeactivatedMembers: a deactivated member gets no further token for the organisation, the last owner cannot be
// deactivated, and only owners change or remove an owner, deactivated or not.
func TestDeactivatedMembers(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	owner := client{t: t, srv: srv, user: ids.New()}
	second := client{t: t, srv: srv, user: ids.New()}
	admin := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	for _, c := range []client{second, admin, bob} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	owner.must(http.StatusOK, "PUT", base+"/apps/devflow", nil)
	for c, role := range map[client]string{second: "owner", admin: "admin", bob: "member"} {
		owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": c.user, "tenant_role": role})
	}
	members := base + "/members/"
	ask := func() (int, map[string]any) {
		return tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": bob.user, "client_id": "devflow",
			"tenant": "acme", "email": emailOf(bob), "email_verified": true})
	}
	if code, c := ask(); code != http.StatusOK {
		t.Fatalf("before: %d %v", code, c)
	}

	old := time.Now().Add(-time.Minute)
	admin.must(http.StatusOK, "PATCH", members+bob.user.String(), map[string]any{"status": "deactivated"})
	if code, c := ask(); code != http.StatusForbidden || c["error_description"] != "not_a_member" {
		t.Fatalf("a deactivated member's next token: %d %v", code, c)
	}
	if code := tokenCall(t, bob, old, tid, "GET", base); code != http.StatusUnauthorized {
		t.Fatalf("a deactivated member's earlier token: %d", code)
	}
	admin.must(http.StatusOK, "PATCH", members+bob.user.String(), map[string]any{"status": "active"})
	if code, c := ask(); code != http.StatusOK {
		t.Fatalf("reactivated: %d %v", code, c)
	}

	// admins do not touch owners, whether or not the owner is active
	admin.must(http.StatusForbidden, "PATCH", members+second.user.String(), map[string]any{"status": "deactivated"})
	owner.must(http.StatusOK, "PATCH", members+second.user.String(), map[string]any{"status": "deactivated"})
	admin.must(http.StatusForbidden, "PATCH", members+second.user.String(), map[string]any{"status": "active"})
	admin.must(http.StatusForbidden, "PATCH", members+second.user.String(), map[string]any{"tenant_role": "member"})
	admin.must(http.StatusForbidden, "DELETE", members+second.user.String(), nil)

	// the last active owner stays
	out := owner.must(http.StatusUnprocessableEntity, "PATCH", members+owner.user.String(), map[string]any{"status": "deactivated"})
	if d, _ := out["detail"].(string); d != "an organisation needs at least one active owner; make someone else owner first" {
		t.Fatalf("last owner: %v", out)
	}
	owner.must(http.StatusOK, "PATCH", members+second.user.String(), map[string]any{"status": "active"})
}
