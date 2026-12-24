// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/lifecycle"
)

func distinct(items []map[string]any) int {
	seen := map[any]bool{}
	for _, it := range items {
		seen[it["id"]] = true
	}
	return len(seen)
}

// TestLargeAccessReview: a review with many items is answered with their number instead, its items are read in pages,
// and completing it answers 202 until the lifecycle worker has applied the rest.
func TestLargeAccessReview(t *testing.T) {
	const people = 2500
	d := newDirectory(t, people)
	if _, err := d.su.Exec(context.Background(), `INSERT INTO role_grant (id, tenant_id, app_id, subject_type, subject_id, role,
		status, version) SELECT gen_random_uuid(), $1, (SELECT id FROM app WHERE slug = 'devflow'), 'user', md5('u' || n)::uuid,
		'operator', 'active', 1 FROM generate_series(1, $2) n`, d.tid, people); err != nil {
		t.Fatal(err)
	}
	base := "/v1/tenants/" + d.tid + "/access-reviews"
	due := time.Now().Add(48 * time.Hour)
	small := d.owner.must(http.StatusCreated, "POST", base, map[string]any{"name": "small", "due_at": due, "apps": []string{"none"}})
	if small["item_count"] != 1.0 || len(small["items"].([]any)) != 1 || small["items_truncated"] != nil {
		t.Errorf("a small review: %v", small)
	}
	rev := d.owner.must(http.StatusCreated, "POST", base, map[string]any{"name": "Q4", "due_at": due})
	id := rev["id"].(string)
	for name, r := range map[string]map[string]any{"started": rev, "read": d.owner.must(http.StatusOK, "GET", base+"/"+id, nil)} {
		if items, ok := r["items"].([]any); !ok || len(items) != 0 || r["items_truncated"] != true || r["item_count"] != people+1.0 {
			t.Errorf("%s: items %v, truncated %v, count %v", name, r["items"], r["items_truncated"], r["item_count"])
		}
	}
	items, calls := pages(d.owner, base+"/"+id+"/items", 1000, nil)
	if len(items) != people+1 || distinct(items) != len(items) || calls != 3 {
		t.Errorf("%d items, %d distinct, in %d pages", len(items), distinct(items), calls)
	}
	d.owner.must(http.StatusBadRequest, "GET", base+"/"+id+"/items?cursor=x", nil)
	outsider := client{t: t, srv: d.owner.srv, user: uuid.MustParse(d.person(t, 1))}
	outsider.must(http.StatusForbidden, "GET", base+"/"+id+"/items", nil)

	done := d.owner.must(http.StatusAccepted, "POST", base+"/"+id+":complete", nil)
	if done["status"] != "completing" || done["completed_at"] != nil {
		t.Fatalf("completing: %v", done)
	}
	d.owner.must(http.StatusUnprocessableEntity, "POST", base+"/"+id+":complete", nil)
	d.owner.must(http.StatusUnprocessableEntity, "PATCH", base+"/"+id+"/items/"+items[0]["id"].(string), map[string]any{"decision": "keep"})
	if _, _, err := (&lifecycle.Purger{Store: d.store}).Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	done = d.owner.must(http.StatusOK, "GET", base+"/"+id, nil)
	if done["status"] != "completed" || done["revoked"] != float64(people) || done["kept"] != 1.0 ||
		done["completed_by"] != d.owner.user.String() {
		t.Errorf("completed: %v", done)
	}
}

// TestAgentConsentsInPages: who sends no limit gets up to 1,000 consents and a cursor when there are more.
func TestAgentConsentsInPages(t *testing.T) {
	const people = 1100
	d := newDirectory(t, people)
	agent := uuid.New()
	if _, err := d.su.Exec(context.Background(), `WITH a AS (INSERT INTO app_user (id, kind, status, version)
			VALUES ($1, 'agent', 'active', 1) RETURNING id)
		INSERT INTO agent (id, tenant_id, kind, name, client_id, client_uuid, status, version)
		SELECT id, $2, 'agent', 'helper', 'agent-helper', 'c', 'active', 1 FROM a`, agent, d.tid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.su.Exec(context.Background(), `INSERT INTO agent_consent (id, tenant_id, agent_id, user_id, status, version, granted_at)
		SELECT gen_random_uuid(), $1, $2, md5('u' || n)::uuid, 'active', 1, now() - make_interval(mins => n / 3)
		FROM generate_series(1, $3) n`, d.tid, agent, people); err != nil {
		t.Fatal(err)
	}
	path := "/v1/tenants/" + d.tid + "/agents/" + agent.String() + "/consents"
	if all, calls := pages(d.owner, path, 250, nil); len(all) != people || distinct(all) != people || calls != 5 {
		t.Errorf("%d consents, %d distinct, in %d pages", len(all), distinct(all), calls)
	}
	first := d.owner.must(http.StatusOK, "GET", path, nil)
	rest := d.owner.must(http.StatusOK, "GET", path+"?cursor="+first["next_cursor"].(string), nil)
	if a, b := len(first["items"].([]any)), len(rest["items"].([]any)); a != 1000 || b != people-1000 || rest["next_cursor"] != nil {
		t.Errorf("without a limit: %d, then %d, next %v", a, b, rest["next_cursor"])
	}
	d.owner.must(http.StatusBadRequest, "GET", path+"?limit=0", nil)
}
