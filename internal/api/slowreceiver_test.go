// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/audit"
	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/ids"
)

// receivers starts a receiver that holds every request for 10 seconds and one that answers at once.
func receivers(t *testing.T) (slow, fast *httptest.Server, slowCalls, fastCalls *atomic.Int32) {
	t.Helper()
	slowCalls, fastCalls = new(atomic.Int32), new(atomic.Int32)
	stop := make(chan struct{})
	slow = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowCalls.Add(1)
		select {
		case <-stop:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	fast = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fastCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(fast.Close)
	t.Cleanup(func() { close(stop) })
	return slow, fast, slowCalls, fastCalls
}

func within(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

// run starts a worker loop and stops it, waiting for it, when the test ends.
func run(t *testing.T, loop func(context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); loop(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("the loop did not stop")
		}
	})
}

// TestSlowAuditSinkDoesNotDelayOthers (R6): one tenant's slow receiver does not hold up another's stream, and has one
// delivery in flight at a time.
func TestSlowAuditSinkDoesNotDelayOthers(t *testing.T) {
	srv, st, keys := setupFull(t)
	allowHTTPSinks(t)
	slow, fast, slowCalls, fastCalls := receivers(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	var tenants []string
	for i, u := range []string{slow.URL, fast.URL} {
		slug := []string{"slow", "fast"}[i]
		id := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
		alice.must(http.StatusCreated, "POST", "/v1/tenants/"+id+"/audit/sinks", map[string]any{"url": u, "backfill": true})
		tenants = append(tenants, id)
	}
	streamer := &audit.Streamer{Store: st, Keys: keys, Interval: 50 * time.Millisecond,
		Client: allowing(t, "127.0.0.1").Client(15 * time.Second)}
	run(t, streamer.Run)
	if !within(time.Second, func() bool { return slowCalls.Load() == 1 && fastCalls.Load() >= 1 }) {
		t.Fatalf("first delivery: slow %d, fast %d", slowCalls.Load(), fastCalls.Load())
	}
	before := fastCalls.Load()
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tenants[1]+"/workspaces", map[string]any{"name": "w"})
	if !within(time.Second, func() bool { return fastCalls.Load() > before }) {
		t.Fatal("the slow receiver delayed another tenant's delivery by more than a second")
	}
	if n := slowCalls.Load(); n != 1 {
		t.Fatalf("%d deliveries in flight to one receiver", n)
	}
}

// TestSlowWebhookDoesNotDelayOthers (R6): a slow endpoint holds up neither other endpoints nor the sequencing of new
// changes.
func TestSlowWebhookDoesNotDelayOthers(t *testing.T) {
	srv, st, keys := setupFull(t)
	allowHTTPSinks(t)
	slow, fast, slowCalls, fastCalls := receivers(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	for _, u := range []string{slow.URL, fast.URL} {
		op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/webhooks", map[string]any{"url": u})
	}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/devflow", nil)
	relay := &events.Relay{Store: st, Keys: keys, Interval: 50 * time.Millisecond}
	run(t, relay.Run)
	if !within(2*time.Second, func() bool { return slowCalls.Load() == 1 && fastCalls.Load() >= 1 }) {
		t.Fatalf("first delivery: slow %d, fast %d", slowCalls.Load(), fastCalls.Load())
	}
	time.Sleep(300 * time.Millisecond) // the backlog is through
	before := fastCalls.Load()
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/workspaces", map[string]any{"name": "w"})
	if !within(time.Second, func() bool { return fastCalls.Load() > before }) {
		t.Fatal("the slow endpoint delayed another's delivery by more than a second")
	}
	if n := slowCalls.Load(); n != 1 {
		t.Fatalf("%d deliveries in flight to one endpoint", n)
	}
}
