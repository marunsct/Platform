// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MaxUsageMonths is the longest usage history one request reads.
const MaxUsageMonths = 24

// MeterUse is how much of one meter was used.
type MeterUse struct {
	Meter string `json:"meter"` // <app slug>.<name>
	App   string `json:"app"`
	Name  string `json:"name"`
	Used  int64  `json:"used"`
}

// UsageMonth is what was used in one calendar month (UTC).
type UsageMonth struct {
	Start  time.Time  `json:"start"`
	Meters []MeterUse `json:"meters"`
}

// UsageHistory is a tenant's use by the month (GET /v1/tenants/{tid}/usage).
type UsageHistory struct {
	Months []UsageMonth      `json:"months"` // newest first; only those with a counter
	Totals []MeterUse        `json:"totals"` // meters counted without a period
	Apps   map[string]string `json:"apps"`   // names of the apps above that the tenant has or had, by slug
}

// UsageHistoryOf adds up a tenant's counters for this month and the ones before it, months in all. dayKept is how long
// day counters are kept (PruneUsage; 0: for ever): those of a month that began earlier are left out, since what is
// left of them is less than the month's use. A meter whose period changed within a month has both parts in it.
func (s *Store) UsageHistoryOf(ctx context.Context, sc Scope, tenantID uuid.UUID, months int, dayKept time.Duration) (UsageHistory, error) {
	out := UsageHistory{Months: []UsageMonth{}, Totals: []MeterUse{}, Apps: map[string]string{}}
	if months < 1 || months > MaxUsageMonths {
		return out, invalid("months must be 1 to %d", MaxUsageMonths)
	}
	now := time.Now()
	this := periodStart("month", now)
	since, wholeSince := this.AddDate(0, 1-months, 0), time.Time{}
	if dayKept > 0 {
		wholeSince = now.Add(-dayKept)
	}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT period = 'total' AS total,
				CASE WHEN period = 'total' THEN period_start ELSE date_trunc('month', period_start, 'UTC') END AS start,
				meter, least(sum(quantity), 9223372036854775807)::bigint
			FROM usage_counter WHERE tenant_id = $1 AND (period = 'total' OR (period_start >= $2 AND period_start < $3
				AND (period = 'month' OR date_trunc('month', period_start, 'UTC') >= $4)))
			GROUP BY 1, 2, 3 ORDER BY 1, 2 DESC, 3`, tenantID, since, this.AddDate(0, 1, 0), wholeSince)
		if err != nil {
			return err
		}
		var total bool
		var start time.Time
		var u MeterUse
		if _, err := pgx.ForEachRow(rows, []any{&total, &start, &u.Meter, &u.Used}, func() error {
			u.App, u.Name, _ = strings.Cut(u.Meter, ".")
			if total {
				out.Totals = append(out.Totals, u)
				return nil
			}
			if n := len(out.Months); n == 0 || !out.Months[n-1].Start.Equal(start) {
				out.Months = append(out.Months, UsageMonth{Start: start.UTC()})
			}
			m := &out.Months[len(out.Months)-1]
			m.Meters = append(m.Meters, u)
			return nil
		}); err != nil {
			return err
		}
		used := map[string]bool{}
		for _, m := range out.Months {
			for _, u := range m.Meters {
				used[u.App] = true
			}
		}
		for _, u := range out.Totals {
			used[u.App] = true
		}
		if len(used) == 0 {
			return nil
		}
		// by the tenant's own record of the app, which stays when the app is turned off
		if rows, err = tx.Query(ctx, `SELECT a.slug, a.name FROM tenant_app ta JOIN app a ON a.id = ta.app_id
			WHERE ta.tenant_id = $1`, tenantID); err != nil {
			return err
		}
		var slug, name string
		_, err = pgx.ForEachRow(rows, []any{&slug, &name}, func() error {
			if used[slug] {
				out.Apps[slug] = name
			}
			return nil
		})
		return err
	})
	return out, err
}
