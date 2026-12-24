// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/billing"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// provider is a billing system in memory.
type provider struct {
	got    map[string]int // event id → times delivered
	reject func(store.BillableUsage) error
}

func (p *provider) Name() string { return "stripe" }

func (p *provider) Send(_ context.Context, records []store.BillableUsage) (int, error) {
	if p.got == nil {
		p.got = map[string]int{}
	}
	for i, r := range records {
		if p.reject != nil {
			if err := p.reject(r); err != nil {
				return i, err
			}
		}
		p.got[r.EventID]++
	}
	return len(records), nil
}

// startExport has an adapter's first round, from which on usage is sent to it.
func startExport(t *testing.T, st *store.Store, a billing.Adapter) {
	t.Helper()
	if n, err := (&billing.Exporter{Store: st, Adapter: a}).Round(context.Background()); n != 0 || err != nil {
		t.Fatalf("the first round: %d %v", n, err)
	}
}

// TestBillingExportLateCommit: usage whose transaction commits after later-numbered usage was exported is still
// exported. A slow 1,000-event report and a fast one both reach the provider, once each.
func TestBillingExportLateCommit(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	notes := appClient{t: t, srv: srv, clientID: "notes", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+aid+"/billing", map[string]any{"provider": "stripe", "customer_id": "cus_a"})

	startExport(t, st, &billing.Stripe{})
	slow, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Rollback(ctx) //nolint:errcheck
	if _, err := slow.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, aid); err != nil {
		t.Fatal(err)
	}
	if _, err := slow.Exec(ctx, `INSERT INTO usage_event (tenant_id, app_id, meter, quantity, event_id, occurred_at)
		SELECT $1::uuid, a.id, 'notes.calls', 1, 'slow-' || n, now() FROM app a, generate_series(1, 1000) n
		WHERE a.slug = 'notes'`, aid); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if code, out := notes.post("/v1/apps/notes/tenants/"+aid+"/usage", map[string]any{"events": []any{
			map[string]any{"id": "fast-" + strconv.Itoa(i), "meter": "calls", "quantity": 1}}}); code != 200 {
			t.Fatalf("usage: %d %v", code, out)
		}
	}
	p := &provider{}
	exp := &billing.Exporter{Store: st, Adapter: p}
	drain := func() {
		t.Helper()
		for {
			n, err := exp.Round(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				return
			}
		}
	}
	drain()
	if len(p.got) != 3 {
		t.Fatalf("before the slow commit: %d events", len(p.got))
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	s := op.must(http.StatusOK, "GET", "/admin/v1/billing/exports", nil)["items"].([]any)[0].(map[string]any)
	if s["pending"] != 1000.0 {
		t.Errorf("pending after the slow commit: %v", s["pending"])
	}
	drain()
	if len(p.got) != 1003 {
		t.Fatalf("the provider got %d events, want 1003", len(p.got))
	}
	for id, n := range p.got {
		if n != 1 {
			t.Fatalf("%s delivered %d times", id, n)
		}
	}
}

// TestBillingExportDeadLetters: a record the provider refuses for good is set aside and does not stop later ones;
// operators list it and replay it. An outage or a refused API key sets nothing aside.
func TestBillingExportDeadLetters(t *testing.T) {
	srv, st, _ := setupFull(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	notes := appClient{t: t, srv: srv, clientID: "notes", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+aid+"/billing", map[string]any{"provider": "lago", "customer_id": "cus_a"})
	report := func(id, meter string) {
		t.Helper()
		if code, out := notes.post("/v1/apps/notes/tenants/"+aid+"/usage", map[string]any{"events": []any{
			map[string]any{"id": id, "meter": meter, "quantity": 1}}}); code != 200 {
			t.Fatalf("usage: %d %v", code, out)
		}
	}
	startExport(t, st, &billing.Lago{})
	for i := range 250 {
		meter := "calls"
		if i == 3 || i == 180 {
			meter = "unmapped"
		}
		report("e"+strconv.Itoa(i), meter)
	}

	// Lago's batch call: all or nothing
	var status atomic.Int32
	var known atomic.Bool
	var mu sync.Mutex
	got := map[string]int{}
	lago := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s := status.Load(); s != 0 {
			w.WriteHeader(int(s))
			return
		}
		var in struct{ Events []map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&in)
		for _, e := range in.Events {
			if e["code"] == "notes_unmapped" && !known.Load() {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"code":"validation_errors"}`))
				return
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, e := range in.Events {
			got[e["transaction_id"].(string)]++
		}
	}))
	defer lago.Close()
	exp := &billing.Exporter{Store: st, Adapter: &billing.Lago{APIKey: "k", BaseURL: lago.URL}}
	letters := func() []any {
		t.Helper()
		return op.must(http.StatusOK, "GET", "/admin/v1/billing/dead-letters", nil)["items"].([]any)
	}
	for _, s := range []int{401, 403, 404, 429, 503} {
		status.Store(int32(s))
		if n, err := exp.Round(ctx); n != 0 || err == nil {
			t.Fatalf("HTTP %d: %d %v", s, n, err)
		}
	}
	if len(letters()) != 0 {
		t.Fatalf("set aside during an outage: %v", letters())
	}
	status.Store(0)
	if n, err := exp.Round(ctx); n != 248 || err != nil {
		t.Fatalf("round with two refused records: %d %v", n, err)
	}
	if len(got) != 248 {
		t.Fatalf("the provider got %d events", len(got))
	}
	report("later", "calls")
	if n, err := exp.Round(ctx); n != 1 || err != nil {
		t.Fatalf("usage after a refused record: %d %v", n, err)
	}

	dead := letters()
	if len(dead) != 2 {
		t.Fatalf("dead letters: %v", dead)
	}
	first := dead[0].(map[string]any)
	if first["event_id"] != "e3" || first["tenant_id"] != aid || first["app"] != "notes" || first["meter"] != "notes.unmapped" ||
		first["provider"] != "lago" || first["status"] != 422.0 || !strings.Contains(first["error"].(string), "validation_errors") {
		t.Fatalf("dead letter: %v", first)
	}
	page := op.must(http.StatusOK, "GET", "/admin/v1/billing/dead-letters?limit=1", nil)
	next := op.must(http.StatusOK, "GET", "/admin/v1/billing/dead-letters?limit=1&cursor="+page["next_cursor"].(string), nil)
	if next["items"].([]any)[0].(map[string]any)["event_id"] != "e180" {
		t.Fatalf("second page: %v", next)
	}
	if b, err := st.Backlog(ctx); err != nil || b.BillingDeadLetters != 2 {
		t.Fatalf("metric: %+v %v", b, err)
	}
	if code, _ := alice.do("GET", "/admin/v1/billing/dead-letters", nil); code != http.StatusForbidden {
		t.Fatalf("a tenant owner lists dead letters: %d", code)
	}

	// fixed at the provider: replay one, then the rest
	known.Store(true)
	id := strconv.Itoa(int(first["id"].(float64)))
	op.must(http.StatusNotFound, "POST", "/admin/v1/billing/dead-letters/"+id, nil)
	op.must(http.StatusOK, "POST", "/admin/v1/billing/dead-letters/"+id+":replay", nil)
	op.must(http.StatusNotFound, "POST", "/admin/v1/billing/dead-letters/"+id+":replay", nil)
	if n, err := exp.Round(ctx); n != 1 || err != nil {
		t.Fatalf("after replaying one: %d %v", n, err)
	}
	if out := op.must(http.StatusOK, "POST", "/admin/v1/billing/dead-letters:replay", nil); out["replayed"] != 1.0 {
		t.Fatalf("replay all: %v", out)
	}
	if n, err := exp.Round(ctx); n != 1 || err != nil {
		t.Fatalf("after replaying all: %d %v", n, err)
	}
	if len(got) != 251 || len(letters()) != 0 {
		t.Fatalf("%d events at the provider, %d dead letters", len(got), len(letters()))
	}
	for id, n := range got {
		if n != 1 {
			t.Fatalf("%s delivered %d times", id, n)
		}
	}
}

// TestBillingExportRewind: an operator has usage from before the export began sent, once, and it is in the audit log.
func TestBillingExportRewind(t *testing.T) {
	srv, st, _ := setupFull(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	notes := appClient{t: t, srv: srv, clientID: "notes", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	if code, out := notes.post("/v1/apps/notes/tenants/"+aid+"/usage", map[string]any{"events": []any{
		map[string]any{"id": "before", "meter": "calls", "quantity": 1}}}); code != 200 {
		t.Fatalf("usage: %d %v", code, out)
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+aid+"/billing", map[string]any{"provider": "stripe", "customer_id": "cus_a"})
	st.SetBillingProvider("stripe")
	const rewind = "/admin/v1/billing/exports/stripe:rewind"
	from := map[string]any{"from": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
	op.must(http.StatusNotFound, "POST", rewind, from) // nothing was exported yet
	p := &provider{}
	exp := &billing.Exporter{Store: st, Adapter: p}
	if n, err := exp.Round(ctx); n != 0 || err != nil {
		t.Fatalf("the first round: %d %v", n, err)
	}
	if code, _ := alice.do("POST", rewind, from); code != http.StatusForbidden {
		t.Errorf("a tenant owner rewinds: %d", code)
	}
	op.must(http.StatusUnprocessableEntity, "POST", rewind, map[string]any{})
	op.must(http.StatusNotFound, "POST", "/admin/v1/billing/exports/stripe", from)
	for _, want := range []float64{1, 0} {
		out := op.must(http.StatusOK, "POST", rewind, from)
		if out["queued"] != want || out["more"] != false || out["unknown"] != 0.0 {
			t.Fatalf("rewind: %v, want %v queued", out, want)
		}
		if n, err := exp.Round(ctx); n != int(want) || err != nil {
			t.Fatalf("after a rewind: %d %v", n, err)
		}
	}
	events, err := st.ListAudit(ctx, store.Scope{Operator: true}, store.AuditQuery{Action: "billing.export_rewound", Limit: 10})
	if err != nil || len(events) != 2 {
		t.Errorf("audited %d times, %v", len(events), err)
	}
}
