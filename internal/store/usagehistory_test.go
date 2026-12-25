// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
)

// counter writes a counter as usage of that time would have left it.
func (m *metered) counter(tid uuid.UUID, meter, period string, start time.Time, quantity int64) {
	m.t.Helper()
	if err := pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO usage_counter (tenant_id, meter, period, period_start, quantity)
			VALUES ($1, $2, $3, $4, $5)`, tid, meter, period, start, quantity)
		return err
	}); err != nil {
		m.t.Fatal(err)
	}
}

func (m *metered) history(tid uuid.UUID, months int, kept time.Duration) store.UsageHistory {
	m.t.Helper()
	h, err := m.st.UsageHistoryOf(ctx, store.Scope{UserID: m.owner}, tid, months, kept)
	if err != nil {
		m.t.Fatal(err)
	}
	return h
}

// monthsAgo is the first of the month n months before this one, in UTC.
func monthsAgo(n int) time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month()-time.Month(n), 1, 0, 0, 0, 0, time.UTC)
}

// usedIn is what a history says of one meter in the month that began at start; -1: nothing.
func usedIn(h store.UsageHistory, start time.Time, meter string) int64 {
	for _, mo := range h.Months {
		for _, u := range mo.Meters {
			if mo.Start.Equal(start) && u.Meter == meter {
				return u.Used
			}
		}
	}
	return -1
}

// TestUsageHistoryMonths: months newest first, month counters as they are, day counters added up by the month in UTC,
// and what is counted without a period apart.
func TestUsageHistoryMonths(t *testing.T) {
	m := newMetered(t)
	this, last, before := monthsAgo(0), monthsAgo(1), monthsAgo(3)
	m.record(m.acme, "now", "runs", 7, time.Now())
	m.counter(m.acme, "devflow.runs", "month", last, 40)
	m.counter(m.acme, "devflow.runs", "month", before, 30)
	// the first and the last day of a month, wherever the database thinks it is
	m.counter(m.acme, "devflow.minutes", "day", last, 5)
	m.counter(m.acme, "devflow.minutes", "day", this.AddDate(0, 0, -1), 6)
	m.counter(m.acme, "devflow.minutes", "day", this, 100)
	m.record(m.acme, "seat", "seats", 3, time.Now())
	// a plan that changed a meter's period in the middle of a month: both parts count
	m.counter(m.acme, "devflow.runs", "day", last.AddDate(0, 0, 9), 2)
	m.counter(m.acme, "devflow.runs", "month", monthsAgo(12), 9)

	h := m.history(m.acme, 12, 0)
	if len(h.Months) != 3 || !h.Months[0].Start.Equal(this) || !h.Months[1].Start.Equal(last) || !h.Months[2].Start.Equal(before) {
		t.Fatalf("months: %+v", h.Months)
	}
	if h.Months[0].Start.Location() != time.UTC {
		t.Errorf("a month starts in %s", h.Months[0].Start.Location())
	}
	for _, c := range []struct {
		start time.Time
		meter string
		want  int64
	}{{this, "devflow.runs", 7}, {last, "devflow.runs", 42}, {before, "devflow.runs", 30}, {this, "devflow.minutes", 100},
		{last, "devflow.minutes", 11}, {before, "devflow.minutes", -1}, {this, "devflow.seats", -1}} {
		if got := usedIn(h, c.start, c.meter); got != c.want {
			t.Errorf("%s in %s: %d, want %d", c.meter, c.start.Format("2006-01"), got, c.want)
		}
	}
	if u := h.Months[0].Meters[0]; u.Meter != "devflow.minutes" || u.App != "devflow" || u.Name != "minutes" {
		t.Errorf("meter: %+v", u)
	}
	if len(h.Totals) != 1 || h.Totals[0] != (store.MeterUse{Meter: "devflow.seats", App: "devflow", Name: "seats", Used: 3}) {
		t.Errorf("totals: %+v", h.Totals)
	}
	if len(h.Apps) != 1 || h.Apps["devflow"] == "" {
		t.Errorf("apps: %v", h.Apps)
	}
	if h := m.history(m.acme, 1, 0); len(h.Months) != 1 || !h.Months[0].Start.Equal(this) {
		t.Errorf("one month: %+v", h.Months)
	}
	if h := m.history(m.acme, 13, 0); len(h.Months) != 4 || usedIn(h, monthsAgo(12), "devflow.runs") != 9 {
		t.Errorf("13 months: %+v", h.Months)
	}
	// an app that was turned off keeps its name beside what it used
	if err := m.st.DisableApp(ctx, operator, m.acme, "devflow"); err != nil {
		t.Fatal(err)
	}
	if h := m.history(m.acme, 12, 0); h.Apps["devflow"] == "" {
		t.Errorf("apps after disabling: %v", h.Apps)
	}
}

// TestUsageHistoryPrunedDays: a month whose first days are older than what is kept has lost day counters, so its sum
// would be too low: it is left out. Month counters are never pruned and stay.
func TestUsageHistoryPrunedDays(t *testing.T) {
	m := newMetered(t)
	old := monthsAgo(3)
	m.counter(m.acme, "devflow.minutes", "day", old.AddDate(0, 0, 27), 5)
	m.counter(m.acme, "devflow.runs", "month", old, 30)
	m.counter(m.acme, "devflow.minutes", "day", monthsAgo(0), 8)
	if h := m.history(m.acme, 12, 0); usedIn(h, old, "devflow.minutes") != 5 {
		t.Errorf("nothing pruned: %+v", h.Months)
	}
	kept := time.Since(old.AddDate(0, 0, 10))
	h := m.history(m.acme, 12, kept)
	if usedIn(h, old, "devflow.minutes") != -1 || usedIn(h, old, "devflow.runs") != 30 {
		t.Errorf("a month with pruned days: %+v", h.Months)
	}
	// the current month is whole under the shortest retention there is
	if h := m.history(m.acme, 12, store.MinUsageRetention); usedIn(h, monthsAgo(0), "devflow.minutes") != 8 {
		t.Errorf("this month: %+v", h.Months)
	}
}

// TestUsageHistoryStaysInTheOrganisation: another organisation's counters never appear, in operator scope either.
func TestUsageHistoryStaysInTheOrganisation(t *testing.T) {
	m := newMetered(t)
	m.record(m.other, "e1", "runs", 4, time.Now())
	m.counter(m.other, "devflow.runs", "month", monthsAgo(1), 40)
	m.counter(m.other, "devflow.seats", "total", time.Unix(0, 0), 3)
	for name, sc := range map[string]store.Scope{"member": {UserID: m.owner}, "operator": operator} {
		h, err := m.st.UsageHistoryOf(ctx, sc, m.acme, 24, 0)
		if err != nil {
			t.Fatal(err)
		}
		// lists, not null, when there is nothing
		if h.Months == nil || h.Totals == nil || h.Apps == nil || len(h.Months)+len(h.Totals)+len(h.Apps) != 0 {
			t.Errorf("%s: %+v", name, h)
		}
	}
	if h := m.history(m.other, 24, 0); len(h.Months) != 2 || len(h.Totals) != 1 {
		t.Errorf("its own: %+v", h)
	}
}

// TestUsageHistoryLargeSums: day counters that add up to more than an int64 holds do not fail the request.
func TestUsageHistoryLargeSums(t *testing.T) {
	m := newMetered(t)
	m.counter(m.acme, "devflow.minutes", "day", monthsAgo(1), math.MaxInt64)
	m.counter(m.acme, "devflow.minutes", "day", monthsAgo(1).AddDate(0, 0, 1), 1)
	if got := usedIn(m.history(m.acme, 2, 0), monthsAgo(1), "devflow.minutes"); got != math.MaxInt64 {
		t.Errorf("sum: %d", got)
	}
}
