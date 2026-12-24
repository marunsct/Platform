// SPDX-License-Identifier: Apache-2.0

package billing_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/billing"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var (
	ctx      = context.Background()
	operator = store.Scope{Operator: true}
)

// provider is a billing system that takes batches: it refuses any batch holding a quantity in refuse, and fails
// every request after `until` of them when until is positive.
type provider struct {
	mu     sync.Mutex
	got    []int64 // quantities, which identify the events here
	refuse []int64
	calls  int
	until  int
	down   bool
}

func (p *provider) Name() string { return "lago" }

func (p *provider) Send(_ context.Context, records []store.BillableUsage) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.down || p.until > 0 && p.calls > p.until {
		return 0, &billing.Error{Provider: "lago", Status: 503, Body: "later", Records: len(records)}
	}
	for _, r := range records {
		if slices.Contains(p.refuse, r.Quantity) {
			return 0, &billing.Error{Provider: "lago", Status: 422, Body: "unknown metric", Records: len(records)}
		}
		if r.CustomerID != "cus_acme" {
			return 0, errors.New("usage of a tenant without a customer was sent: " + r.CustomerID)
		}
	}
	for _, r := range records {
		p.got = append(p.got, r.Quantity)
	}
	return len(records), nil
}

func (p *provider) delivered() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.got)
}

type env struct {
	t              *testing.T
	st             *store.Store
	pool           *pgxpool.Pool
	app            store.App
	linked, orphan uuid.UUID // with and without a billing customer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.New(t)
	e := &env{t: t, st: store.New(pool), pool: pool}
	var err error
	e.app, _, err = e.st.ApplyApp(ctx, operator, store.Manifest{Slug: "devflow",
		Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:8000/cb"}, PublicClient: true},
		Roles: []store.RoleDef{{Name: "viewer", Permissions: []string{"run.read"}}}, DefaultRole: "viewer",
		Tenancy: store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}}})
	if err != nil {
		t.Fatal(err)
	}
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "a@acme.test", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	for slug, id := range map[string]*uuid.UUID{"acme": &e.linked, "globex": &e.orphan} {
		tn, err := e.st.CreateTenant(ctx, store.Scope{UserID: u.ID}, store.NewTenant{Slug: slug, Name: slug}, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.EnableApp(ctx, operator, tn.ID, "devflow"); err != nil {
			t.Fatal(err)
		}
		*id = tn.ID
	}
	if _, err := e.st.SetBillingCustomer(ctx, operator, e.linked, "lago", "cus_acme", ""); err != nil {
		t.Fatal(err)
	}
	// usage from before a provider's first round is not sent: these tests begin after it
	if n, err := (&billing.Exporter{Store: e.st, Adapter: &provider{}}).Round(ctx); n != 0 || err != nil {
		t.Fatalf("the first round: %d %v", n, err)
	}
	return e
}

func (e *env) use(tenant uuid.UUID, quantities ...int64) {
	e.t.Helper()
	for _, q := range quantities {
		if _, err := e.st.RecordUsage(ctx, e.app, tenant,
			[]store.UsageEvent{{ID: ids.New().String(), Meter: "runs", Quantity: q}}); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) status() store.BillingExportStatus {
	e.t.Helper()
	s, err := e.st.BillingExports(ctx)
	if err != nil || len(s) != 1 {
		e.t.Fatalf("export status: %v %v", s, err)
	}
	return s[0]
}

func (e *env) letters() []int64 {
	e.t.Helper()
	d, err := e.st.DeadLetters(ctx, 0, 100)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []int64
	for _, l := range d {
		out = append(out, l.Quantity)
	}
	slices.Sort(out)
	return out
}

// TestExporterBatches: usage goes out once, in order, a batch at a time; tenants without a customer are passed over
// and counted.
func TestExporterBatches(t *testing.T) {
	e := newEnv(t)
	p := &provider{}
	x := &billing.Exporter{Store: e.st, Adapter: p, Batch: 3}
	if n, err := x.Round(ctx); n != 0 || err != nil || p.calls != 0 {
		t.Fatalf("with no usage: %d %v, %d calls", n, err, p.calls)
	}
	e.use(e.orphan, 100)
	e.use(e.linked, 1, 2)
	e.use(e.orphan, 101)
	e.use(e.linked, 3)
	e.use(e.orphan, 102, 103, 104) // a batch with nothing to send still moves on
	e.use(e.linked, 4)
	var sent []int
	for range 4 {
		n, err := x.Round(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, n)
	}
	if !slices.Equal(sent, []int{2, 1, 1, 0}) || !slices.Equal(p.delivered(), []int64{1, 2, 3, 4}) {
		t.Fatalf("rounds %v, delivered %v", sent, p.delivered())
	}
	if s := e.status(); s.Exported != 4 || s.Skipped != 5 || s.Pending != 0 || s.LastError != nil {
		t.Fatalf("status: %+v", s)
	}
}

// TestExporterKeepsUsageWhileTheProviderFails: nothing is passed over or set aside; it all goes when the provider is
// back.
func TestExporterKeepsUsageWhileTheProviderFails(t *testing.T) {
	e := newEnv(t)
	p := &provider{down: true}
	x := &billing.Exporter{Store: e.st, Adapter: p}
	e.use(e.linked, 1, 2, 3)
	for range 2 {
		var pe *billing.Error
		if n, err := x.Round(ctx); n != 0 || !errors.As(err, &pe) {
			t.Fatalf("%d %v", n, err)
		}
	}
	if s := e.status(); s.Cursor != 0 || s.Pending != 3 || s.LastError == nil || !strings.Contains(*s.LastError, "503") ||
		len(e.letters()) != 0 {
		t.Fatalf("status: %+v, dead letters %v", s, e.letters())
	}
	p.down = false
	if n, err := x.Round(ctx); n != 3 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if s := e.status(); s.Pending != 0 || s.LastError != nil || s.LastRunAt == nil {
		t.Fatalf("status: %+v", s)
	}
}

// TestExporterIsolatesRefusedUsage: the events a provider refuses are found inside a batch and set aside alone; a
// replay sends them again.
func TestExporterIsolatesRefusedUsage(t *testing.T) {
	e := newEnv(t)
	p := &provider{refuse: []int64{3, 6}}
	x := &billing.Exporter{Store: e.st, Adapter: p}
	e.use(e.linked, 1, 2, 3, 4, 5)
	e.use(e.orphan, 100)
	e.use(e.linked, 6, 7)
	if n, err := x.Round(ctx); n != 5 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if !slices.Equal(p.delivered(), []int64{1, 2, 4, 5, 7}) || !slices.Equal(e.letters(), []int64{3, 6}) {
		t.Fatalf("delivered %v, dead letters %v", p.delivered(), e.letters())
	}
	if s := e.status(); s.Exported != 5 || s.Skipped != 1 || s.Pending != 0 {
		t.Fatalf("status: %+v", s)
	}
	p.refuse = nil
	if n, err := e.st.ReplayDeadLetters(ctx, operator, 0); n != 2 || err != nil {
		t.Fatalf("replay: %d %v", n, err)
	}
	if n, err := x.Round(ctx); n != 2 || err != nil || !slices.Equal(p.delivered(), []int64{1, 2, 4, 5, 7, 3, 6}) {
		t.Fatalf("after replay: %d %v %v", n, err, p.delivered())
	}
	if len(e.letters()) != 0 {
		t.Fatalf("dead letters left: %v", e.letters())
	}
}

// TestExporterFailureWhileIsolating: the provider failing in the middle of the search keeps what is settled and
// leaves the rest for the next round, none lost.
func TestExporterFailureWhileIsolating(t *testing.T) {
	e := newEnv(t)
	// requests: [1..4] refused, [1,2] taken, [3,4] refused, [3] refused (set aside), then the provider fails
	p := &provider{refuse: []int64{3}, until: 4}
	x := &billing.Exporter{Store: e.st, Adapter: p}
	e.use(e.linked, 1, 2, 3, 4)
	n, err := x.Round(ctx)
	var pe *billing.Error
	if n != 2 || !errors.As(err, &pe) || pe.Status != 503 {
		t.Fatalf("%d %v", n, err)
	}
	if s := e.status(); s.Exported != 2 || s.Pending != 1 || !slices.Equal(e.letters(), []int64{3}) {
		t.Fatalf("status: %+v, dead letters %v", s, e.letters())
	}
	p.until = 0
	if n, err := x.Round(ctx); n != 1 || err != nil || !slices.Equal(p.delivered(), []int64{1, 2, 4}) {
		t.Fatalf("next round: %d %v %v", n, err, p.delivered())
	}
}

// TestExporterRun: the loop exports as usage arrives and returns when told to.
func TestExporterRun(t *testing.T) {
	e := newEnv(t)
	p := &provider{}
	x := &billing.Exporter{Store: e.st, Adapter: p, Interval: 10 * time.Millisecond}
	run, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() { x.Run(run); close(done) }()
	for i := range int64(2) {
		e.use(e.linked, i+1)
		for end := time.Now().Add(10 * time.Second); len(p.delivered()) < int(i+1); {
			if time.Now().After(end) {
				t.Fatalf("delivered %v", p.delivered())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	if !slices.Equal(p.delivered(), []int64{1, 2}) {
		t.Fatalf("each once: %v", p.delivered())
	}
}
