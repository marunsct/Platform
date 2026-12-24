// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/store"
)

// metered is two tenants that enabled devflow; the first is on a plan with a hard and a soft meter.
type metered struct {
	t           *testing.T
	st          *store.Store
	pool        *pgxpool.Pool
	app         store.App
	owner       uuid.UUID
	acme, other uuid.UUID
}

func newMetered(t *testing.T) *metered {
	t.Helper()
	st, pool := setup(t)
	m := &metered{t: t, st: st, pool: pool, owner: user(t, st, "a@acme.test")}
	var err error
	if m.app, _, err = st.ApplyApp(ctx, operator, devflow); err != nil {
		t.Fatal(err)
	}
	limits := `{"features":{"sso":true},"meters":{
		"devflow.runs":{"limit":10,"hard":true},
		"devflow.minutes":{"limit":100,"period":"day"},
		"devflow.seats":{"limit":-1,"period":"total","hard":true},
		"other.thing":{"limit":1}}}`
	if _, err := st.PutPlan(ctx, operator, store.Plan{ID: "pro", Limits: json.RawMessage(limits)}); err != nil {
		t.Fatal(err)
	}
	for slug, id := range map[string]*uuid.UUID{"acme": &m.acme, "globex": &m.other} {
		tn := tenant(t, st, m.owner, slug)
		if _, err := st.EnableApp(ctx, operator, tn.ID, "devflow"); err != nil {
			t.Fatal(err)
		}
		*id = tn.ID
	}
	if _, err := st.SetTenantPlan(ctx, operator, m.acme, "pro", nil); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *metered) record(tid uuid.UUID, id, meter string, q int64, at time.Time) string {
	m.t.Helper()
	res, err := m.st.RecordUsage(ctx, m.app, tid, []store.UsageEvent{{ID: id, Meter: meter, Quantity: q, Time: at}})
	if err != nil {
		m.t.Fatal(err)
	}
	return res[0].Status
}

func (m *metered) used(tid uuid.UUID, meter string) int64 {
	m.t.Helper()
	e, err := m.st.AppEntitlementsFor(ctx, m.app, tid)
	if err != nil {
		m.t.Fatal(err)
	}
	for _, u := range e.Meters {
		if u.Meter == meter {
			return u.Used
		}
	}
	return -1
}

// thresholds are the usage.threshold events announced for a tenant, as meter:percent:used.
func (m *metered) thresholds(tid uuid.UUID) []string {
	m.t.Helper()
	rows, err := m.pool.Query(ctx, `SELECT (payload->>'meter') || ':' || (payload->>'percent') || ':' || (payload->>'used')
		FROM outbox WHERE tenant_id = $1 AND type = 'matura.usage.threshold' ORDER BY id`, tid)
	if err != nil {
		m.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			m.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func isInvalid(err error) bool { var i *store.InvalidError; return errors.As(err, &i) }

// TestUsageIsCountedOnce: a reported event counts once however often it is sent, in the period it happened in, and is
// never refused for being over a limit; each threshold is announced once.
func TestUsageIsCountedOnce(t *testing.T) {
	m := newMetered(t)
	now := time.Now()
	for i, want := range []string{"recorded", "duplicate", "duplicate"} {
		if got := m.record(m.acme, "e1", "runs", 7, now); got != want {
			t.Fatalf("send %d: %s", i, got)
		}
	}
	if n := m.used(m.acme, "devflow.runs"); n != 7 {
		t.Fatalf("used %d", n)
	}
	if got := m.thresholds(m.acme); len(got) != 0 {
		t.Fatalf("below 80%%: %v", got)
	}
	m.record(m.acme, "e2", "runs", 1, now) // 80%
	m.record(m.acme, "e3", "runs", 1, now) // still 80%
	m.record(m.acme, "e4", "runs", 5, now) // over: recorded all the same
	m.record(m.acme, "e5", "runs", 1, now)
	if n := m.used(m.acme, "devflow.runs"); n != 15 {
		t.Fatalf("used %d", n)
	}
	if got := m.thresholds(m.acme); !slices.Equal(got, []string{"devflow.runs:80:8", "devflow.runs:100:14"}) {
		t.Fatalf("thresholds %v", got)
	}
	// the same ids in another tenant are other events, and its use is its own
	if got := m.record(m.other, "e1", "runs", 2, now); got != "recorded" || m.used(m.other, "devflow.runs") != 2 ||
		m.used(m.acme, "devflow.runs") != 15 || len(m.thresholds(m.other)) != 0 {
		t.Fatalf("other tenant: %s %d", got, m.used(m.other, "devflow.runs"))
	}
	// late usage counts in its own period, not today's
	m.record(m.acme, "late", "minutes", 90, now.Add(-48*time.Hour))
	if n := m.used(m.acme, "devflow.minutes"); n != 0 {
		t.Fatalf("yesterday's minutes counted today: %d", n)
	}
	// unlimited meters are counted and never announced
	m.record(m.acme, "s1", "seats", 1000, now.Add(-30*24*time.Hour))
	m.record(m.acme, "u1", "unplanned", 4, now)
	if m.used(m.acme, "devflow.seats") != 1000 || m.used(m.acme, "devflow.unplanned") != 4 || len(m.thresholds(m.acme)) != 3 {
		t.Fatalf("seats %d, unplanned %d, thresholds %v", m.used(m.acme, "devflow.seats"),
			m.used(m.acme, "devflow.unplanned"), m.thresholds(m.acme))
	}
}

func TestUsageIsChecked(t *testing.T) {
	m := newMetered(t)
	ok := store.UsageEvent{ID: "ok", Meter: "runs", Quantity: 1}
	for name, bad := range map[string]store.UsageEvent{
		"no id":      {Meter: "runs"},
		"long id":    {ID: strings.Repeat("x", 201), Meter: "runs"},
		"meter":      {ID: "m", Meter: "devflow.runs"},
		"negative":   {ID: "n", Meter: "runs", Quantity: -1},
		"future":     {ID: "f", Meter: "runs", Time: time.Now().Add(time.Hour)},
		"too old":    {ID: "o", Meter: "runs", Time: time.Now().Add(-36 * 24 * time.Hour)},
		"upper case": {ID: "u", Meter: "Runs"},
	} {
		// one bad event refuses the whole report, so nothing of it is half counted
		if _, err := m.st.RecordUsage(ctx, m.app, m.acme, []store.UsageEvent{ok, bad}); !isInvalid(err) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := m.st.ConsumeQuota(ctx, m.app, m.acme, bad); !isInvalid(err) {
			t.Errorf("consume %s: %v", name, err)
		}
	}
	for _, n := range []int{0, 1001} {
		if _, err := m.st.RecordUsage(ctx, m.app, m.acme, make([]store.UsageEvent, n)); !isInvalid(err) {
			t.Errorf("%d events: %v", n, err)
		}
	}
	if m.used(m.acme, "devflow.runs") != 0 {
		t.Error("a refused report counted something")
	}

	// only for tenants that have the app enabled
	if err := m.st.DisableApp(ctx, operator, m.other, "devflow"); err != nil {
		t.Fatal(err)
	}
	for name, tid := range map[string]uuid.UUID{"disabled": m.other, "unknown": uuid.New()} {
		if _, err := m.st.RecordUsage(ctx, m.app, tid, []store.UsageEvent{ok}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s record: %v", name, err)
		}
		if _, err := m.st.ConsumeQuota(ctx, m.app, tid, ok); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s consume: %v", name, err)
		}
		if _, err := m.st.AppEntitlementsFor(ctx, m.app, tid); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s entitlements: %v", name, err)
		}
	}

	for name, limits := range map[string]string{
		"no app": `{"meters":{"runs":{}}}`, "bad name": `{"meters":{"devflow.Runs":{}}}`,
		"bad period": `{"meters":{"devflow.runs":{"period":"week"}}}`,
	} {
		if _, err := m.st.PutPlan(ctx, operator, store.Plan{ID: "bad", Limits: json.RawMessage(limits)}); !isInvalid(err) {
			t.Errorf("plan with %s: %v", name, err)
		}
	}
}

// TestHardQuotaUnderConcurrency: consumers racing for a hard limit never get more than it, a retry of an event gets
// its first answer without consuming again, and a refused consume records nothing.
func TestHardQuotaUnderConcurrency(t *testing.T) {
	m := newMetered(t)
	var mu sync.Mutex
	var allowed []string
	var wg sync.WaitGroup
	for i := range 25 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprint("c", i)
			r, err := m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: id, Meter: "runs", Quantity: 1})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if r.Allowed {
				allowed = append(allowed, id)
			}
		}()
	}
	wg.Wait()
	if len(allowed) != 10 || m.used(m.acme, "devflow.runs") != 10 {
		t.Fatalf("allowed %d of a limit of 10, used %d", len(allowed), m.used(m.acme, "devflow.runs"))
	}
	var events int
	if err := m.pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE type = 'matura.usage.threshold'`).Scan(&events); err != nil || events != 2 {
		t.Fatalf("%d threshold events (%v)", events, err)
	}
	r, err := m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: allowed[0], Meter: "runs", Quantity: 1})
	if err != nil || !r.Allowed || !r.Duplicate || r.Used != 10 || *r.Remaining != 0 || *r.Limit != 10 || r.Period != "month" {
		t.Fatalf("retry: %+v %v", r, err)
	}
	r, err = m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: "over", Meter: "runs", Quantity: 1})
	if err != nil || r.Allowed || r.Duplicate || r.Used != 10 || *r.Remaining != 0 {
		t.Fatalf("over the limit: %+v %v", r, err)
	}
	// refused then, so not remembered as consumed: it is allowed once the limit is raised
	if _, err := m.st.SetTenantPlan(ctx, operator, m.acme, "pro",
		json.RawMessage(`{"meters":{"devflow.runs":{"limit":12,"hard":true}}}`)); err != nil {
		t.Fatal(err)
	}
	r, err = m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: "over", Meter: "runs", Quantity: 1})
	if err != nil || !r.Allowed || r.Duplicate || r.Used != 11 || *r.Remaining != 1 {
		t.Fatalf("after the raise: %+v %v", r, err)
	}
	// more than what is left is refused whole; an enormous quantity never gets through
	r, err = m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: "two", Meter: "runs", Quantity: 2})
	if err != nil || r.Allowed || r.Used != 11 {
		t.Fatalf("two of one left: %+v %v", r, err)
	}
	r, err = m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: "huge", Meter: "runs", Quantity: math.MaxInt64})
	if r.Allowed && err == nil || m.used(m.acme, "devflow.runs") != 11 {
		t.Fatalf("enormous quantity: %+v %v", r, err)
	}
}

// TestSoftAndMissingLimitsAllow: only a hard limit refuses.
func TestSoftAndMissingLimitsAllow(t *testing.T) {
	m := newMetered(t)
	for _, c := range []struct {
		meter, period string
		q             int64
		remaining     *int64
	}{
		{"minutes", "day", 150, new(int64)}, // soft: over, allowed, nothing left
		{"seats", "total", 5, nil},          // negative limit: unlimited
		{"unplanned", "month", 5, nil},
	} {
		r, err := m.st.ConsumeQuota(ctx, m.app, m.acme, store.UsageEvent{ID: c.meter, Meter: c.meter, Quantity: c.q})
		if err != nil || !r.Allowed || r.Used != c.q || r.Period != c.period ||
			(r.Remaining == nil) != (c.remaining == nil) || c.remaining != nil && *r.Remaining != *c.remaining {
			t.Errorf("%s: %+v %v", c.meter, r, err)
		}
	}
	// a quota consume and a usage report share the event ids
	if got := m.record(m.acme, "unplanned", "unplanned", 5, time.Now()); got != "duplicate" {
		t.Errorf("reporting a consumed event: %s", got)
	}
}

// TestAppEntitlements: an app sees its own meters, with limits and current use, and the tenant's features.
func TestAppEntitlements(t *testing.T) {
	m := newMetered(t)
	m.record(m.acme, "a", "runs", 3, time.Now())
	e, err := m.st.AppEntitlementsFor(ctx, m.app, m.acme)
	if err != nil || e.Plan == nil || e.Plan.ID != "pro" || !e.Features["sso"] || e.Version == 0 {
		t.Fatalf("%+v %v", e, err)
	}
	var got []string
	for _, u := range e.Meters {
		got = append(got, fmt.Sprintf("%s %s %d %v", u.Meter, u.Period, u.Used, u.Hard))
		if u.Meter == "devflow.runs" && (u.Limit == nil || *u.Limit != 10 || u.PeriodStart.Day() != 1) {
			t.Errorf("runs: %+v", u)
		}
	}
	want := []string{"devflow.minutes day 0 false", "devflow.runs month 3 true", "devflow.seats total 0 true"}
	if !slices.Equal(got, want) {
		t.Fatalf("meters %v, want %v (and nothing of other apps)", got, want)
	}
	plain, err := m.st.AppEntitlementsFor(ctx, m.app, m.other)
	if err != nil || plain.Plan != nil || len(plain.Meters) != 0 || len(plain.Features) != 0 {
		t.Fatalf("tenant without a plan: %+v %v", plain, err)
	}
}

// TestBillingExportStore: the link to a billing customer, the export cursor, refused events and their replay.
func TestBillingExportStore(t *testing.T) {
	m := newMetered(t)
	if got, err := m.st.BillingExports(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("before any export: %v %v", got, err)
	}
	if _, err := m.st.GetBillingCustomer(ctx, operator, m.acme); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no link yet: %v", err)
	}
	for _, bad := range [][2]string{{"paypal", "c"}, {"stripe", "  "}, {"stripe", strings.Repeat("c", 256)}} {
		if _, err := m.st.SetBillingCustomer(ctx, operator, m.acme, bad[0], bad[1], ""); !isInvalid(err) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	first, err := m.st.SetBillingCustomer(ctx, operator, m.acme, "stripe", " cus_1 ", "")
	if err != nil || first.CustomerID != "cus_1" || first.SubscriptionID != nil {
		t.Fatalf("%+v %v", first, err)
	}
	second, err := m.st.SetBillingCustomer(ctx, operator, m.acme, "lago", "cus_2", "sub_2")
	if err != nil || second.Version <= first.Version {
		t.Fatalf("relink: %+v %v", second, err)
	}
	got, err := m.st.GetBillingCustomer(ctx, operator, m.acme)
	if err != nil || got.Provider != "lago" || got.CustomerID != "cus_2" || *got.SubscriptionID != "sub_2" {
		t.Fatalf("%+v %v", got, err)
	}

	if _, _, err := m.st.PendingUsage(ctx, "lago", 2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an export that was not started: %v", err)
	}
	if began, err := m.st.StartBillingExport(ctx, "lago"); err != nil || began == nil || began.Unbilled != 0 {
		t.Fatalf("start: %+v %v", began, err)
	}
	if began, err := m.st.StartBillingExport(ctx, "lago"); err != nil || began != nil {
		t.Fatalf("started already: %+v %v", began, err)
	}
	m.record(m.acme, "same", "runs", 1, time.Now())
	m.record(m.other, "same", "runs", 2, time.Now())
	m.record(m.acme, "next", "runs", 3, time.Now())
	items, cursor, err := m.st.PendingUsage(ctx, "lago", 2)
	if err != nil || cursor != 0 || len(items) != 2 {
		t.Fatalf("pending: %v %d %v", items, cursor, err)
	}
	if items[0].CustomerID != "cus_2" || items[0].SubscriptionID != "sub_2" || items[1].CustomerID != "" ||
		items[0].EventID == items[1].EventID || !strings.HasSuffix(items[0].EventID, ":same") || items[0].Seq >= items[1].Seq {
		t.Fatalf("items: %+v", items)
	}
	// a link to another provider counts for nothing here, and what was reported before is not the new provider's
	if began, err := m.st.StartBillingExport(ctx, "stripe"); err != nil || began == nil || began.Unbilled != 3 {
		t.Fatalf("start of stripe: %+v %v", began, err)
	}
	m.record(m.acme, "linked to lago", "runs", 4, time.Now())
	if other, cursor, err := m.st.PendingUsage(ctx, "stripe", 10); err != nil || len(other) != 0 || cursor != items[1].Seq+2 {
		t.Fatalf("stripe: %+v %d %v", other, cursor, err)
	}
	refusal := []store.RejectedUsage{{Seq: items[0].Seq, Status: 422, Error: "no"}}
	for range 2 { // recorded again, it stays one dead letter
		if err := m.st.UsageExported(ctx, "lago", items[1].Seq, 0, 1, refusal, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	// the cursor never goes back
	if err := m.st.UsageExported(ctx, "lago", 0, 0, 0, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rest, cursor, err := m.st.PendingUsage(ctx, "lago", 10); err != nil || cursor != items[1].Seq || len(rest) != 2 {
		t.Fatalf("after export: %+v %d %v", rest, cursor, err)
	}
	status, err := m.st.BillingExports(ctx)
	if err != nil || len(status) != 2 || status[0].Provider != "lago" || status[0].Pending != 2 || status[0].Skipped != 2 {
		t.Fatalf("status: %+v %v", status, err)
	}
	letters, err := m.st.DeadLetters(ctx, 0, 10)
	if err != nil || len(letters) != 1 || letters[0].TenantID != m.acme || letters[0].EventID != "same" ||
		letters[0].App != "devflow" || letters[0].Quantity != 1 || letters[0].Status != 422 {
		t.Fatalf("dead letters: %+v %v", letters, err)
	}
	if after, err := m.st.DeadLetters(ctx, letters[0].ID, 10); err != nil || len(after) != 0 {
		t.Fatalf("paging: %+v %v", after, err)
	}
	// a tenant's own scope neither sees nor replays dead letters
	tenantScope := store.Scope{TenantID: m.acme, UserID: m.owner}
	if _, err := m.st.ReplayDeadLetters(ctx, tenantScope, letters[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tenant replay: %v", err)
	}
	if _, err := m.st.ReplayDeadLetters(ctx, operator, letters[0].ID+100); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown dead letter: %v", err)
	}
	if n, err := m.st.ReplayDeadLetters(ctx, operator, letters[0].ID); n != 1 || err != nil {
		t.Fatalf("replay: %d %v", n, err)
	}
	if n, err := m.st.ReplayDeadLetters(ctx, operator, 0); n != 0 || err != nil {
		t.Fatalf("replay of nothing: %d %v", n, err)
	}
	again, _, err := m.st.PendingUsage(ctx, "lago", 10)
	if err != nil || len(again) != 3 || again[2].EventID != items[0].EventID || again[2].Seq <= again[1].Seq {
		t.Fatalf("replayed event is queued behind the rest: %+v %v", again, err)
	}
}
