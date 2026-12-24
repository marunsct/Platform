// SPDX-License-Identifier: Apache-2.0

package maturapg_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

// fakeMaturad serves the app endpoints the SDK calls, recording each request.
type fakeMaturad struct {
	mu      sync.Mutex
	calls   []string
	changes func(cursor string) (int, any)
}

func (f *fakeMaturad) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.RequestURI())
	f.mu.Unlock()
	if u, p, ok := r.BasicAuth(); !ok || u != "notes" || p != "secret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	tenant := map[string]any{"id": T1, "slug": "acme", "name": "Acme", "kind": "company", "status": "active",
		"data_mode_default": "shared", "version": 10}
	switch r.URL.Path {
	case "/v1/apps/notes/snapshot":
		if r.URL.Query().Get("tenant") == "" {
			reply(200, map[string]any{"cursor": 7, "tenants": []string{T1}, "roles": []any{map[string]any{
				"name": "editor", "permissions": []string{"note.read"}, "version": 3}}})
			return
		}
		reply(200, map[string]any{"cursor": 7, "tenant": tenant, "workspaces": []any{}, "users": []any{map[string]any{
			"id": U1, "email": "ada@example.test", "status": "active", "version": 4}},
			"memberships": []any{map[string]any{"tenant_id": T1, "user_id": U1, "tenant_role": "member",
				"status": "active", "version": 5}}, "grants": []any{},
			"placement": map[string]any{"tenant_id": T1, "mode": "schema", "state": "ready", "version": 6},
			"roles":     []any{}})
	case "/v1/apps/notes/changes":
		reply(f.changes(r.URL.Query().Get("cursor")))
	case "/v1/apps/notes/placements/" + T1:
		body, _ := io.ReadAll(r.Body)
		reply(200, map[string]any{"tenant_id": T1, "mode": "schema", "state": "ready", "manager": "app",
			"location_label": string(body), "version": 6})
	case "/v1/apps/notes/placements/" + T1 + "/credentials":
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		reply(200, map[string]any{"host": "db", "port": 5432, "user": "notes_" + req["purpose"],
			"expires_at": "2026-10-17T10:00:00Z"})
	case "/v1/apps/notes/placements/" + T1 + ":ready", "/v1/apps/notes/placements/" + T1 + ":deleted":
		reply(200, map[string]any{"tenant_id": T1, "state": "ready"})
	default:
		reply(404, map[string]any{"detail": "no placement for this tenant"})
	}
}

func change(id string, version int64, role string) map[string]any {
	return map[string]any{"id": id, "type": "matura.membership.updated", "data": map[string]any{
		"object": "membership", "version": version, "membership": map[string]any{"tenant_id": T1, "user_id": U1,
			"tenant_role": role, "status": "active"}}}
}

func TestSyncBootstrapAndCatchUp(t *testing.T) {
	pool, _ := contractDB(t)
	ctx := context.Background()
	f := &fakeMaturad{}
	expired := true
	f.changes = func(cursor string) (int, any) {
		switch cursor {
		case "7":
			if expired { // the first read finds the cursor too old: bootstrap again
				expired = false
				return 410, map[string]any{"detail": "cursor expired"}
			}
			return 200, map[string]any{"items": []any{change("evt_8", 8, "admin"), nil}, "next_cursor": "8", "has_more": true}
		case "8":
			return 200, map[string]any{"items": []any{change("evt_8", 8, "admin"), change("evt_9", 9, "owner")},
				"next_cursor": "9", "has_more": false}
		}
		return 200, map[string]any{"items": []any{}, "next_cursor": cursor, "has_more": false}
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s := &maturapg.Sync{Client: matura.NewClient(srv.URL+"/", "notes", "secret"), App: "notes",
		Contract: maturapg.NewContract(), DB: pool}
	n, err := s.CatchUp(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("applied = %d, want 2 (evt_8 once, evt_9)", n)
	}
	got := rowsJSON(t, pool, `SELECT t.data_mode, t.placement_version, m.tenant_role, m.version,
		(SELECT cursor FROM matura_sync_cursor) AS cursor, (SELECT count(*) FROM matura_app_role) AS roles
		FROM matura_tenant t JOIN matura_membership m ON m.tenant_id = t.id`)
	if fmt.Sprint(got) != "[map[cursor:9 data_mode:schema placement_version:6 roles:1 tenant_role:owner version:9]]" {
		t.Fatalf("rows = %v", got)
	}
	if n, err := s.CatchUp(ctx, 0); err != nil || n != 0 {
		t.Fatalf("again: %d, %v", n, err)
	}
	want := fmt.Sprint([]string{
		"GET /v1/apps/notes/snapshot?limit=1000", "GET /v1/apps/notes/snapshot?limit=1000&tenant=" + T1,
		"GET /v1/apps/notes/changes?cursor=7&limit=500",
		"GET /v1/apps/notes/snapshot?limit=1000", "GET /v1/apps/notes/snapshot?limit=1000&tenant=" + T1,
		"GET /v1/apps/notes/changes?cursor=7&limit=500", "GET /v1/apps/notes/changes?cursor=8&limit=500",
		"GET /v1/apps/notes/changes?cursor=9&limit=500",
	})
	if fmt.Sprint(f.calls) != want {
		t.Fatalf("calls:\n%v\nwant\n%v", f.calls, want)
	}
}

func TestSyncPrunesTheInboxOnceAnHour(t *testing.T) {
	pool, _ := contractDB(t)
	ctx := context.Background()
	f := &fakeMaturad{changes: func(cursor string) (int, any) {
		return 200, map[string]any{"items": []any{}, "next_cursor": cursor, "has_more": false}
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	s := &maturapg.Sync{Client: matura.NewClient(srv.URL, "notes", "secret"), App: "notes",
		Contract: maturapg.NewContract(), DB: pool}
	now := time.Now()
	s.SetPruneClock(func() time.Time { return now })
	run := func(want string) {
		t.Helper()
		if _, err := s.CatchUp(ctx, 0); err != nil {
			t.Fatal(err)
		}
		got := rowsJSON(t, pool, `SELECT event_id FROM matura_inbox ORDER BY 1`)
		if fmt.Sprint(got) != want {
			t.Fatalf("inbox = %v, want %s", got, want)
		}
	}
	add := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO matura_inbox VALUES ('old', now() - interval '8 days'),
			('fresh', now() - interval '6 days') ON CONFLICT DO NOTHING`); err != nil {
			t.Fatal(err)
		}
	}
	add()
	run("[map[event_id:fresh]]")
	add()
	now = now.Add(59 * time.Minute)
	run("[map[event_id:fresh] map[event_id:old]]")
	now = now.Add(time.Minute)
	run("[map[event_id:fresh]]")
	// a failure to prune does not fail the catch-up
	if _, err := pool.Exec(ctx, `ALTER TABLE matura_inbox RENAME COLUMN received_at TO gone`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := s.CatchUp(ctx, 0); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotEvents(t *testing.T) {
	var s matura.Snapshot
	err := json.Unmarshal([]byte(`{"cursor":"12","placement":{"tenant_id":"t","mode":"schema"},
		"grants":[{"id":"g","version":5}],"tenant":null}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range matura.SnapshotEvents(&s) {
		got = append(got, fmt.Sprint(e.Type, " ", e.Data.Version))
	}
	if s.Cursor != "12" || fmt.Sprint(got) != "[matura.grant.added 5 matura.placement.updated 0]" {
		t.Fatalf("cursor %q, events %v", s.Cursor, got)
	}
}

func TestPlacementCalls(t *testing.T) {
	f := &fakeMaturad{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	ctx := context.Background()
	c := matura.NewClient(srv.URL, "notes", "secret")
	p, err := c.Placement(ctx, "notes", T1)
	if err != nil || p.State != "ready" || p.Mode != "schema" || p.Version != 6 {
		t.Fatalf("placement = %+v, %v", p, err)
	}
	p, err = c.RegisterPlacement(ctx, "notes", T1, matura.StorageRegistration{LocationLabel: "eu-1 / db",
		SchemaName: "t_acme"})
	if err != nil || p.LocationLabel != `{"location_label":"eu-1 / db","schema_name":"t_acme"}` {
		t.Fatalf("register = %+v, %v", p, err)
	}
	for _, purpose := range []string{"", matura.PurposeMigrate} {
		cr, err := c.Credentials(ctx, "notes", T1, purpose)
		if err != nil || cr.Port != 5432 || cr.ExpiresAt.IsZero() {
			t.Fatalf("credentials = %+v, %v", cr, err)
		}
		if want := map[string]string{"": "notes_runtime", "migrate": "notes_migrate"}[purpose]; cr.User != want {
			t.Fatalf("user = %s, want %s", cr.User, want)
		}
	}
	if _, err := c.PlacementReady(ctx, "notes", T1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PlacementDeleted(ctx, "notes", T1); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprint([]string{
		"GET /v1/apps/notes/placements/" + T1, "PUT /v1/apps/notes/placements/" + T1,
		"POST /v1/apps/notes/placements/" + T1 + "/credentials", "POST /v1/apps/notes/placements/" + T1 + "/credentials",
		"POST /v1/apps/notes/placements/" + T1 + ":ready", "POST /v1/apps/notes/placements/" + T1 + ":deleted",
	})
	if fmt.Sprint(f.calls) != want {
		t.Fatalf("calls = %v", f.calls)
	}
	_, err = c.Placement(ctx, "notes", "missing")
	var apiErr *matura.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 || apiErr.Detail != "no placement for this tenant" {
		t.Fatalf("err = %v", err)
	}
	// the change feed maps 410 to ErrCursorExpired; other endpoints do not
	f.changes = func(string) (int, any) { return 410, map[string]any{"detail": "gone"} }
	if _, err := c.Changes(ctx, "notes", "1", 0); !errors.Is(err, matura.ErrCursorExpired) {
		t.Fatalf("changes: %v", err)
	}
	if _, err := matura.NewClient(srv.URL, "notes", "wrong").Snapshot(ctx, "notes", ""); !errors.As(err, &apiErr) ||
		apiErr.Status != 401 {
		t.Fatalf("bad secret: %v", err)
	}
}

// feed serves events as a change feed: a cursor is the number of events before it, two events make a page.
type feed struct {
	events []any
	floor  int // cursors below it have expired
}

func (f *feed) read(cursor string) (int, any) {
	var from int
	_, _ = fmt.Sscan(cursor, &from)
	if from < f.floor {
		return 410, map[string]any{"detail": "cursor expired"}
	}
	from = min(from, len(f.events))
	to := min(from+2, len(f.events))
	return 200, map[string]any{"items": f.events[from:to], "next_cursor": fmt.Sprint(to), "has_more": to < len(f.events)}
}

func tenantEvent(n int, tenant, name string) map[string]any {
	return map[string]any{"id": fmt.Sprint("evt_", n), "type": "matura.tenant.updated", "tenantid": tenant,
		"data": map[string]any{"object": "tenant", "version": 100 + n, "tenant": map[string]any{"id": tenant,
			"slug": "t" + tenant[len(tenant)-1:], "name": name, "status": "active"}}}
}

// A tenant whose hook fails waits alone, in order, and gets its events at the next run; an invalid event is skipped.
func TestCatchUpHoldsBackOneTenantOnly(t *testing.T) {
	pool, _ := contractDB(t)
	ctx := context.Background()
	invalid := tenantEvent(3, T2, "x")
	delete(invalid["data"].(map[string]any)["tenant"].(map[string]any), "slug")
	feed := &feed{events: []any{tenantEvent(1, T1, "one"), tenantEvent(2, T1, "bad"), invalid,
		tenantEvent(4, T2, "two"), tenantEvent(5, T1, "three")}}
	srv := httptest.NewServer(&fakeMaturad{changes: feed.read})
	defer srv.Close()
	contract := maturapg.NewContract()
	broken := true
	var seen []string
	contract.On("tenant", func(ctx context.Context, db maturapg.Executor, e *matura.Event) error {
		var p struct{ Name string }
		_ = e.Decode(&p)
		if broken && p.Name == "bad" {
			_, err := db.Exec(ctx, `SELECT 1/0`) // leaves the transaction aborted, but for the savepoint
			return err
		}
		seen = append(seen, p.Name)
		return nil
	})
	s := &maturapg.Sync{Client: matura.NewClient(srv.URL, "notes", "secret"), App: "notes", Contract: contract, DB: pool}
	if err := contract.SaveCursor(ctx, pool, "0", ""); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		return fmt.Sprint(rowsJSON(t, pool, `SELECT stream, cursor FROM matura_sync_cursor ORDER BY 1`),
			rowsJSON(t, pool, `SELECT name FROM matura_tenant ORDER BY id`))
	}
	for run := range 2 {
		r, err := s.CatchUpReport(ctx, 0)
		if err != nil || r.OK() || r.Blocked[T1] == "" || len(r.Blocked) != 1 {
			t.Fatalf("run %d: %+v, %v", run, r, err)
		}
		if run == 0 && (r.Applied != 2 || r.Skipped["evt_3"] == "") {
			t.Fatalf("%+v", r)
		}
		if got, want := state(), "[map[cursor:0 stream:blocked:"+T1+"] map[cursor:5 stream:changes]] [map[name:one] map[name:two]]"; got != want {
			t.Fatalf("run %d: %s\nwant %s", run, got, want)
		}
	}
	broken = false
	feed.events = append(feed.events, tenantEvent(6, T1, "four"))
	r, err := s.CatchUpReport(ctx, 0)
	if err != nil || !r.OK() || r.Applied != 3 {
		t.Fatalf("%+v, %v", r, err)
	}
	if got, want := state(), "[map[cursor:6 stream:changes]] [map[name:four] map[name:two]]"; got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}
	if want := "[one two bad three four]"; fmt.Sprint(seen) != want {
		t.Fatalf("hooks ran for %v, want %s", seen, want)
	}

	// what a tenant waits for has left the feed: a snapshot takes its place
	if err := contract.SaveCursor(ctx, pool, "0", "blocked:"+T1); err != nil {
		t.Fatal(err)
	}
	feed.floor = 5
	if r, err := s.CatchUpReport(ctx, 0); err != nil || !r.OK() {
		t.Fatalf("%+v, %v", r, err)
	}
	if got := rowsJSON(t, pool, `SELECT stream FROM matura_sync_cursor`); fmt.Sprint(got) != "[map[stream:changes]]" {
		t.Fatalf("%v", got)
	}
}

// An event of no tenant concerns them all: its failure stops the feed where it was.
func TestCatchUpStopsAtAFailureOfEveryone(t *testing.T) {
	pool, _ := contractDB(t)
	ctx := context.Background()
	feed := &feed{events: []any{map[string]any{"id": "evt_1", "type": "matura.app.role.updated", "data": map[string]any{
		"object": "app_role", "version": 1, "app_role": map[string]any{"name": "editor"}}}}}
	srv := httptest.NewServer(&fakeMaturad{changes: feed.read})
	defer srv.Close()
	contract := maturapg.NewContract()
	down := errors.New("no")
	contract.On("app_role", func(context.Context, maturapg.Executor, *matura.Event) error { return down })
	s := &maturapg.Sync{Client: matura.NewClient(srv.URL, "notes", "secret"), App: "notes", Contract: contract, DB: pool}
	if err := contract.SaveCursor(ctx, pool, "0", ""); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CatchUp(ctx, 0); !errors.Is(err, down) || n != 0 {
		t.Fatalf("%d, %v", n, err)
	}
	if cur, err := contract.Cursor(ctx, pool, ""); err != nil || cur != "0" {
		t.Fatalf("cursor %q, %v", cur, err)
	}
}
