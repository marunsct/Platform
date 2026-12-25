// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"maps"
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestRoleCollectionsAPI: the routes of role collections (docs/review/2026-11-30-portals-roles-linking.md §2.4) by
// owner, admin, member and stranger; a collection's grant refused by hand; a member's access; several revocations.
func TestRoleCollectionsAPI(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login"))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/other", launchable("other", "https://other.example.com/go"))

	owner := client{t: t, srv: srv, user: ids.New()}
	admin := client{t: t, srv: srv, user: ids.New()}
	member := client{t: t, srv: srv, user: ids.New()}
	stranger := client{t: t, srv: srv, user: ids.New()}
	for _, c := range []client{admin, member, stranger} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	acme := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme-rc", "name": "Acme"})
	tid := acme["id"].(string)
	testdb.BeforeAccessChange(t, pool, uuid.MustParse(tid)) // an organisation an upgrade found
	base := "/v1/tenants/" + tid
	for _, c := range []client{admin, member} {
		owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": c.user})
	}
	owner.must(http.StatusOK, "PATCH", base+"/members/"+admin.user.String(), map[string]any{"tenant_role": "admin"})
	for _, app := range []string{"notes", "other"} { // after they joined: they hold nothing
		owner.must(http.StatusOK, "PUT", base+"/apps/"+app, nil)
	}

	// owners and admins manage; members and strangers cannot
	c := admin.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Analyst",
		"description": "Reads", "items": []map[string]any{{"app": "notes", "role": "viewer"}, {"app": "other", "role": "viewer"}}})
	id := c["id"].(string)
	if items := c["items"].([]any); len(items) != 2 || c["state"] != "ready" || c["people"] != float64(0) {
		t.Fatalf("created: %v", c)
	}
	if code, _ := member.do("GET", base+"/role-collections", nil); code != http.StatusForbidden {
		t.Fatalf("member lists collections: %d", code)
	}
	if code, _ := member.do("POST", base+"/role-collections", map[string]any{"name": "Mine"}); code != http.StatusForbidden {
		t.Fatalf("member creates a collection: %d", code)
	}
	if code, _ := stranger.do("GET", base+"/role-collections/"+id, nil); code != http.StatusNotFound {
		t.Fatalf("stranger reads a collection: %d", code)
	}
	if code, _ := owner.do("POST", base+"/role-collections", map[string]any{"name": "analyst"}); code != http.StatusConflict {
		t.Fatalf("duplicate name: %d", code)
	}
	if code, _ := owner.do("POST", base+"/role-collections", map[string]any{"name": "Bad",
		"items": []map[string]any{{"app": "notes", "role": "nope"}}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown role: %d", code)
	}
	if list := owner.must(http.StatusOK, "GET", base+"/role-collections", nil)["items"].([]any); len(list) != 1 {
		t.Fatalf("list: %v", list)
	}

	// given to the member: two grants, two tiles
	a := owner.must(http.StatusCreated, "POST", base+"/role-collections/"+id+"/assignments",
		map[string]any{"user_id": member.user})
	if a["subject"] != "user" || a["source"] != "manual" {
		t.Fatalf("assignment: %v", a)
	}
	if items := launcherItems(member, tid); len(items) != 2 {
		t.Fatalf("member's tiles: %v", items)
	}
	var notesGrant string
	for _, g := range owner.must(http.StatusOK, "GET", base+"/grants?user_id="+member.user.String(), nil)["items"].([]any) {
		g := g.(map[string]any)
		src := g["sources"].([]any)[0].(map[string]any)
		if src["kind"] != "collection" || src["collection"] != "Analyst" || g["created_at"] == nil {
			t.Fatalf("grant listing: %v", g)
		}
		if g["app"] == "notes" {
			notesGrant = g["id"].(string)
		}
	}
	if code, body := owner.do("DELETE", base+"/grants/"+notesGrant, nil); code != http.StatusConflict {
		t.Fatalf("revoking a collection's grant by hand: %d %v", code, body)
	}
	res := owner.must(http.StatusOK, "POST", base+"/grants:revoke", map[string]any{"ids": []string{notesGrant}})
	if refused := res["refused"].([]any); len(refused) != 1 || refused[0].(map[string]any)["reason"] != "collection" ||
		refused[0].(map[string]any)["collection"] != "Analyst" {
		t.Fatalf("batch revoke: %v", res)
	}

	// a member reads their own access, not another's
	acc := member.must(http.StatusOK, "GET", base+"/members/"+member.user.String()+"/access", nil)
	if cols := acc["collections"].([]any); len(cols) != 1 || len(acc["apps"].([]any)) != 2 {
		t.Fatalf("own access: %v", acc)
	}
	if code, _ := member.do("GET", base+"/members/"+admin.user.String()+"/access", nil); code != http.StatusForbidden {
		t.Fatalf("member reads another's access: %d", code)
	}
	// the admin holds no role implicitly once the organisation has changed (here: not yet, so still the owner role)
	adminAcc := owner.must(http.StatusOK, "GET", base+"/members/"+admin.user.String()+"/access", nil)
	if apps := adminAcc["apps"].([]any); len(apps) != 2 {
		t.Fatalf("admin before the change: %v", adminAcc)
	}

	// change the collection with its version; a stale version is refused
	got := owner.must(http.StatusOK, "GET", base+"/role-collections/"+id, nil)
	v := int64(got["version"].(float64))
	if code, _ := ifMatch(owner, "PATCH", base+"/role-collections/"+id, strconv.FormatInt(v-1, 10), map[string]any{"items": []any{}}); code != http.StatusPreconditionFailed {
		t.Fatalf("stale version: %d", code)
	}
	if code, body := ifMatch(owner, "PATCH", base+"/role-collections/"+id, strconv.FormatInt(v, 10),
		map[string]any{"items": []map[string]any{{"app": "notes", "role": "viewer"}}}); code != http.StatusOK {
		t.Fatalf("patch: %d %v", code, body)
	}
	if items := launcherItems(member, tid); len(items) != 1 || items["notes"] == nil {
		t.Fatalf("after removing other: %v", items)
	}

	// the assignments, then taking it back and deleting it
	list := owner.must(http.StatusOK, "GET", base+"/role-collections/"+id+"/assignments", nil)["items"].([]any)
	if len(list) != 1 {
		t.Fatalf("assignments: %v", list)
	}
	owner.must(http.StatusNoContent, "DELETE", base+"/role-collections/"+id+"/assignments/"+a["id"].(string), nil)
	if items := launcherItems(member, tid); len(items) != 0 {
		t.Fatalf("after taking it back: %v", items)
	}
	owner.must(http.StatusNoContent, "DELETE", base+"/role-collections/"+id, nil)
	if code, _ := owner.do("GET", base+"/role-collections/"+id, nil); code != http.StatusNotFound {
		t.Fatalf("deleted: %d", code)
	}
}

// TestAssignCollectionToManyAPI: one request gives a collection to several members or to all, by owners and admins only.
func TestAssignCollectionToManyAPI(t *testing.T) {
	srv := setup(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme-many", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	var people []uuid.UUID
	var member client
	for range 3 {
		member = client{t: t, srv: srv, user: ids.New()}
		member.must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": member.user})
		people = append(people, member.user)
	}
	id := owner.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Team"})["id"].(string)
	bulk := base + "/role-collections/" + id + "/assignments:bulk"
	if code, _ := member.do("POST", bulk, map[string]any{"all_members": true}); code != http.StatusForbidden {
		t.Fatalf("a member gives a collection: %d", code)
	}
	for _, bad := range []map[string]any{{}, {"user_ids": people, "all_members": true}, {"user_ids": []uuid.UUID{people[0], ids.New()}}} {
		owner.must(http.StatusUnprocessableEntity, "POST", bulk, bad)
	}
	if out := owner.must(http.StatusOK, "POST", bulk, map[string]any{"user_ids": people[:2]}); out["assigned"] != 2.0 || out["already"] != 0.0 {
		t.Fatalf("two: %v", out)
	}
	if out := owner.must(http.StatusOK, "POST", bulk, map[string]any{"all_members": true}); out["assigned"] != 2.0 || out["already"] != 2.0 {
		t.Fatalf("all: %v", out)
	}
}

// TestEnableAppDefaultRole: enabling an app with a choice of who gets its default role, and what each caller is told.
func TestEnableAppDefaultRole(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	full := maps.Clone(notesManifest)
	full["slug"], full["name"], full["owner_role"] = "full", "Full", "writer"
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/full", full)
	owner, member := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	base := "/v1/tenants/" + owner.must(http.StatusCreated, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	member.must(http.StatusOK, "GET", "/v1/me", nil)
	owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": member.user})

	if got := owner.must(http.StatusOK, "PUT", base+"/apps/notes", nil); got["default_role"] != nil {
		t.Fatalf("without a choice: %v", got)
	}
	member.must(http.StatusForbidden, "PUT", base+"/apps/notes", map[string]any{"default_role": "all_members"})
	owner.must(http.StatusUnprocessableEntity, "PUT", base+"/apps/notes", map[string]any{"default_role": "all"})
	owner.must(http.StatusBadRequest, "PUT", base+"/apps/notes", map[string]any{"role": "writer"})
	refused := owner.must(http.StatusUnprocessableEntity, "PUT", base+"/apps/full", map[string]any{"default_role": "new_members"})
	if refused["type"] != "urn:matura:problem:default-role-full-access" || refused["detail"] != `The default role "writer" `+
		`of Full holds every permission, so it is not given to everyone. Give it to people one by one, or ask the app's `+
		`maker for a smaller default role.` {
		t.Fatalf("full access: %v", refused)
	}

	given := owner.must(http.StatusOK, "PUT", base+"/apps/notes", map[string]any{"default_role": "all_members"})["default_role"].(map[string]any)
	if given["mode"] != "all_members" || given["role"] != "writer" || given["people"] != 2.0 || given["applying"] != false {
		t.Fatalf("all members: %v", given)
	}
	if got := owner.must(http.StatusOK, "GET", base+"/grants?user_id="+member.user.String(), nil)["items"].([]any); len(got) != 1 {
		t.Fatalf("the member's grants: %v", got)
	}
	apps := func(c client) map[string]any {
		t.Helper()
		items := c.must(http.StatusOK, "GET", base+"/apps", nil)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("a refused choice enabled the app: %v", items)
		}
		return items[0].(map[string]any)
	}
	everyone, _ := apps(owner)["everyone_role"].(map[string]any)
	if everyone["role"] != "writer" || everyone["collection"] != "Everyone" || everyone["collection_id"] != given["collection_id"] {
		t.Fatalf("the owner's list: %v", everyone)
	}
	if got := apps(member); got["everyone_role"] != nil {
		t.Fatalf("a member's list: %v", got)
	}

	owner.must(http.StatusOK, "PATCH", base+"/role-collections/"+given["collection_id"].(string), map[string]any{"on_join": false})
	refused = owner.must(http.StatusConflict, "PUT", base+"/apps/notes", map[string]any{"default_role": "new_members"})
	if refused["type"] != "urn:matura:problem:everyone-not-on-join" {
		t.Fatalf("not given to who joins: %v", refused)
	}
	owner.must(http.StatusOK, "PUT", base+"/apps/notes", map[string]any{"default_role": "off"})
	if got := owner.must(http.StatusOK, "GET", base+"/grants?user_id="+member.user.String(), nil)["items"].([]any); len(got) != 0 {
		t.Fatalf("after off: %v", got)
	}
}
