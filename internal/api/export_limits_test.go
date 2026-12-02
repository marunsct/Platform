// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/privacy"
	"github.com/marunsct/Platform/internal/store"
)

// TestExportOfALargeChain: an export over the size cap stops reading the audit chain there, so memory does not grow
// with the chain, and fails cleanly.
func TestExportOfALargeChain(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	// 60,000 events of 4 KB: about 240 MB
	if err := asTenant(t, pool, tid, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, data, prev_hash, hash)
			SELECT e.tenant_id, e.seq + n, e.time, 'system', 'test.filler',
				jsonb_build_object('filler', repeat('x', 4096)), e.hash, e.hash
			FROM (SELECT * FROM audit_event WHERE tenant_id = $1 ORDER BY seq DESC LIMIT 1) e,
				generate_series(1, 60000) n`, tid)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE audit_chain SET seq = seq + 60000 WHERE chain = $1`, tid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	defer func(n int) { store.MaxExportBytes = n }(store.MaxExportBytes)
	store.MaxExportBytes = 8 << 20
	eid := alice.must(http.StatusAccepted, "POST", "/v1/tenants/"+tid+"/exports", nil)["id"].(string)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if err := (&privacy.Worker{Store: st}).Exports(ctx); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 150 {
		t.Errorf("building an 8 MB-capped export allocated %d MB", got)
	}
	got := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/exports/"+eid, nil)
	if got["state"] != "failed" || !strings.Contains(got["error"].(string), "more than") {
		t.Fatalf("oversized export: %v", got)
	}
}

// TestExportGivesUp: an export whose worker keeps dying is retried a bounded number of times, then marked failed.
func TestExportGivesUp(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	path := "/v1/tenants/" + tid + "/exports/"
	eid := alice.must(http.StatusAccepted, "POST", "/v1/tenants/"+tid+"/exports", nil)["id"].(string)
	die := func() { // the worker claimed the export 20 minutes ago and was never heard from again
		t.Helper()
		if err := asTenant(t, pool, tid, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE tenant_export SET started_at = now() - interval '20 minutes' WHERE id = $1`, eid)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if _, err := st.ClaimExport(ctx); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		die()
	}
	if err := (&privacy.Worker{Store: st}).Exports(ctx); err != nil {
		t.Fatal(err)
	}
	if got := alice.must(http.StatusOK, "GET", path+eid, nil); got["state"] != "failed" ||
		!strings.Contains(got["error"].(string), "3 attempts") {
		t.Fatalf("after three dead workers: %v", got)
	}
}
