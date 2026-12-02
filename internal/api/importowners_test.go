// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// importOne imports one person into one tenant and returns their result.
func importOne(op client, email, slug, role string, extra ...any) map[string]any {
	u := map[string]any{"email": email, "email_verified": true,
		"tenants": []any{map[string]any{"slug": slug, "tenant_role": role}}}
	for i := 0; i+1 < len(extra); i += 2 {
		u[extra[i].(string)] = extra[i+1]
	}
	out := op.must(http.StatusOK, "POST", "/admin/v1/users:import", map[string]any{"users": []any{u}})
	return out["results"].([]any)[0].(map[string]any)
}

func issuesOf(res map[string]any) string {
	list, _ := res["issues"].([]any)
	var s []string
	for _, i := range list {
		s = append(s, i.(string))
	}
	return strings.Join(s, "; ")
}

func rolesIn(c client, tid string) map[string]string {
	roles := map[string]string{}
	for _, m := range c.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/members", nil)["items"].([]any) {
		m := m.(map[string]any)
		roles[m["user_id"].(string)] = m["tenant_role"].(string) + "/" + m["status"].(string)
	}
	return roles
}

// TestImportCannotTakeOverAnOwnedTenant (D8): an import creates a tenant with all its owners and can be run again,
// but gives a tenant that has an owner no further one, so an operator cannot make themself owner and then allow
// support access. No other operator route does either.
func TestImportCannotTakeOverAnOwnedTenant(t *testing.T) {
	srv, fake, _ := setupIdentity(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	body := map[string]any{"users": []any{
		map[string]any{"email": "ana@acme.test", "tenants": []any{map[string]any{"slug": "acme", "tenant_role": "owner"}}},
		map[string]any{"email": "ben@acme.test", "tenants": []any{map[string]any{"slug": "acme", "tenant_role": "owner"}}},
		map[string]any{"email": "mo@acme.test", "tenants": []any{map[string]any{"slug": "acme"}}},
	}}
	out := op.must(http.StatusOK, "POST", "/admin/v1/users:import", body)
	results := out["results"].([]any)
	var uids []string
	for _, r := range results {
		r := r.(map[string]any)
		if issuesOf(r) != "" {
			t.Fatalf("first import: %v", r)
		}
		uids = append(uids, r["user_id"].(string))
	}
	ana := client{t: t, srv: srv, user: uuidOf(t, uids[0])}
	tid := ana.must(http.StatusOK, "GET", "/v1/tenants", nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	want := map[string]string{uids[0]: "owner/active", uids[1]: "owner/active", uids[2]: "member/active"}
	check := func(when string) {
		t.Helper()
		got := rolesIn(ana, tid)
		if len(got) != len(want) {
			t.Fatalf("%s: members %v, want %v", when, got, want)
		}
		for u, r := range want {
			if got[u] != r {
				t.Fatalf("%s: members %v, want %v", when, got, want)
			}
		}
	}
	check("created")
	for _, r := range op.must(http.StatusOK, "POST", "/admin/v1/users:import", body)["results"].([]any) {
		if r := r.(map[string]any); issuesOf(r) != "" || len(r["joined"].([]any)) != 1 {
			t.Fatalf("rerun of unchanged owners: %v", r)
		}
	}
	check("rerun")

	// the operator, a stranger and an existing member are all refused
	fake.Lock()
	fake.Accounts[op.user.String()] = map[string]any{"id": op.user.String(), "email": "root@ops.test",
		"username": "root@ops.test", "emailVerified": true, "enabled": true}
	fake.Unlock()
	for _, email := range []string{"root@ops.test", "eve@else.test", "mo@acme.test"} {
		res := importOne(op, email, "acme", "owner")
		if !strings.Contains(issuesOf(res), "already has an owner") || res["joined"] != nil {
			t.Fatalf("%s: %v", email, res)
		}
	}
	check("refused imports")
	// the same account twice in a request does not slip one through
	op.must(http.StatusOK, "POST", "/admin/v1/users:import", map[string]any{"users": []any{
		map[string]any{"email": "root@ops.test", "tenants": []any{map[string]any{"slug": "acme"},
			map[string]any{"slug": "acme", "tenant_role": "owner"}}},
	}})
	if r := rolesIn(ana, tid)[op.user.String()]; r != "" {
		t.Fatalf("the operator is %q", r)
	}
	// nor do they join in any other role, or take an app role
	for _, role := range []string{"member", "admin", "billing"} {
		res := importOne(op, "root@ops.test", "acme", role)
		if !strings.Contains(issuesOf(res), "only in organisations you own") || res["joined"] != nil {
			t.Fatalf("self import as %s: %v", role, res)
		}
	}
	check("refused self imports")
	// the owners may add them, and an import still changes nothing about their access
	ana.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": op.user.String(), "tenant_role": "member"})
	res := importOne(op, "root@ops.test", "acme", "admin")
	if !strings.Contains(issuesOf(res), "only in organisations you own") || res["joined"] != nil {
		t.Fatalf("self import by a member: %v", res)
	}
	// as a member the operator still cannot make an owner, directly, by invitation or by changing a role
	op.must(http.StatusForbidden, "PATCH", "/v1/tenants/"+tid+"/members/"+op.user.String(),
		map[string]any{"tenant_role": "owner"})
	op.must(http.StatusForbidden, "PATCH", "/v1/tenants/"+tid, map[string]any{"support_access": "allowed"})
	ana.must(http.StatusOK, "PATCH", "/v1/tenants/"+tid+"/members/"+op.user.String(),
		map[string]any{"tenant_role": "admin"})
	other := fake.AddAccount("pal@ops.test", "Pal", "Op")
	op.must(http.StatusForbidden, "PATCH", "/v1/tenants/"+tid+"/members/"+op.user.String(),
		map[string]any{"tenant_role": "owner"})
	op.must(http.StatusForbidden, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": other, "tenant_role": "owner"})
	for _, delivery := range []string{"link", "temp_password"} {
		op.must(http.StatusForbidden, "POST", "/v1/tenants/"+tid+"/invitations",
			map[string]any{"email": "new@ops.test", "tenant_role": "owner", "delivery": delivery})
	}
	// and an operator who is no member cannot write there at all
	outsider := client{t: t, srv: srv, user: ids.New(), op: true}
	outsider.must(http.StatusForbidden, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": other, "tenant_role": "owner"})
	outsider.must(http.StatusForbidden, "POST", "/v1/tenants/"+tid+"/invitations",
		map[string]any{"email": "new@ops.test", "tenant_role": "owner"})
	outsider.must(http.StatusForbidden, "PATCH", "/v1/tenants/"+tid+"/members/"+uids[2],
		map[string]any{"tenant_role": "owner"})

	// deactivating the owners' accounts does not leave the tenant ownerless
	for _, u := range uids[:2] {
		op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+u, map[string]any{"status": "deactivated"})
	}
	if res := importOne(op, "eve@else.test", "acme", "owner"); !strings.Contains(issuesOf(res), "already has an owner") {
		t.Fatalf("after deactivating the owners: %v", res)
	}
	for _, u := range uids[:2] {
		op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+u, map[string]any{"status": "active"})
	}
	audit := ana.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/audit?action=authz.denied", nil)["items"].([]any)
	refusals := map[any]int{}
	for _, e := range audit {
		refusals[e.(map[string]any)["data"].(map[string]any)["reason"]]++
	}
	if refusals["owner-import-refused"] != 5 || refusals["self-import-refused"] != 5 {
		t.Fatalf("refusals audited: %v %v", refusals, audit)
	}
}

// TestImportRecoversAnOwnerlessTenant (D8): where a tenant has no active owner, an operator's import assigns one,
// whether or not the person is a member already, and the recovery is in the tenant's audit log.
func TestImportRecoversAnOwnerlessTenant(t *testing.T) {
	srv, _, _, pool := setupIdentityPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	old := importOne(op, "old@acme.test", "acme", "owner")["user_id"].(string)
	admin := importOne(op, "ad@acme.test", "acme", "admin")["user_id"].(string)
	tid := op.must(http.StatusOK, "GET", "/v1/tenants", nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	// no route leaves a tenant without an owner, so make that state in the database (as a restore or a defect might)
	if _, err := pool.Exec(context.Background(), `DO $$ BEGIN PERFORM set_config('matura.scope', 'operator', true);
		UPDATE membership SET status = 'deactivated' WHERE tenant_role = 'owner'; END $$`); err != nil {
		t.Fatal(err)
	}
	// a deactivated account cannot take it over: nobody could sign in as its owner, and no import could add another
	res := importOne(op, "off@acme.test", "acme", "owner", "disabled", true)
	if !strings.Contains(issuesOf(res), "deactivated account") {
		t.Fatalf("deactivated candidate: %v", res)
	}
	// two at once, as for a new tenant: one a member already, one not
	out := op.must(http.StatusOK, "POST", "/admin/v1/users:import", map[string]any{"users": []any{
		map[string]any{"email": "ad@acme.test", "tenants": []any{map[string]any{"slug": "acme", "tenant_role": "owner"}}},
		map[string]any{"email": "neu@acme.test", "tenants": []any{map[string]any{"slug": "acme", "tenant_role": "owner"}}},
	}})
	var neu string
	for _, r := range out["results"].([]any) {
		r := r.(map[string]any)
		if issuesOf(r) != "" {
			t.Fatalf("recovery: %v", r)
		}
		neu = r["user_id"].(string)
	}
	owner := client{t: t, srv: srv, user: uuidOf(t, neu)}
	roles := rolesIn(owner, tid)
	if roles[admin] != "owner/active" || roles[neu] != "owner/active" || roles[old] != "owner/deactivated" {
		t.Fatalf("roles: %v", roles)
	}
	events := owner.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/audit?action=tenant.owner_recovered",
		nil)["items"].([]any)
	if len(events) != 2 {
		t.Fatalf("recoveries audited: %v", events)
	}
	previous := map[any]any{}
	for _, e := range events {
		e := e.(map[string]any)
		actor := e["actor"].(map[string]any)
		if actor["kind"] != "operator" || actor["id"] != op.user.String() {
			t.Fatalf("actor: %v", e)
		}
		d := e["data"].(map[string]any)
		previous[d["user_id"]] = d["previous_role"]
	}
	if previous[admin] != "admin" || previous[neu] != nil {
		t.Fatalf("previous roles: %v", previous)
	}
	// it has an owner again
	if res := importOne(op, "late@acme.test", "acme", "owner"); !strings.Contains(issuesOf(res), "already has an owner") {
		t.Fatalf("after recovery: %v", res)
	}
}

// TestImportAddsTheOperatorWhereTheyOwn: the operator's own account joins, with app roles, a tenant the import makes
// them an owner of, and no tenant it creates for someone else.
func TestImportAddsTheOperatorWhereTheyOwn(t *testing.T) {
	srv, fake, _ := setupIdentity(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	fake.Lock()
	fake.Accounts[op.user.String()] = map[string]any{"id": op.user.String(), "email": "root@ops.test",
		"username": "root@ops.test", "emailVerified": true, "enabled": true}
	fake.Unlock()
	if res := importOne(op, "root@ops.test", "ours", "owner"); issuesOf(res) != "" || len(res["joined"].([]any)) != 1 {
		t.Fatalf("own tenant: %v", res)
	}
	if res := importOne(op, "root@ops.test", "ours", "admin"); issuesOf(res) != "" {
		t.Fatalf("rerun in own tenant: %v", res)
	}
	out := op.must(http.StatusOK, "POST", "/admin/v1/users:import", map[string]any{"users": []any{
		map[string]any{"email": "kim@cust.test", "tenants": []any{map[string]any{"slug": "cust", "tenant_role": "owner"}}},
		map[string]any{"email": "root@ops.test", "tenants": []any{map[string]any{"slug": "cust", "tenant_role": "admin"}}},
	}})
	res := out["results"].([]any)[1].(map[string]any)
	if !strings.Contains(issuesOf(res), "only in organisations you own") || res["joined"] != nil {
		t.Fatalf("customer tenant: %v", res)
	}
}
