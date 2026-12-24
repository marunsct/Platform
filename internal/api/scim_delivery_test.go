// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

func scimGroupBody(name, externalID string, members ...string) map[string]any {
	list := []any{}
	for _, m := range members {
		list = append(list, map[string]any{"value": m})
	}
	out := map[string]any{"displayName": name, "members": list}
	if externalID != "" {
		out["externalId"] = externalID
	}
	return out
}

func (e scimEnv) mapGroup(t *testing.T, group, role string) {
	t.Helper()
	e.owner.must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/scim/group-mappings",
		map[string]any{"group": group, "app": "devflow", "role": role})
}

func (e scimEnv) wantRoles(t *testing.T, when, uid string, want ...string) {
	t.Helper()
	if got := grantedRoles(t, e.owner, e.tid, uid); !slices.Equal(got, want) {
		t.Fatalf("%s: roles %v, want %v", when, got, want)
	}
}

// auditCount counts the tenant's audit events with this action.
func (e scimEnv) auditCount(t *testing.T, action string) int {
	t.Helper()
	n := 0
	if err := asTenant(t, e.pool, e.tid, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = $2`,
			e.tid, action).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSCIMGroupRolesWhenAppEnabled: a mapping made before its app is enabled grants the role when it is (B7), and
// tells the apps.
func TestSCIMGroupRolesWhenAppEnabled(t *testing.T) {
	e := setupSCIM(t)
	ann := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	e.scim.must(http.StatusCreated, "POST", "/Groups", scimGroupBody("Engineering", "", ann))
	e.owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+e.tid+"/apps/devflow", nil)
	e.mapGroup(t, "Engineering", "admin")
	// the default role from the time the app was enabled, and nothing from the mapping while it is not
	e.wantRoles(t, "disabled", ann, "devflow:operator")
	before := e.auditCount(t, "grant.added")
	e.owner.must(http.StatusOK, "PUT", "/v1/tenants/"+e.tid+"/apps/devflow", nil)
	e.wantRoles(t, "enabled", ann, "devflow:admin", "devflow:operator")
	if n := e.auditCount(t, "grant.added"); n != before+1 {
		t.Fatalf("grant.added events: %d, was %d", n, before)
	}
	var fed int
	if err := asTenant(t, e.pool, "", func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM outbox WHERE tenant_id = $1
			AND type = 'matura.grant.added' AND payload->>'role' = 'admin'`, e.tid).Scan(&fed)
	}); err != nil || fed != 1 {
		t.Fatalf("matura.grant.added in the feed: %d %v", fed, err)
	}
	// enabling again changes nothing
	e.owner.must(http.StatusOK, "PUT", "/v1/tenants/"+e.tid+"/apps/devflow", nil)
	if n := e.auditCount(t, "grant.added"); n != before+1 {
		t.Fatalf("enabling twice granted again: %d", n)
	}
}

// TestSCIMGroupRolesWhenMemberComesBack: a member reactivated in the portal, and one removed and added again, get the
// roles of their SCIM groups back (B7).
func TestSCIMGroupRolesWhenMemberComesBack(t *testing.T) {
	e := setupSCIM(t)
	e.mapGroup(t, "Engineering", "admin")
	ann := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	gid := e.scim.must(http.StatusCreated, "POST", "/Groups", scimGroupBody("Engineering", "", ann))["id"].(string)
	e.wantRoles(t, "provisioned", ann, "devflow:admin", "devflow:operator")
	member := "/v1/tenants/" + e.tid + "/members/" + ann

	e.owner.must(http.StatusOK, "PATCH", member, map[string]any{"status": "deactivated"})
	// the group is synced while the member is deactivated, which takes the grant away
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Engineering", ""))
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Engineering", "", ann))
	e.wantRoles(t, "deactivated", ann, "devflow:operator")
	e.owner.must(http.StatusOK, "PATCH", member, map[string]any{"status": "active"})
	e.wantRoles(t, "reactivated", ann, "devflow:admin", "devflow:operator")

	e.owner.must(http.StatusNoContent, "DELETE", member, nil)
	e.owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members", map[string]any{"user_id": ann})
	// the default role as for anyone who joins, and the group's
	e.wantRoles(t, "added again", ann, "devflow:admin", "devflow:operator")
	// and the grant is still the group's: leaving the group revokes it
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Engineering", ""))
	e.wantRoles(t, "left the group", ann, "devflow:operator")
}

// TestSCIMMappingByExternalIDAndID: a mapping that names a group by externalId or id survives a rename at the
// identity provider (B13).
func TestSCIMMappingByExternalIDAndID(t *testing.T) {
	e := setupSCIM(t)
	ann := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	e.mapGroup(t, "ext-42", "admin")
	gid := e.scim.must(http.StatusCreated, "POST", "/Groups", scimGroupBody("Engineering", "ext-42", ann))["id"].(string)
	e.wantRoles(t, "by externalId", ann, "devflow:admin", "devflow:operator")
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Platform", "ext-42", ann))
	e.wantRoles(t, "renamed", ann, "devflow:admin", "devflow:operator")
	// another externalId: the mapping no longer names the group
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Platform", "ext-43", ann))
	e.wantRoles(t, "another externalId", ann, "devflow:operator")
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Platform", "ext-42", ann))
	e.wantRoles(t, "externalId back", ann, "devflow:admin", "devflow:operator")
	for _, m := range e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/scim/group-mappings", nil)["items"].([]any) {
		e.owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+e.tid+"/scim/group-mappings/"+
			m.(map[string]any)["id"].(string), nil)
	}
	e.wantRoles(t, "mapping removed", ann, "devflow:operator")

	// by the group's id, given in capitals
	e.mapGroup(t, strings.ToUpper(gid), "admin")
	e.wantRoles(t, "by id", ann, "devflow:admin", "devflow:operator")
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Again renamed", "", ann))
	e.wantRoles(t, "by id, renamed", ann, "devflow:admin", "devflow:operator")
	// and enabling the app later honours it too
	e.owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+e.tid+"/apps/devflow", nil)
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Again renamed", ""))
	e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Again renamed", "", ann))
	e.wantRoles(t, "synced while disabled", ann, "devflow:operator")
	e.owner.must(http.StatusOK, "PUT", "/v1/tenants/"+e.tid+"/apps/devflow", nil)
	e.wantRoles(t, "enabled again", ann, "devflow:admin", "devflow:operator")
}

// TestSCIMLastOwner: deprovisioning the only owner answers 409 with what to do, and is audited once however often the
// identity provider retries (B13).
func TestSCIMLastOwner(t *testing.T) {
	e := setupSCIM(t)
	verifyDomain(t, e.owner, e.dns, e.tid, "example.test")
	email := emailOf(e.owner)
	e.fake.Lock()
	e.fake.Accounts[e.owner.user.String()] = map[string]any{"id": e.owner.user.String(), "email": email,
		"username": email, "emailVerified": true, "enabled": true}
	e.fake.Unlock()

	// provisioning the owner as inactive is refused the same way, and changes nothing of the account
	inactive := scimNewUser(email)
	inactive["active"] = false
	e.scim.must(http.StatusConflict, "POST", "/Users", inactive)
	if a := e.fake.Account(e.owner.user.String()); a["firstName"] != nil {
		t.Fatalf("a refused provisioning changed the account: %v", a)
	}
	id := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser(email))["id"].(string)
	off := scimPatch("replace", "active", false)
	for range 3 {
		out := e.scim.must(http.StatusConflict, "PATCH", "/Users/"+id, off)
		if !strings.Contains(out["detail"].(string), "make someone else owner") {
			t.Fatalf("detail: %v", out)
		}
		e.scim.must(http.StatusConflict, "DELETE", "/Users/"+id, nil)
	}
	if n := e.auditCount(t, "scim.last_owner_refused"); n != 1 {
		t.Fatalf("audited %d times", n)
	}
	if got := memberStatus(t, e.owner, e.tid, id); got != "active" {
		t.Fatalf("membership: %s", got)
	}
	// with another owner the next attempt succeeds
	bob := client{t: t, srv: e.srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	e.owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members",
		map[string]any{"user_id": bob.user, "tenant_role": "owner"})
	e.scim.must(http.StatusOK, "PATCH", "/Users/"+id, off)
}

// TestSCIMDiscoveryByID: the meta.location of every schema and resource type answers with it (B13).
func TestSCIMDiscoveryByID(t *testing.T) {
	e := setupSCIM(t)
	for _, list := range []string{"/Schemas", "/ResourceTypes"} {
		items := listed(e.scim.must(http.StatusOK, "GET", list, nil))
		if len(items) == 0 {
			t.Fatalf("%s: empty", list)
		}
		for _, item := range items {
			res := item.(map[string]any)
			location := res["meta"].(map[string]any)["location"].(string)
			got := e.scim.must(http.StatusOK, "GET", strings.TrimPrefix(location, e.scim.base), nil)
			if got["id"] != res["id"] || got["meta"].(map[string]any)["location"] != location {
				t.Fatalf("%s: %v", location, got)
			}
		}
		e.scim.must(http.StatusNotFound, "GET", list+"/nothing", nil)
		none := e.scim
		none.token = ""
		none.must(http.StatusUnauthorized, "GET", list+"/User", nil)
	}
}

// TestSCIMKeepsKeycloaksWordsToItself: what Keycloak says when it refuses does not reach the identity provider (B12).
func TestSCIMKeepsKeycloaksWordsToItself(t *testing.T) {
	e := setupSCIM(t)
	id := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	e.fake.Lock()
	e.fake.RefuseUpdates = "ldap://internal-directory.corp refused attribute"
	e.fake.Unlock()
	out := e.scim.must(http.StatusBadGateway, "PATCH", "/Users/"+id, scimPatch("replace", "name.givenName", "Other"))
	if detail := out["detail"].(string); strings.Contains(detail, "internal-directory") ||
		!strings.Contains(detail, "identity service refused") {
		t.Fatalf("detail: %s", detail)
	}
}

// TestSCIMPatchRetriesConcurrentChange: a PATCH without If-Match is applied again when the resource changes between
// its read and its save; with If-Match it answers 412 (B9).
func TestSCIMPatchRetriesConcurrentChange(t *testing.T) {
	e := setupSCIM(t)
	ann := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	bea := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("bea@acme.test"))["id"].(string)
	gid := e.scim.must(http.StatusCreated, "POST", "/Groups", scimGroupBody("Engineering", ""))["id"].(string)
	add := func(uid string) map[string]any {
		return scimPatch("add", "members", []any{map[string]any{"value": uid}})
	}
	// members alone are changed without reading the group (TestSCIMGroupMemberPatchIsSmall); with its externalId it is
	// read and saved
	addAndKey := func(uid string) map[string]any {
		body := add(uid)
		body["Operations"] = append(body["Operations"].([]any),
			map[string]any{"op": "replace", "path": "externalId", "value": "eng-1"})
		return body
	}

	// interfere runs change, outside the hook, between the read and the save of the next n attempts
	var attempts atomic.Int32
	interfere := func(n int32, change func(i int32)) (restore func()) {
		attempts.Store(0)
		var inside atomic.Bool
		return api.SetSCIMReadHook(func() {
			if inside.Load() {
				return // the interfering request's own PATCH
			}
			if i := attempts.Add(1); i <= n {
				inside.Store(true)
				defer inside.Store(false)
				change(i)
			}
		})
	}

	restore := interfere(1, func(int32) { e.scim.must(http.StatusNoContent, "PATCH", "/Groups/"+gid, add(bea)) })
	e.scim.must(http.StatusNoContent, "PATCH", "/Groups/"+gid, addAndKey(ann))
	restore()
	if n := len(e.scim.must(http.StatusOK, "GET", "/Groups/"+gid, nil)["members"].([]any)); n != 2 || attempts.Load() != 2 {
		t.Fatalf("members %d after %d attempts", n, attempts.Load())
	}

	restore = interfere(1, func(int32) {
		e.scim.must(http.StatusOK, "PATCH", "/Users/"+ann, scimPatch("replace", "title", "Engineer"))
	})
	out := e.scim.must(http.StatusOK, "PATCH", "/Users/"+ann, scimPatch("replace", "name.givenName", "Anne"))
	restore()
	if out["title"] != "Engineer" || out["name"].(map[string]any)["givenName"] != "Anne" || attempts.Load() != 2 ||
		e.fake.Account(ann)["firstName"] != "Anne" {
		t.Fatalf("after %d attempts: %v", attempts.Load(), out)
	}

	// a resource that keeps changing: three retries, then 412
	rename := func(i int32) {
		e.scim.must(http.StatusOK, "PUT", "/Groups/"+gid, scimGroupBody("Engineering "+strings.Repeat("x", int(i)), ""))
	}
	restore = interfere(100, rename)
	e.scim.must(http.StatusPreconditionFailed, "PATCH", "/Groups/"+gid, addAndKey(ann))
	restore()
	if attempts.Load() != 4 {
		t.Fatalf("attempts: %d", attempts.Load())
	}

	// If-Match asked for the check: no retry
	_, _, h := e.scim.call("GET", "/Groups/"+gid, nil)
	restore = interfere(100, func(i int32) { rename(i + 10) })
	e.scim.must(http.StatusPreconditionFailed, "PATCH", "/Groups/"+gid, addAndKey(ann), "If-Match", h.Get("ETag"))
	restore()
	if attempts.Load() != 1 {
		t.Fatalf("attempts with If-Match: %d", attempts.Load())
	}
}

// TestSCIMChangesKeycloakOnlyWhenSaved: a change Matura refuses never reaches the Keycloak account, and one that
// fails to save after Keycloak took it is undone there (B10).
func TestSCIMChangesKeycloakOnlyWhenSaved(t *testing.T) {
	e := setupSCIM(t)
	ann := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("ann@acme.test"))["id"].(string)
	bea := e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("bea@acme.test"))["id"].(string)
	untouchedAccount := func(when string) {
		t.Helper()
		if a := e.fake.Account(ann); a["email"] != "ann@acme.test" || a["firstName"] != "New" {
			t.Fatalf("%s: the account is %v", when, a)
		}
	}
	updates := 0
	e.fake.Lock()
	e.fake.OnUpdate = func(string) { updates++ }
	e.fake.Unlock()
	seen := func() int {
		e.fake.Lock()
		defer e.fake.Unlock()
		return updates
	}

	taken := map[string]any{"userName": "bea@acme.test", "emails": []any{map[string]any{"value": "ann2@acme.test",
		"primary": true}}, "name": map[string]any{"givenName": "Other", "familyName": "Name"}}
	e.scim.must(http.StatusConflict, "PUT", "/Users/"+ann, taken)
	untouchedAccount("a taken userName")
	e.scim.must(http.StatusConflict, "PATCH", "/Users/"+ann, map[string]any{
		"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": []any{
			map[string]any{"op": "replace", "path": "userName", "value": "bea@acme.test"},
			map[string]any{"op": "replace", "path": "name.givenName", "value": "Other"}}})
	untouchedAccount("a taken userName by PATCH")
	e.scim.must(http.StatusPreconditionFailed, "PUT", "/Users/"+ann, scimNewUser("ann2@acme.test"), "If-Match", `W/"1"`)
	untouchedAccount("a stale If-Match")
	if n := seen(); n != 0 {
		t.Fatalf("Keycloak was written %d times for refused changes", n)
	}

	// someone takes the userName after maturad has checked, while Keycloak is being changed: the account is put back
	e.fake.Lock()
	e.fake.OnUpdate = func(string) {
		if updates++; updates > 1 {
			return
		}
		if err := asTenant(t, e.pool, e.tid, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `UPDATE scim_user SET user_name = 'wanted@acme.test'
				WHERE tenant_id = $1 AND user_id = $2`, e.tid, bea)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	e.fake.Unlock()
	late := map[string]any{"userName": "wanted@acme.test", "emails": []any{map[string]any{"value": "ann2@acme.test",
		"primary": true}}, "name": map[string]any{"givenName": "Other", "familyName": "Name"}}
	e.scim.must(http.StatusConflict, "PUT", "/Users/"+ann, late)
	untouchedAccount("a save that failed")
	if n := seen(); n != 2 {
		t.Fatalf("Keycloak writes: %d, want the change and the restore", n)
	}
}

// TestSCIMRefusedCreateLeavesNothing: a refused provisioning changes no linked account and leaves neither the account
// it made nor a record of it behind, so a later attempt succeeds (B10).
func TestSCIMRefusedCreateLeavesNothing(t *testing.T) {
	e := setupSCIM(t)
	linked := e.fake.AddAccount("linda@acme.test", "Linda", "Old")
	op := client{t: t, srv: e.srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/full", map[string]any{"name": "Full",
		"limits": map[string]any{"max_members": 1}})
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+e.tid+"/plan", map[string]any{"plan": "full"})

	e.scim.must(http.StatusForbidden, "POST", "/Users", scimNewUser("linda@acme.test"))
	if a := e.fake.Account(linked); a == nil || a["firstName"] != "Linda" || a["lastName"] != "Old" {
		t.Fatalf("the linked account: %v", a)
	}
	e.scim.must(http.StatusForbidden, "POST", "/Users", scimNewUser("new@acme.test"))
	if e.fakeHasEmail("new@acme.test") {
		t.Fatal("the account made for a refused user was left behind")
	}
	var users, queued int
	if err := asTenant(t, e.pool, "", func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM app_user
			WHERE email IN ('new@acme.test', 'linda@acme.test')), (SELECT count(*) FROM directory_deletion)`).
			Scan(&users, &queued)
	}); err != nil || users != 0 || queued != 0 {
		t.Fatalf("left behind: %d users, %d queued deletions (%v)", users, queued, err)
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+e.tid+"/plan", map[string]any{"plan": nil})
	e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("new@acme.test"))
	e.scim.must(http.StatusCreated, "POST", "/Users", scimNewUser("linda@acme.test"))
}
