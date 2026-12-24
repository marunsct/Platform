// SPDX-License-Identifier: Apache-2.0

package billing_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/billing"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// books is what every billing system of a test has counted, by event: the same id sent again to the same system counts
// once, as a real one's does.
type books struct {
	mu      sync.Mutex
	counted map[string]map[string]bool // event id -> the systems that counted it
}

func (b *books) total() (events, twice int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, by := range b.counted {
		if len(by) > 1 {
			twice++
		}
	}
	return len(b.counted), twice
}

// system is one of them. after is called once it has counted a request, and may make the answer an error.
type system struct {
	name  string
	books *books
	// before may refuse a request before it is counted
	before, after func() error
}

func (s *system) Name() string { return s.name }

func (s *system) Send(_ context.Context, records []store.BillableUsage) (int, error) {
	if s.before != nil {
		if err := s.before(); err != nil {
			return 0, err
		}
	}
	s.books.mu.Lock()
	for _, r := range records {
		if s.books.counted[r.EventID] == nil {
			s.books.counted[r.EventID] = map[string]bool{}
		}
		s.books.counted[r.EventID][s.name] = true
	}
	s.books.mu.Unlock()
	if s.after != nil {
		if err := s.after(); err != nil {
			return 0, err
		}
	}
	return len(records), nil
}

func newBooks() *books { return &books{counted: map[string]map[string]bool{}} }

// many reports n events of one each for a tenant.
func (e *env) many(tenant uuid.UUID, n int) {
	e.t.Helper()
	for n > 0 {
		batch := make([]store.UsageEvent, min(n, 1000))
		for i := range batch {
			batch[i] = store.UsageEvent{ID: ids.New().String(), Meter: "runs", Quantity: 1}
		}
		if _, err := e.st.RecordUsage(ctx, e.app, tenant, batch); err != nil {
			e.t.Fatal(err)
		}
		n -= len(batch)
	}
}

func (e *env) link(provider, customer string) {
	e.t.Helper()
	if _, err := e.st.SetBillingCustomer(ctx, operator, e.linked, provider, customer, ""); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) round(x *billing.Exporter, want int) {
	e.t.Helper()
	if n, err := x.Round(ctx); n != want || err != nil {
		e.t.Fatalf("a round of %s sent %d, %v; want %d", x.Adapter.Name(), n, err, want)
	}
}

func (e *env) statusOf(provider string) store.BillingExportStatus {
	e.t.Helper()
	all, err := e.st.BillingExports(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, s := range all {
		if s.Provider == provider {
			return s
		}
	}
	e.t.Fatalf("no export to %s: %+v", provider, all)
	return store.BillingExportStatus{}
}

// TestExporterCatchesUpInOneWake: a backlog leaves batch after batch, without waiting for the interval between them.
func TestExporterCatchesUpInOneWake(t *testing.T) {
	e := newEnv(t)
	e.many(e.linked, 5000)
	b := newBooks()
	x := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b}, Interval: time.Hour}
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { x.Run(run); close(done) }()
	defer func() { stop(); <-done }()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		n, _ := b.total()
		if n == 5000 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d of 5000 events left in one wake", n)
		}
	}
}

// TestExporterPassesOverUnlinkedTenantsAtOnce: however much usage tenants without a customer reported, the next event
// to send is in the same round.
func TestExporterPassesOverUnlinkedTenantsAtOnce(t *testing.T) {
	e := newEnv(t)
	e.many(e.orphan, 3000)
	e.many(e.linked, 1)
	x := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: newBooks()}, Batch: 10}
	e.round(x, 1)
	if s := e.status(); s.Skipped != 3000 || s.Exported != 1 || s.Pending != 0 {
		t.Fatalf("status: %+v", s)
	}
}

// TestNewProviderBillsFromItsFirstRound: what was reported before is not sent to it, and the log says how much that is.
func TestNewProviderBillsFromItsFirstRound(t *testing.T) {
	e := newEnv(t)
	b := newBooks()
	e.round(&billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b}}, 0)
	e.many(e.linked, 20)
	e.round(&billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b}}, 20)
	e.many(e.linked, 5) // the old provider never has these
	e.link("stripe", "cus_s")
	var log bytes.Buffer
	x := &billing.Exporter{Store: e.st, Adapter: &system{name: "stripe", books: b},
		Log: slog.New(slog.NewTextHandler(&log, nil))}
	e.round(x, 0)
	if !strings.Contains(log.String(), "events=5") {
		t.Errorf("the log does not say what is billed by nobody: %s", &log)
	}
	e.many(e.linked, 3)
	e.round(x, 3)
	if n, twice := b.total(); n != 23 || twice != 0 {
		t.Errorf("%d events counted, %d of them twice", n, twice)
	}
}

// TestStoppedExporterRecordsWhatWasSent: a leader told to stop while the provider answers still moves the cursor, and
// charges the provider with no failure.
func TestStoppedExporterRecordsWhatWasSent(t *testing.T) {
	e := newEnv(t)
	e.many(e.linked, 3)
	run, stop := context.WithCancel(ctx)
	defer stop()
	x := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: newBooks(),
		after: func() error { stop(); return nil }}}
	if n, err := x.Round(run); n != 3 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	if s := e.status(); s.Exported != 3 || s.Pending != 0 || s.LastError != nil {
		t.Fatalf("status: %+v", s)
	}
}

// TestStripeLongEventIDs: the same long id of two tenants is two events for Stripe.
func TestStripeLongEventIDs(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		seen[r.PostForm.Get("identifier")]++
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	id := strings.Repeat("r", 120)
	var records []store.BillableUsage
	for range 2 {
		records = append(records, store.BillableUsage{EventID: uuid.NewString() + ":" + uuid.NewString() + ":" + id,
			CustomerID: "cus", Meter: "devflow.runs", Quantity: 1, Time: time.Now()})
	}
	if n, err := (&billing.Stripe{BaseURL: srv.URL}).Send(ctx, records); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	for k := range seen {
		if len(k) > 100 {
			t.Errorf("an identifier of %d characters", len(k))
		}
	}
	if len(seen) != 2 {
		t.Errorf("%d identifiers for two events", len(seen))
	}
}

var (
	errLost  = errors.New("the answer was lost")
	errLater = &billing.Error{Provider: "p", Status: 503, Body: "later"}
	errKey   = &billing.Error{Provider: "p", Status: 401, Body: "wrong key"}
	longAgo  = func() time.Time { return time.Now().Add(-30 * 24 * time.Hour) }
)

func fails(err error) func() error { return func() error { return err } }

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	for _, q := range []struct {
		sql  string
		args []any
	}{{`SELECT set_config('matura.scope', 'operator', true)`, nil}, {sql, args}} {
		if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
			e.t.Fatalf("%s: %v", q.sql, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) rewind(provider string, queued, unknown int64) {
	e.t.Helper()
	e.st.SetBillingProvider(provider)
	got, err := e.st.RewindBillingExport(ctx, operator, provider, longAgo())
	if err != nil || got != (store.Rewound{Queued: queued, Unknown: unknown}) {
		e.t.Fatalf("rewind of %s: %+v %v; want %d queued, %d unknown", provider, got, err, queued, unknown)
	}
}

// TestRewindBillsOnlyWhatNobodyBilled: an operator has usage from before a provider change sent, and what the earlier
// provider was handed stays out, whether it answered or not; doing it again sends nothing more.
func TestRewindBillsOnlyWhatNobodyBilled(t *testing.T) {
	e := newEnv(t)
	b := newBooks()
	lago := &system{name: "lago", books: b}
	old := &billing.Exporter{Store: e.st, Adapter: lago}
	e.many(e.linked, 20)
	e.round(old, 20)
	e.many(e.linked, 5)
	lago.after = fails(errLost) // it counts these five, and nobody learns of it
	if n, err := old.Round(ctx); n != 0 || err == nil {
		t.Fatalf("%d %v", n, err)
	}
	e.many(e.linked, 7) // it never gets these

	e.link("stripe", "cus_s")
	stripe := &billing.Exporter{Store: e.st, Adapter: &system{name: "stripe", books: b}}
	e.round(stripe, 0)
	e.rewind("stripe", 7, 0)
	e.round(stripe, 7)
	e.rewind("stripe", 0, 0)
	e.round(stripe, 0)
	if n, twice := b.total(); n != 32 || twice != 0 {
		t.Errorf("%d of 32 events counted, %d of them twice", n, twice)
	}

	if _, err := e.st.RewindBillingExport(ctx, operator, "openmeter", longAgo()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a provider nothing was ever exported to: %v", err)
	}
	var invalid *store.InvalidError
	if _, err := e.st.RewindBillingExport(ctx, operator, "lago", longAgo()); !errors.As(err, &invalid) {
		t.Errorf("a provider usage is not exported to: %v", err)
	}
	for _, from := range []time.Time{{}, time.Now().Add(time.Hour)} {
		if _, err := e.st.RewindBillingExport(ctx, operator, "stripe", from); !errors.As(err, &invalid) {
			t.Errorf("from %v: %v", from, err)
		}
	}
}

// TestRewindBillsFromBeforeTheLink: usage of a tenant that was not linked yet is sent after a rewind.
func TestRewindBillsFromBeforeTheLink(t *testing.T) {
	e := newEnv(t)
	b := newBooks()
	x := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b}}
	e.many(e.linked, 2)
	e.many(e.orphan, 3)
	e.round(x, 2)
	e.round(x, 0)
	if _, err := e.st.SetBillingCustomer(ctx, operator, e.orphan, "lago", "cus_globex", ""); err != nil {
		t.Fatal(err)
	}
	e.rewind("lago", 3, 0)
	e.round(x, 3)
	if n, twice := b.total(); n != 5 || twice != 0 {
		t.Errorf("%d events counted, %d twice", n, twice)
	}
}

// TestRefusedForTheKeyIsNotHandedOver: usage a provider certainly did not count goes to the next one.
func TestRefusedForTheKeyIsNotHandedOver(t *testing.T) {
	e := newEnv(t)
	b := newBooks()
	e.many(e.linked, 4)
	x := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b, before: fails(errKey)}}
	if n, err := x.Round(ctx); n != 0 || err == nil {
		t.Fatalf("%d %v", n, err)
	}
	e.link("stripe", "cus_s")
	stripe := &billing.Exporter{Store: e.st, Adapter: &system{name: "stripe", books: b}}
	e.round(stripe, 0)
	e.rewind("stripe", 4, 0)
	e.round(stripe, 4)
}

// TestChangingBackBillsOnce: a provider that is used again goes on where it stopped, without what the other one had.
func TestChangingBackBillsOnce(t *testing.T) {
	e := newEnv(t)
	b := newBooks()
	lago := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b}}
	stripe := &billing.Exporter{Store: e.st, Adapter: &system{name: "stripe", books: b}}
	e.many(e.linked, 3)
	e.round(lago, 3)
	e.many(e.linked, 2) // nobody's, until lago is back
	e.link("stripe", "cus_s")
	e.round(stripe, 0)
	e.many(e.linked, 6)
	e.round(stripe, 6)
	e.link("lago", "cus_l")
	var log bytes.Buffer
	lago.Log = slog.New(slog.NewTextHandler(&log, nil))
	e.round(lago, 2)
	if !strings.Contains(log.String(), "another billing provider") || !strings.Contains(log.String(), "events=6") {
		t.Errorf("the log: %s", &log)
	}
	if n, twice := b.total(); n != 11 || twice != 0 {
		t.Errorf("%d of 11 events counted, %d twice", n, twice)
	}
}

// TestUnansweredUsageIsNotSentLate: usage whose answer was lost is sent again while the provider knows its id. Later,
// or when its tenant was linked anew, it waits for an operator instead: replaying all leaves it out.
func TestUnansweredUsageIsNotSentLate(t *testing.T) {
	for name, change := range map[string]func(*env){
		"soon after": func(*env) {},
		"a day later": func(e *env) {
			e.exec(`UPDATE usage_event SET billed_at = billed_at - interval '24 hours' WHERE billed_to IS NOT NULL`)
		},
		"linked to another customer": func(e *env) { e.link("lago", "cus_new") },
		"linked to another provider": func(e *env) { e.link("stripe", "cus_s") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			sys := &system{name: "lago", books: newBooks(), after: fails(errLater)}
			x := &billing.Exporter{Store: e.st, Adapter: sys}
			e.many(e.linked, 3)
			if n, err := x.Round(ctx); n != 0 || err == nil {
				t.Fatalf("%d %v", n, err)
			}
			sys.after = nil
			change(e)
			if name == "soon after" {
				e.round(x, 3)
				return
			}
			var log bytes.Buffer
			x.Log = slog.New(slog.NewTextHandler(&log, nil))
			sys.before = func() error { t.Error("sent again"); return nil }
			e.round(x, 0)
			if !strings.Contains(log.String(), "events=3") {
				t.Errorf("the log: %s", &log)
			}
			letters, err := e.st.DeadLetters(ctx, 0, 10)
			if err != nil || len(letters) != 3 || !letters[0].MayBeCounted || letters[0].Status != 0 ||
				!strings.Contains(letters[0].Error, "may have counted") {
				t.Fatalf("dead letters: %+v %v", letters, err)
			}
			if s := e.statusOf("lago"); s.Pending != 0 {
				t.Errorf("status: %+v", s)
			}
			e.rewind("lago", 0, 0)
			if n, err := e.st.ReplayDeadLetters(ctx, operator, 0); n != 0 || err != nil {
				t.Errorf("replaying all took %d of them, %v", n, err)
			}
			// an operator who has looked it up replays it by its id
			if n, err := e.st.ReplayDeadLetters(ctx, operator, letters[0].ID); n != 1 || err != nil {
				t.Errorf("replaying one: %d %v", n, err)
			}
			e.link("lago", "cus_l")
			sys.before = nil
			e.round(x, 1)
		})
	}
}

// TestUsageOfAnEarlierMaturad: what a version that does not mark what it sends may have sent goes to no other provider,
// and a rewind says how much that is.
func TestUsageOfAnEarlierMaturad(t *testing.T) {
	e := newEnv(t)
	b := newBooks()
	lago := &billing.Exporter{Store: e.st, Adapter: &system{name: "lago", books: b}}
	e.many(e.linked, 700)
	for range 3 {
		if _, err := lago.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// as that version leaves it: 100 events recorded, the batch after them under way
	e.exec(`UPDATE usage_event SET billed_to = NULL, billed_at = NULL`)
	e.exec(`UPDATE billing_export SET cursor = (SELECT min(export_seq) + 99 FROM usage_event), marked_through = NULL`)
	e.link("stripe", "cus_s")
	stripe := &billing.Exporter{Store: e.st, Adapter: &system{name: "stripe", books: newBooks()}}
	e.round(stripe, 0)
	e.rewind("stripe", 100, 600)
	e.round(stripe, 100)

	// the provider it was sent to gets the batch again, with the form of a long id it had then
	e.link("lago", "cus_l")
	items, cursor, err := e.st.PendingUsage(ctx, "lago", 1000)
	if err != nil || len(items) != 600 || !items[0].EarlierID || items[0].Elsewhere || !items[499].EarlierID ||
		items[len(items)-1].EarlierID || !items[len(items)-1].Elsewhere {
		t.Fatalf("%d items after %d, %v", len(items), cursor, err)
	}
}

// TestStripeSendsSeveralAtOnce: Workers requests are in flight at once, and after a failure no more are started.
func TestStripeSendsSeveralAtOnce(t *testing.T) {
	e := newEnv(t)
	e.link("stripe", "cus_s")
	var mu sync.Mutex
	var now, most, calls int
	broken := true
	accepted := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		calls++
		now++
		most = max(most, now)
		fail := broken && calls >= 10
		if !fail {
			accepted[r.PostForm.Get("identifier")]++
		}
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	x := &billing.Exporter{Store: e.st, Adapter: &billing.Stripe{BaseURL: srv.URL, Workers: 4}}
	e.round(x, 0)
	e.many(e.linked, 40)
	n, err := x.Round(ctx)
	mu.Lock()
	if err == nil || n > 9 || calls > 13 { // each worker stops at its first failure
		t.Errorf("%d sent, %v, %d requests", n, err, calls)
	}
	broken = false
	mu.Unlock()
	e.round(x, 40-n)
	mu.Lock()
	defer mu.Unlock()
	if len(accepted) != 40 || most > 4 || most < 2 {
		t.Errorf("%d of 40 events, %d at once", len(accepted), most)
	}
}

// TestStripeCountsBesideAFailure: events Stripe took beside one it did not are not given to another provider, although
// the cursor stops before them.
func TestStripeCountsBesideAFailure(t *testing.T) {
	e := newEnv(t)
	e.link("stripe", "cus_s")
	var arrived sync.WaitGroup
	arrived.Add(4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		arrived.Done()
		arrived.Wait() // all four are under way before the first is answered
		if r.PostForm.Get("payload[value]") == "1" {
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer srv.Close()
	x := &billing.Exporter{Store: e.st, Adapter: &billing.Stripe{BaseURL: srv.URL, Workers: 4}}
	e.round(x, 0)
	e.use(e.linked, 1, 2, 3, 4)
	if n, err := x.Round(ctx); n != 0 || err == nil {
		t.Fatalf("%d %v", n, err)
	}
	e.link("openmeter", "cus_o")
	b := newBooks()
	next := &billing.Exporter{Store: e.st, Adapter: &system{name: "openmeter", books: b}}
	e.round(next, 0)
	e.rewind("openmeter", 1, 0) // the one Stripe refused
	e.round(next, 1)
}
