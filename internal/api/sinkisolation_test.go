// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marunsct/Platform/internal/audit"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
	"github.com/marunsct/Platform/internal/store"
)

// TestUnreadableAuditSinkDoesNotStopOthers (R1): a deleted tenant's sink, whose secret was shredded with the
// tenant's keys, and a sink whose secret does not open leave the other tenants' streams running.
func TestUnreadableAuditSinkDoesNotStopOthers(t *testing.T) {
	srv, st, ring, pool := setupKeys(t)
	ctx := context.Background()
	rc := &sinkReceiver{}
	sinkSrv := httptest.NewServer(rc)
	t.Cleanup(sinkSrv.Close)
	allowHTTPSinks(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	tenant := func(slug string) (string, string) {
		id := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
		s := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+id+"/audit/sinks",
			map[string]any{"url": sinkSrv.URL, "backfill": true})
		rc.secret = []byte(s["secret"].(string)) // the last one made is the healthy tenant's
		return id, s["id"].(string)
	}
	gone, goneSink := tenant("gone")
	broken, brokenSink := tenant("broken")
	_, healthySink := tenant("healthy")
	// broken: the stored secret does not open (as when a tenant's key server refuses)
	var n int
	asOperator(t, pool, `WITH u AS (UPDATE audit_sink SET secret = '\x0200' WHERE id = $1 RETURNING 1)
		SELECT count(*) FROM u`, []any{brokenSink}, &n)
	var url string
	var secret []byte
	asOperator(t, pool, `SELECT url, secret FROM audit_sink WHERE id = $1`, []any{goneSink}, &url, &secret)
	// gone: deleted and finished, keys destroyed
	op.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+gone+"?grace_days=0", nil)
	purger := &lifecycle.Purger{Store: st}
	for range 2 {
		if _, _, err := purger.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var status string
	asOperator(t, pool, `SELECT status FROM tenant WHERE id = $1`, []any{gone}, &status)
	if status != "deleted" {
		t.Fatalf("tenant not deleted: %s", status)
	}
	asOperator(t, pool, `SELECT count(*) FROM audit_sink WHERE tenant_id = $1`, []any{gone}, &n)
	if n != 0 {
		t.Errorf("the deleted tenant has %d sinks, want none", n)
	}
	asOperator(t, pool, `SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = 'audit.sink.updated'
		AND data->>'status' = 'disabled'`, []any{gone}, &n)
	if n != 1 {
		t.Errorf("the end of the deleted tenant's sink is audited %d times, want once", n)
	}
	// a sink of a destroyed tenant that is still there and enabled (deleted by an earlier version) is disabled when it
	// comes due
	asOperator(t, pool, `WITH u AS (INSERT INTO audit_sink (id, tenant_id, url, secret, next_attempt_at)
		VALUES ($1, $2, $3, $4, now() - interval '1 hour') RETURNING 1) SELECT count(*) FROM u`,
		[]any{goneSink, gone, url, secret}, &n)

	streamer := &audit.Streamer{Store: st, Keys: ring, Client: allowing(t, "127.0.0.1").Client(0)}
	if err := streamer.Round(ctx); err != nil {
		t.Fatalf("round: %v", err)
	}
	if len(rc.got) == 0 || rc.bad != 0 {
		t.Fatalf("the healthy tenant got %d events, %d bad", len(rc.got), rc.bad)
	}
	var lastError *string
	var attempts int
	asOperator(t, pool, `SELECT status, last_error, attempts FROM audit_sink WHERE id = $1`, []any{brokenSink},
		&status, &lastError, &attempts)
	if status != "failing" || attempts != 1 || lastError == nil || *lastError != "signing secret unavailable" {
		t.Errorf("broken sink of %s: %s %d %v", broken, status, attempts, lastError)
	}
	asOperator(t, pool, `SELECT status FROM audit_sink WHERE id = $1`, []any{goneSink}, &status)
	if status != "disabled" {
		t.Errorf("destroyed key: sink is %s, want disabled", status)
	}
	asOperator(t, pool, `SELECT status FROM audit_sink WHERE id = $1`, []any{healthySink}, &status)
	if status != "active" {
		t.Errorf("healthy sink is %s", status)
	}
}

func allowHTTPSinks(t *testing.T) {
	t.Helper()
	store.AllowHTTPWebhooks = true
	t.Cleanup(func() { store.AllowHTTPWebhooks = false })
}
