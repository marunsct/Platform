// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/testdb"
)

func launchable(slug, url string) map[string]any {
	return map[string]any{
		"slug": slug, "name": slug + " app",
		"auth":         map[string]any{"redirect_uris": []string{"https://" + slug + ".example.com/cb"}, "public_client": true},
		"roles":        []map[string]any{{"name": "boss", "permissions": []string{"*"}}, {"name": "viewer", "permissions": []string{"x.read"}}},
		"default_role": "viewer", "owner_role": "boss",
		"launch": map[string]any{"url": url, "description": "Opens " + slug},
	}
}

func launcherItems(c client, tid string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, it := range c.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/launcher", nil)["items"].([]any) {
		it := it.(map[string]any)
		out[it["app"].(string)] = it
	}
	return out
}

// TestLauncher: the apps a person may open in an organisation (access features §3).
func TestLauncher(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login?org={tenant}"))
	plain := launchable("plain", "")
	delete(plain, "launch")
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/plain", plain)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/other", launchable("other", "https://other.example.com/go"))
	if code, _ := op.do("PUT", "/admin/v1/apps/evil", launchable("evil", "https://phish.example.net/")); code != http.StatusUnprocessableEntity {
		t.Fatalf("a launch address off the app's origin: %d", code)
	}

	owner := client{t: t, srv: srv, user: ids.New()}
	member := client{t: t, srv: srv, user: ids.New()}
	stranger := client{t: t, srv: srv, user: ids.New()}
	member.must(http.StatusOK, "GET", "/v1/me", nil)
	acme := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme-co", "name": "Acme"})
	tid := acme["id"].(string)
	testdb.BeforeAccessChange(t, pool, uuid.MustParse(tid)) // joining gives default roles
	for _, app := range []string{"notes", "plain", "other"} {
		owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+app, nil)
	}
	// the owner holds each app's owner role implicitly, and the default role from creating it
	items := launcherItems(owner, tid)
	if len(items) != 3 || items["notes"]["url"] != "https://notes.example.com/login?org=acme-co" ||
		items["notes"]["launchable"] != true || items["notes"]["description"] != "Opens notes" {
		t.Fatalf("owner: %v", items)
	}
	if p := items["plain"]; p["launchable"] != false || p["reason"] != "no-launch-url" || p["url"] != nil {
		t.Fatalf("an app without a launch address, to an owner: %v", p)
	}
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members", map[string]any{"user_id": member.user})
	// the member has the default role of every enabled app; plain is not launchable, so members do not see it
	items = launcherItems(member, tid)
	if len(items) != 2 || items["notes"] == nil || items["other"] == nil {
		t.Fatalf("member: %v", items)
	}
	// no role, no tile
	for _, g := range member.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/grants", nil)["items"].([]any) {
		g := g.(map[string]any)
		if g["subject_id"] == member.user.String() && g["app"] == "other" {
			owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/grants/"+g["id"].(string), nil)
		}
	}
	if items = launcherItems(member, tid); len(items) != 1 || items["notes"] == nil {
		t.Fatalf("member without a role in other: %v", items)
	}
	// a workspace-only grant counts
	ws := owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/workspaces", map[string]any{"name": "W"})
	owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/grants", map[string]any{"app": "other",
		"user_id": member.user, "role": "viewer", "workspace_id": ws["id"]})
	if items = launcherItems(member, tid); items["other"] == nil {
		t.Fatalf("member with a workspace grant: %v", items)
	}
	// a disabled app is gone
	owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/apps/notes", nil)
	if items = launcherItems(member, tid); items["notes"] != nil {
		t.Fatalf("a disabled app: %v", items)
	}
	// another organisation's member, and an operator without support access, learn nothing
	if code, _ := stranger.do("GET", "/v1/tenants/"+tid+"/launcher", nil); code != http.StatusNotFound {
		t.Fatalf("stranger: %d", code)
	}
	if code, _ := op.do("GET", "/v1/tenants/"+tid+"/launcher", nil); code != http.StatusForbidden {
		t.Fatalf("operator without support access: %d", code)
	}
}
