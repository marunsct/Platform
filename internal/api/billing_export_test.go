package api_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"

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
