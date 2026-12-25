// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
)

// feeds are the operations with a cursor that are not lists: they have a paging of their own.
var feeds = []string{"getAppChanges", "getAppSnapshot"}

// pagedOperations returns the path of every GET of the document that takes a cursor, by operation id.
func pagedOperations(t *testing.T) map[string]string {
	t.Helper()
	doc := loadOpenAPI(t)
	out := map[string]string{}
	for path, item := range doc["paths"].(map[string]any) {
		get, _ := item.(map[string]any)["get"].(map[string]any)
		params, _ := get["parameters"].([]any)
		for _, p := range params {
			p := p.(map[string]any)
			if ref, ok := p["$ref"].(string); ok {
				p = resolveRef(doc, ref).(map[string]any)
			}
			if id := get["operationId"].(string); p["name"] == "cursor" && !slices.Contains(feeds, id) {
				out[id] = path
			}
		}
	}
	return out
}

// TestEveryListIsPagedAlike: one loop walks every list of the document to its end, an item at a time. Items is always
// an array; next_cursor is left out on the last page (null in the audit lists); a limit that is no number is 400, one
// above the most is the most; a cursor the list did not return is 400.
func TestEveryListIsPagedAlike(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	owner := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	var tid string
	for _, slug := range []string{"globex", "initech", "acme"} {
		tid = owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
	}
	base := "/v1/tenants/" + tid
	owner.must(http.StatusOK, "PUT", base+"/apps/devflow", nil)
	collection := owner.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Staff",
		"items": []any{map[string]any{"app": "devflow", "role": "operator"}}})["id"].(string)
	for i := range 3 {
		c := client{t: t, srv: srv, user: ids.New()}
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": c.user})
		owner.must(http.StatusCreated, "POST", base+"/role-collections/"+collection+"/assignments", map[string]any{"user_id": c.user})
		owner.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": "devflow", "user_id": c.user, "role": "admin"})
		owner.must(http.StatusCreated, "POST", base+"/workspaces", map[string]any{"name": fmt.Sprint("W", i)})
		owner.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": fmt.Sprintf("p%d@example.test", i)})
		op.must(http.StatusCreated, "POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test", "passed": true})
	}
	review := owner.must(http.StatusCreated, "POST", base+"/access-reviews",
		map[string]any{"name": "Q4", "due_at": time.Now().Add(48 * time.Hour)})["id"].(string)
	agent := ids.New()
	execAsOperator(t, pool, `INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'agent', 'active', 1)`, agent)
	execAsOperator(t, pool, `INSERT INTO agent (id, tenant_id, kind, name, client_id, client_uuid, status, version)
		VALUES ($1, $2, 'agent', 'helper', 'agent-helper', 'c', 'active', 1)`, agent, tid)
	execAsOperator(t, pool, `INSERT INTO agent_oversight (tenant_id, app_id, event_id, kind, agent_id, person_id, action, occurred_at)
		SELECT $2::uuid, a.id, 'e' || n, 'stop', $1::uuid, $3::uuid, 'a', now() FROM app a, generate_series(1, 3) n`, agent, tid, owner.user)
	execAsOperator(t, pool, `INSERT INTO data_run (id, tenant_id, app_id, service, kind, state, runner, actor)
		SELECT gen_random_uuid(), $1::uuid, a.id, 'main', 'plan', 'queued', 'matura', '{}' FROM app a, generate_series(1, 3)`, tid)
	execAsOperator(t, pool, `WITH u AS (INSERT INTO usage_event (tenant_id, app_id, meter, quantity, event_id, occurred_at)
			SELECT $1::uuid, a.id, 'calls', 1, 'e' || n, now() FROM app a, generate_series(1, 3) n RETURNING *)
		SELECT 1 FROM u`, tid)
	execAsOperator(t, pool, `INSERT INTO billing_dead_letter (provider, tenant_id, app_id, event_id, status, error)
		SELECT 'lago', tenant_id, app_id, event_id, 422, 'refused' FROM usage_event ORDER BY event_id`)

	// what stands in the path instead of its parameters
	in := map[string]string{"{tid}": tid, "{app}": "devflow", "{service}": "main"}
	id := map[string]string{"listAgentConsents": agent.String(), "listAgentOversight": agent.String(), "listAccessReviewItems": review,
		"listRoleCollectionAssignments": collection, "listControlTenants": "tenant-mfa"}
	// the lists with something in them here
	atLeast := map[string]int{"listTenants": 3, "adminListTenants": 3, "listUsers": 4, "listEvidence": 3,
		"listBillingDeadLetters": 3, "listDataRuns": 3, "listBindingDataRuns": 3, "listAudit": 3, "adminListAudit": 3,
		"listAgentOversight": 3, "listMembers": 4, "listGrants": 3, "listWorkspaces": 3, "listInvitations": 3, "listAccessReviewItems": 3,
		"listRoleCollectionAssignments": 3, "listControlTenants": 3}

	lists := pagedOperations(t)
	if len(lists) < 20 {
		t.Fatalf("only %d lists in the document", len(lists))
	}
	for name := range atLeast {
		if lists[name] == "" {
			t.Errorf("%s takes no cursor", name)
		}
	}
	for name, path := range lists {
		t.Run(name, func(t *testing.T) {
			for param, value := range in {
				path = strings.ReplaceAll(path, param, value)
			}
			path = strings.ReplaceAll(path, "{id}", id[name])
			c := owner
			if strings.HasPrefix(path, "/admin/") {
				c = op
			}
			c.t = t
			key := func(item any) string { return fmt.Sprint(item) }
			whole := c.must(http.StatusOK, "GET", path+"?limit=5000", nil)
			want, ok := whole["items"].([]any)
			if !ok || len(want) < atLeast[name] {
				t.Fatalf("items: %v, want at least %d", whole["items"], atLeast[name])
			}
			next, given := whole["next_cursor"]
			if audit := name == "listAudit" || name == "adminListAudit"; given != audit || next != nil {
				t.Errorf("the last page's next_cursor: %v (there: %v)", next, given)
			}
			got, n := pages(c, path, 1, nil)
			if len(got) != len(want) || n != max(len(want), 1) {
				t.Errorf("%d items in %d pages, want %d in as many", len(got), n, len(want))
			} else {
				for i := range got {
					if key(got[i]) != key(want[i]) {
						t.Errorf("item %d of the walk is %v, of the whole list %v", i, got[i], want[i])
					}
				}
			}
			for _, bad := range []string{"limit=abc", "limit=0", "limit=-1", "cursor=not-a-cursor"} {
				c.must(http.StatusBadRequest, "GET", path+"?"+bad, nil)
			}
		})
	}

	// the name the cursor of the users had before
	first := op.must(http.StatusOK, "GET", "/admin/v1/users?limit=1", nil)
	last := first["items"].([]any)[0].(map[string]any)["id"].(string)
	byAfter := op.must(http.StatusOK, "GET", "/admin/v1/users?limit=1&after="+last, nil)
	byCursor := op.must(http.StatusOK, "GET", "/admin/v1/users?limit=1&cursor="+first["next_cursor"].(string), nil)
	if fmt.Sprint(byAfter) != fmt.Sprint(byCursor) {
		t.Errorf("after: %v, cursor: %v", byAfter, byCursor)
	}
	op.must(http.StatusBadRequest, "GET", "/admin/v1/users?q=%00", nil)

	// lists that hold everything at once: an array, also when there is nothing
	fresh := client{t: t, srv: srv, user: ids.New()}
	base = "/v1/tenants/" + fresh.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "fresh", "name": "Fresh"})["id"].(string)
	for _, path := range []string{base + "/scim/tokens", base + "/scim/group-mappings", base + "/role-collections",
		base + "/apps", base + "/audit/sinks", base + "/domains", base + "/launcher", "/v1/me/consents"} {
		if out := fresh.must(http.StatusOK, "GET", path, nil); out["items"] == nil {
			t.Errorf("%s: %v", path, out)
		}
	}
}
