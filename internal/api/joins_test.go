// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestJoinsAPI: role collections in invitations (JSON and CSV), sign-up links and directory group mappings, the
// organisation's access state on GET /v1/tenants/{tid}, and "Keep all" (docs/review/2026-11-30-portals-roles-linking.md
// §2.3 to §2.6, work package B2).
func TestJoinsAPI(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login"))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/other", launchable("other", "https://other.example.com/go"))
	owner := client{t: t, srv: srv, user: ids.New()}
	admin := client{t: t, srv: srv, user: ids.New()}
	member := client{t: t, srv: srv, user: ids.New()}
	for _, c := range []client{admin, member} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme-j", "name": "Acme"})["id"].(string)
	testdb.BeforeAccessChange(t, pool, uuid.MustParse(tid)) // an organisation an upgrade found
	base := "/v1/tenants/" + tid
	for _, c := range []client{admin, member} {
		owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": c.user})
	}
	owner.must(http.StatusOK, "PATCH", base+"/members/"+admin.user.String(), map[string]any{"tenant_role": "admin"})
	for _, app := range []string{"notes", "other"} { // after they joined: they hold nothing
		owner.must(http.StatusOK, "PUT", base+"/apps/"+app, nil)
	}

	// the access state: owners and admins read it on the tenant, members do not; nothing to keep before the change
	access := func(c client) map[string]any {
		t.Helper()
		a, _ := c.must(http.StatusOK, "GET", base, nil)["access"].(map[string]any)
		return a
	}
	if a := access(owner); a == nil || a["changed_at"] != nil || a["to_review"] != 0.0 || a["reviewed_at"] != nil {
		t.Fatalf("before the change: %v", a)
	}
	if access(admin) == nil || access(member) != nil {
		t.Fatalf("who sees the access state: admin %v, member %v", access(admin), access(member))
	}
	if code, _ := owner.do("POST", base+"/access:keep", nil); code != http.StatusConflict {
		t.Fatalf("keep before the change: %d", code)
	}
	if code, _ := member.do("POST", base+"/access:keep", nil); code != http.StatusForbidden {
		t.Fatalf("a member keeps: %d", code)
	}
	if _, err := st.ChangeAccessModel(ctx, nil, 10); err != nil {
		t.Fatal(err)
	}
	if a := access(owner); a["changed_at"] == nil || a["admins_granted"] != 2.0 || a["to_review"] != 2.0 {
		t.Fatalf("after the change: %v", a)
	}
	kept := admin.must(http.StatusOK, "POST", base+"/access:keep", nil)
	if kept["to_review"] != 0.0 || kept["reviewed_at"] == nil || kept["admins_granted"] != 2.0 {
		t.Fatalf("kept: %v", kept)
	}
	if a := access(owner); a["to_review"] != 0.0 || a["reviewed_at"] != kept["reviewed_at"] {
		t.Fatalf("after keeping: %v", a)
	}

	// collections; a full one (an app's owner role) is fine for invitations, not for sign-up links
	analyst := owner.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Analyst",
		"items": []map[string]any{{"app": "notes", "role": "viewer"}, {"app": "other", "role": "viewer"}}})
	cid := analyst["id"].(string)
	full := owner.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Full",
		"items": []map[string]any{{"app": "notes", "role": "boss"}}})["id"].(string)

	// an invitation names collections; the person who accepts gets their roles, and no default role
	inv := owner.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": "ivy@example.test",
		"collections": []string{cid}})
	if cols, _ := inv["collections"].([]any); len(cols) != 1 || cols[0] != cid {
		t.Fatalf("invitation: %v", inv)
	}
	if code, _ := owner.do("POST", base+"/invitations", map[string]any{"email": "x@example.test",
		"collections": []string{ids.New().String()}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown collection: %d", code)
	}
	ivy := client{t: t, srv: srv, user: ids.New(), email: "ivy@example.test"}
	ivy.must(http.StatusOK, "POST", "/v1/invitations:accept", map[string]any{"token": tokenOf(t, inv["accept_url"].(string))})
	if items := launcherItems(ivy, tid); len(items) != 2 {
		t.Fatalf("ivy's tiles: %v", items)
	}
	plain := owner.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": "pat@example.test"})
	pat := client{t: t, srv: srv, user: ids.New(), email: "pat@example.test"}
	pat.must(http.StatusOK, "POST", "/v1/invitations:accept", map[string]any{"token": tokenOf(t, plain["accept_url"].(string))})
	if items := launcherItems(pat, tid); len(items) != 0 {
		t.Fatalf("an invitation that names nothing gives nothing: %v", items)
	}

	// the CSV column names collections, separated by ";"
	res, body := owner.keyed(base+"/invitations:bulk", "bulk-collections", "text/csv",
		"email,collections\nnat@example.test,analyst; full\nbad@example.test,nope\n")
	var bulk struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &bulk); err != nil || res.StatusCode != http.StatusOK || len(bulk.Results) != 2 ||
		bulk.Results[0]["status"] != "invited" || bulk.Results[1]["status"] != "error" {
		t.Fatalf("bulk: %d %s", res.StatusCode, body)
	}
	for _, i := range owner.must(http.StatusOK, "GET", base+"/invitations", nil)["items"].([]any) {
		if i := i.(map[string]any); i["email"] == "nat@example.test" && len(i["collections"].([]any)) != 2 {
			t.Fatalf("collections by name: %v", i)
		}
	}

	// a sign-up link: collections, never a full one; grant_defaults is off unless asked
	link := owner.must(http.StatusCreated, "POST", base+"/signup-links", map[string]any{"label": "Analysts",
		"collections": []string{cid}})
	if cols, _ := link["collections"].([]any); len(cols) != 1 || cols[0] != cid || link["grant_defaults"] != false {
		t.Fatalf("link: %v", link)
	}
	if code, _ := owner.do("POST", base+"/signup-links", map[string]any{"label": "Full",
		"collections": []string{full}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a link with a full collection: %d", code)
	}
	lou := client{t: t, srv: srv, user: ids.New()}
	lou.must(http.StatusOK, "POST", "/v1/signup:join", map[string]any{"code": codeOf(t, link)})
	if items := launcherItems(lou, tid); len(items) != 2 {
		t.Fatalf("lou's tiles: %v", items)
	}

	// a directory group mapped to a collection, beside one mapped to a role
	if code, _ := owner.do("POST", base+"/scim/group-mappings", map[string]any{"group": "Eng", "app": "notes",
		"role": "viewer", "collection_id": cid}); code != http.StatusUnprocessableEntity {
		t.Fatalf("both a role and a collection: %d", code)
	}
	if code, _ := owner.do("POST", base+"/scim/group-mappings", map[string]any{"group": "Eng",
		"collection_id": ids.New().String()}); code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown collection: %d", code)
	}
	if code, _ := member.do("POST", base+"/scim/group-mappings", map[string]any{"group": "Eng",
		"collection_id": cid}); code != http.StatusForbidden {
		t.Fatalf("a member maps: %d", code)
	}
	m := admin.must(http.StatusCreated, "POST", base+"/scim/group-mappings", map[string]any{"group": "Eng",
		"collection_id": cid})
	if m["collection_id"] != cid || m["collection"] != "Analyst" || m["group"] != "Eng" || m["app"] != nil {
		t.Fatalf("mapping to a collection: %v", m)
	}
	owner.must(http.StatusCreated, "POST", base+"/scim/group-mappings", map[string]any{"group": "eng", "app": "notes",
		"role": "viewer"})
	list := owner.must(http.StatusOK, "GET", base+"/scim/group-mappings", nil)["items"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["app"] != "notes" || list[1].(map[string]any)["collection_id"] != cid {
		t.Fatalf("mappings: %v", list)
	}
	found := false
	for _, a := range owner.must(http.StatusOK, "GET", base+"/role-collections/"+cid+"/assignments", nil)["items"].([]any) {
		a := a.(map[string]any)
		found = found || (a["id"] == m["id"] && a["subject"] == "group" && a["source"] == "directory")
	}
	if !found {
		t.Fatal("the mapping is not the collection's assignment to the group")
	}
	owner.must(http.StatusNoContent, "DELETE", base+"/scim/group-mappings/"+m["id"].(string), nil)
	if list := owner.must(http.StatusOK, "GET", base+"/scim/group-mappings", nil)["items"].([]any); len(list) != 1 {
		t.Fatalf("after removing the collection's mapping: %v", list)
	}
	owner.must(http.StatusNotFound, "DELETE", base+"/scim/group-mappings/"+m["id"].(string), nil)
}

// TestNewOrganisationAccessAPI: an organisation made through the API follows access only through roles at once.
func TestNewOrganisationAccessAPI(t *testing.T) {
	srv, _, _, _ := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login"))
	owner := client{t: t, srv: srv, user: ids.New()}
	admin := client{t: t, srv: srv, user: ids.New()}
	admin.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme-n", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	owner.must(http.StatusOK, "PUT", base+"/apps/notes", nil)
	owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": admin.user,
		"tenant_role": "admin"})

	a, _ := owner.must(http.StatusOK, "GET", base, nil)["access"].(map[string]any)
	if a == nil || a["changed_at"] == nil || a["admins_granted"] != 0.0 || a["to_review"] != 0.0 {
		t.Fatalf("access: %v", a)
	}
	if items := launcherItems(admin, tid); len(items) != 0 {
		t.Fatalf("an admin given nothing: %v", items)
	}
	if items := launcherItems(owner, tid); items["notes"] == nil {
		t.Fatalf("the owner: %v", items)
	}
	changed := owner.must(http.StatusOK, "GET", base+"/audit?action=tenant.access.changed", nil)["items"].([]any)
	if len(changed) != 0 {
		t.Fatalf("audit: %v", changed)
	}
}
