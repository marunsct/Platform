// SPDX-License-Identifier: Apache-2.0

package maturapg_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

const (
	T3 = "0192b7a4-6000-7000-8000-000000000003"
	T4 = "0192b7a4-6000-7000-8000-000000000004"
	U2 = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d12"
	U3 = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d13"
)

func tenantRow(id, status string, version int64) map[string]any {
	return map[string]any{"id": id, "slug": "t-" + id[len(id)-1:], "name": "T", "kind": "company", "status": status,
		"data_mode_default": "shared", "version": version}
}

// TestBootstrapPagesAndRepairs: after an expired cursor the SDK reads the index and a tenant's snapshot a page at a
// time (three pages), applies each, and repairs what a snapshot cannot carry: a role deleted meanwhile (and its
// grant), a tenant that turned the app off, one being deleted and one purged, each hook run once.
func TestBootstrapPagesAndRepairs(t *testing.T) {
	pool, _ := contractDB(t)
	ctx := context.Background()
	c := maturapg.NewContract()
	var mu sync.Mutex
	hooks := map[string]int{}
	for _, typ := range []string{"matura.tenant_app.disabled", "matura.tenant.deleting", "matura.tenant.deleted"} {
		c.On(typ, func(_ context.Context, _ maturapg.Executor, e *matura.Event) error {
			mu.Lock()
			defer mu.Unlock()
			hooks[e.Type+" "+e.TenantID]++
			return nil
		})
	}
	if err := c.Create(ctx, pool, false); err != nil {
		t.Fatal(err)
	}
	// what the app held before it stopped reading: role "old" with a grant, and tenants T1 to T4
	seed := []*matura.Event{
		ev("s1", "app.role.created", "app_role", 2, map[string]any{"name": "old", "permissions": []string{}}),
		ev("s2", "app.role.created", "app_role", 3, map[string]any{"name": "editor", "permissions": []string{}}),
	}
	for i, id := range []string{T1, T2, T3, T4} {
		seed = append(seed, ev(fmt.Sprint("t", i), "tenant.created", "tenant", 10, tenantRow(id, "active", 10)))
	}
	seed = append(seed, ev("g1", "grant.added", "grant", 11, map[string]any{"id": "0192b7a4-7000-7000-8000-0000000000a1",
		"tenant_id": T1, "subject_type": "user", "subject_id": U1, "role": "old", "status": "active"}))
	if err := inTx(t, pool, func(tx pgx.Tx) error {
		for _, e := range seed {
			if _, err := c.Apply(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var calls []string
	editor := map[string]any{"name": "editor", "permissions": []string{"note.read"}, "version": 3}
	member := func(u string, v int64) map[string]any {
		return map[string]any{"tenant_id": T1, "user_id": u, "tenant_role": "member", "status": "active", "version": v}
	}
	user := func(u string, v int64) map[string]any {
		return map[string]any{"id": u, "status": "active", "version": v}
	}
	pages := map[string]map[string]any{
		// the index: T1 has the app; T2 turned it off, T4 is being deleted; T3 is in neither list (purged)
		"index:": {"cursor": 7, "as_of_version": 50, "roles": []any{editor}, "tenants": []string{T1}, "next_page": "i2"},
		"index:i2": {"cursor": 8, "as_of_version": 51, "roles": []any{editor}, "tenants_left": []any{
			map[string]any{"tenant": tenantRow(T2, "active", 10), "app_status": "disabled", "app_version": 40},
			map[string]any{"tenant": tenantRow(T4, "deleting", 45), "app_status": "enabled", "app_version": 9}}},
		// T1 in three pages: memberships, then users, then grants
		T1 + ":": {"cursor": 7, "tenant": tenantRow(T1, "active", 10), "roles": []any{editor},
			"memberships": []any{member(U1, 20), member(U2, 21)}, "next_page": "p2"},
		T1 + ":p2": {"cursor": 7, "tenant": tenantRow(T1, "active", 10), "roles": []any{editor},
			"memberships": []any{member(U3, 22)}, "users": []any{user(U1, 23)}, "next_page": "p3"},
		T1 + ":p3": {"cursor": 7, "tenant": tenantRow(T1, "active", 10), "roles": []any{editor},
			"users": []any{user(U2, 24), user(U3, 25)}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/apps/notes/snapshot":
			key := r.URL.Query().Get("tenant")
			if key == "" {
				key = "index"
			}
			page, ok := pages[key+":"+r.URL.Query().Get("page")]
			if !ok || r.URL.Query().Get("limit") != "2" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(page)
		case "/v1/apps/notes/changes":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "next_cursor": "7", "has_more": false})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	s := &maturapg.Sync{Client: matura.NewClient(srv.URL, "notes", "secret"), App: "notes", Contract: c, DB: pool,
		SnapshotLimit: 2}
	for range 2 { // a second bootstrap repeats nothing a hook saw
		if _, err := s.Bootstrap(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Contains(calls, "/v1/apps/notes/snapshot?limit=2&page=p3&tenant="+T1) {
		t.Fatalf("pages not read: %v", calls)
	}
	got := rowsJSON(t, pool, `SELECT (SELECT string_agg(name || ':' || status, ',' ORDER BY name) FROM matura_app_role) AS roles,
		(SELECT string_agg(role || ':' || status, ',') FROM matura_role_grant) AS grants,
		(SELECT string_agg(right(id::text, 1) || ':' || status, ',' ORDER BY id) FROM matura_tenant) AS tenants,
		(SELECT count(*) FROM matura_membership) AS members, (SELECT count(*) FROM matura_user WHERE version > 0) AS users,
		(SELECT cursor FROM matura_sync_cursor) AS cursor`)
	want := "[map[cursor:7 grants:old:revoked members:3 roles:editor:active,old:deleted tenants:1:active,2:active,3:deleted,4:deleting users:3]]"
	if fmt.Sprint(got) != want {
		t.Fatalf("rows = %v\nwant   %v", got, want)
	}
	wantHooks := map[string]int{"matura.tenant_app.disabled " + T2: 1, "matura.tenant.deleting " + T4: 1,
		"matura.tenant.deleted " + T3: 1}
	if fmt.Sprint(hooks) != fmt.Sprint(wantHooks) {
		t.Fatalf("hooks = %v, want %v", hooks, wantHooks)
	}
}
