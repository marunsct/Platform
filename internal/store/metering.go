// SPDX-License-Identifier: Apache-2.0

package store

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Metering and quotas (TS18, technical specification §22). Plans limit meters per period:
//
//	"meters": {"devflow.runs": {"limit": 1000, "period": "month", "hard": true}}
//
// Apps report usage (idempotent by event id) and, for hard limits, consume quota atomically before doing the work.

// MeterLimit is a plan's limit on one meter. Limit nil (or negative) means unlimited; the period is month (calendar
// month, UTC; the default), day or total; hard limits refuse a quota consume that would pass them, soft ones only
// announce the 80% and 100% thresholds.
type MeterLimit struct {
	Limit  *int64 `json:"limit,omitempty"`
	Period string `json:"period,omitempty"`
	Hard   bool   `json:"hard,omitempty"`
}

func (m MeterLimit) period() string {
	if m.Period == "" {
		return "month"
	}
	return m.Period
}

func (m MeterLimit) limited() bool { return m.Limit != nil && *m.Limit >= 0 }

var (
	meterName   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// validMeters checks a plan's or override's meters.
func validMeters(ms map[string]MeterLimit) error {
	for name, m := range ms {
		app, short, ok := strings.Cut(name, ".")
		if !ok || !slugPattern.MatchString(app) || !meterName.MatchString(short) {
			return invalid("meter %q must be <app slug>.<name>, e.g. devflow.runs", name)
		}
		switch m.Period {
		case "", "month", "day", "total":
		default:
			return invalid("meter %q: period must be month, day or total", name)
		}
	}
	return nil
}

// periodStart is the start of the period t falls in.
func periodStart(period string, t time.Time) time.Time {
	t = t.UTC()
	switch period {
	case "day":
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	case "total":
		return time.Unix(0, 0).UTC()
	}
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// UsageEvent is usage an app reports.
type UsageEvent struct {
	ID       string    `json:"id"`
	Meter    string    `json:"meter"` // the app's own name (runs); stored as <app>.<meter>
	Quantity int64     `json:"quantity"`
	Time     time.Time `json:"time"`
}

// UsageResult says what became of one reported event.
type UsageResult struct {
	ID     string `json:"id"`
	Status string `json:"status"` // recorded or duplicate
}

const usageWindow = 35 * 24 * time.Hour // how late usage may arrive (it counts in the period it occurred in)

func (e *UsageEvent) check(now time.Time) error {
	switch {
	case e.ID == "" || len(e.ID) > 200:
		return invalid("each usage event needs an id (at most 200 characters) so a retry is not counted twice")
	case !meterName.MatchString(e.Meter):
		return invalid("meter %q must be lowercase letters, digits and _", e.Meter)
	case e.Quantity < 0:
		return invalid("quantity must not be negative")
	}
	if e.Time.IsZero() {
		e.Time = now
	}
	if e.Time.After(now.Add(5*time.Minute)) || e.Time.Before(now.Add(-usageWindow)) {
		return invalid("usage time must be within the last 35 days")
	}
	return nil
}

// counterAdd adds quantity to the meter's counter for the period of t, announcing the 80% and 100% thresholds of a
// limit once per period (matura.usage.threshold to the app, and the audit log). It returns the new total.
func counterAdd(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID, meter string, lim MeterLimit, quantity int64, t time.Time) (int64, error) {
	start := periodStart(lim.period(), t)
	var total int64
	var notified int
	if err := tx.QueryRow(ctx, `INSERT INTO usage_counter (tenant_id, meter, period, period_start, quantity)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (tenant_id, meter, period, period_start)
		DO UPDATE SET quantity = usage_counter.quantity + EXCLUDED.quantity
		RETURNING quantity, notified_pct`, tenantID, meter, lim.period(), start, quantity).Scan(&total, &notified); err != nil {
		return 0, err
	}
	if !lim.limited() || *lim.Limit == 0 && total == 0 {
		return total, nil
	}
	pct := 0
	switch {
	case total >= *lim.Limit:
		pct = 100
	case total*100 >= *lim.Limit*80:
		pct = 80
	}
	if pct <= notified {
		return total, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE usage_counter SET notified_pct = $5 WHERE tenant_id = $1 AND meter = $2
		AND period = $3 AND period_start = $4`, tenantID, meter, lim.period(), start, pct); err != nil {
		return 0, err
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return 0, err
	}
	return total, emit(ctx, tx, v, tenantID, "usage.threshold", "tenants/"+tenantID.String()+"/usage/"+meter,
		map[string]any{"tenant_id": tenantID, "app_id": appID, "meter": meter, "period": lim.period(),
			"period_start": start, "used": total, "limit": *lim.Limit, "percent": pct, "hard": lim.Hard})
}

func meterLimit(l Limits, meter string) MeterLimit {
	if m, ok := l.Meters[meter]; ok {
		return m
	}
	return MeterLimit{}
}

// RecordUsage stores usage an app reports for a tenant that enabled it. Usage is never refused for being over a
// limit (it already happened); use ConsumeQuota before the work for hard limits.
func (s *Store) RecordUsage(ctx context.Context, app App, tenantID uuid.UUID, events []UsageEvent) ([]UsageResult, error) {
	if len(events) == 0 || len(events) > 1000 {
		return nil, invalid("send 1 to 1000 usage events")
	}
	now := time.Now()
	for i := range events {
		if err := events[i].check(now); err != nil {
			return nil, err
		}
	}
	out := make([]UsageResult, 0, len(events))
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := tenantUsesApp(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		lim, err := effectiveLimits(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		var recorded []UsageEvent
		for _, e := range events {
			full := app.Slug + "." + e.Meter
			tag, err := tx.Exec(ctx, `INSERT INTO usage_event (tenant_id, app_id, meter, quantity, event_id, occurred_at)
				VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, tenantID, app.ID, full, e.Quantity, e.ID, e.Time)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				out = append(out, UsageResult{ID: e.ID, Status: "duplicate"})
				continue
			}
			recorded = append(recorded, e)
			out = append(out, UsageResult{ID: e.ID, Status: "recorded"})
		}
		// each counter's row stays locked until commit: always taken in one order, two reports cannot wait for each other
		slices.SortStableFunc(recorded, func(a, b UsageEvent) int {
			return cmp.Or(cmp.Compare(a.Meter, b.Meter), a.Time.Compare(b.Time))
		})
		for _, e := range recorded {
			full := app.Slug + "." + e.Meter
			if _, err := counterAdd(ctx, tx, tenantID, app.ID, full, meterLimit(lim, full), e.Quantity, e.Time); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func tenantUsesApp(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_app WHERE tenant_id = $1 AND app_id = $2
		AND status = 'enabled')`, tenantID, appID).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// QuotaResult answers a quota consume.
type QuotaResult struct {
	Allowed   bool   `json:"allowed"`
	Meter     string `json:"meter"`
	Used      int64  `json:"used"`
	Limit     *int64 `json:"limit"`
	Remaining *int64 `json:"remaining"`
	Period    string `json:"period"`
	Duplicate bool   `json:"duplicate,omitempty"` // this event id was consumed before
}

// ConsumeQuota records quantity of a meter only if the tenant's limit allows it, atomically: concurrent consumers
// never take a hard limit past its value. The event id makes a retry return the first answer without consuming
// again. A soft or missing limit always allows.
func (s *Store) ConsumeQuota(ctx context.Context, app App, tenantID uuid.UUID, e UsageEvent) (QuotaResult, error) {
	if err := e.check(time.Now()); err != nil {
		return QuotaResult{}, err
	}
	full := app.Slug + "." + e.Meter
	out := QuotaResult{Meter: full}
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := tenantUsesApp(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		lim, err := effectiveLimits(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		ml := meterLimit(lim, full)
		out.Period, out.Limit = ml.period(), ml.Limit
		start := periodStart(ml.period(), e.Time)
		// lock the period's counter (creating it), so consumers queue here
		if _, err := tx.Exec(ctx, `INSERT INTO usage_counter (tenant_id, meter, period, period_start) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, tenantID, full, ml.period(), start); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT quantity FROM usage_counter WHERE tenant_id = $1 AND meter = $2 AND period = $3
			AND period_start = $4 FOR UPDATE`, tenantID, full, ml.period(), start).Scan(&out.Used); err != nil {
			return err
		}
		var seen bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM usage_event WHERE tenant_id = $1 AND app_id = $2
			AND event_id = $3)`, tenantID, app.ID, e.ID).Scan(&seen); err != nil {
			return err
		}
		if seen {
			out.Allowed, out.Duplicate = true, true
		} else if ml.Hard && ml.limited() && out.Used+e.Quantity > *ml.Limit {
			out.Allowed = false
		} else {
			if _, err := tx.Exec(ctx, `INSERT INTO usage_event (tenant_id, app_id, meter, quantity, event_id, occurred_at)
				VALUES ($1, $2, $3, $4, $5, $6)`, tenantID, app.ID, full, e.Quantity, e.ID, e.Time); err != nil {
				return mapErr(err)
			}
			if out.Used, err = counterAdd(ctx, tx, tenantID, app.ID, full, ml, e.Quantity, e.Time); err != nil {
				return err
			}
			out.Allowed = true
		}
		if ml.limited() {
			r := max(*ml.Limit-out.Used, 0)
			out.Remaining = &r
		}
		return nil
	})
	return out, err
}

// MeterUsage is one meter's use in its current period.
type MeterUsage struct {
	Meter       string    `json:"meter"`
	Period      string    `json:"period"`
	PeriodStart time.Time `json:"period_start"`
	Used        int64     `json:"used"`
	Limit       *int64    `json:"limit"`
	Hard        bool      `json:"hard"`
}

// meterUsage lists the current period of every meter the tenant has a limit on or has used.
func meterUsage(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, lim Limits, now time.Time) ([]MeterUsage, error) {
	byMeter := map[string]MeterUsage{}
	for name, m := range lim.Meters {
		byMeter[name] = MeterUsage{Meter: name, Period: m.period(), PeriodStart: periodStart(m.period(), now), Limit: m.Limit, Hard: m.Hard}
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT meter FROM usage_counter WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, err
	}
	used, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, name := range used {
		if _, ok := byMeter[name]; !ok {
			byMeter[name] = MeterUsage{Meter: name, Period: "month", PeriodStart: periodStart("month", now)}
		}
	}
	out := make([]MeterUsage, 0, len(byMeter))
	for _, m := range byMeter {
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT quantity FROM usage_counter WHERE tenant_id = $1 AND meter = $2
			AND period = $3 AND period_start = $4), 0)`, tenantID, m.Meter, m.Period, m.PeriodStart).Scan(&m.Used); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Meter < out[j].Meter })
	return out, nil
}

// AppEntitlements is what an app's SDK caches for a tenant: features, limits and meters (its own only).
type AppEntitlements struct {
	TenantID uuid.UUID       `json:"tenant_id"`
	Plan     *PlanRef        `json:"plan"`
	Features map[string]bool `json:"features"`
	Meters   []MeterUsage    `json:"meters"`
	Version  int64           `json:"version"` // the tenant's version: it changes when the plan or overrides do
}

// AppEntitlementsFor returns the tenant's entitlements as one app sees them.
func (s *Store) AppEntitlementsFor(ctx context.Context, app App, tenantID uuid.UUID) (AppEntitlements, error) {
	out := AppEntitlements{TenantID: tenantID, Features: map[string]bool{}, Meters: []MeterUsage{}}
	err := s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		if err := tenantUsesApp(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		plan, over, ref, _, err := tenantLimits(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		lim := plan.merge(over)
		out.Plan = ref
		for k, v := range lim.Features {
			out.Features[k] = v
		}
		ms, err := meterUsage(ctx, tx, tenantID, lim, time.Now())
		if err != nil {
			return err
		}
		for _, m := range ms {
			if strings.HasPrefix(m.Meter, app.Slug+".") {
				out.Meters = append(out.Meters, m)
			}
		}
		return tx.QueryRow(ctx, `SELECT version FROM tenant WHERE id = $1`, tenantID).Scan(&out.Version)
	})
	return out, err
}

// --- billing ---------------------------------------------------------------------------------------------------------

// BillingCustomer links a tenant to its customer in the billing system.
type BillingCustomer struct {
	TenantID       uuid.UUID `json:"tenant_id"`
	Provider       string    `json:"provider"`
	CustomerID     string    `json:"customer_id"`
	SubscriptionID *string   `json:"subscription_id"`
	Version        int64     `json:"version"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// SetBillingCustomer links (or relinks) a tenant to a billing customer (operators).
func (s *Store) SetBillingCustomer(ctx context.Context, sc Scope, tenantID uuid.UUID, provider, customerID, subscriptionID string) (BillingCustomer, error) {
	switch provider {
	case "stripe", "lago", "openmeter":
	default:
		return BillingCustomer{}, invalid("provider must be stripe, lago or openmeter")
	}
	if customerID = strings.TrimSpace(customerID); customerID == "" || len(customerID) > 255 {
		return BillingCustomer{}, invalid("customer_id is required")
	}
	var out BillingCustomer
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO billing_customer (tenant_id, provider, customer_id, subscription_id, version)
			VALUES ($1, $2, $3, nullif($4, ''), $5) ON CONFLICT (tenant_id) DO UPDATE SET provider = EXCLUDED.provider,
			customer_id = EXCLUDED.customer_id, subscription_id = EXCLUDED.subscription_id, version = EXCLUDED.version,
			updated_at = now() RETURNING tenant_id, provider, customer_id, subscription_id, version, updated_at`,
			tenantID, provider, customerID, subscriptionID, v).Scan(&out.TenantID, &out.Provider, &out.CustomerID,
			&out.SubscriptionID, &out.Version, &out.UpdatedAt)
		if err != nil {
			return mapErr(err)
		}
		return audit(ctx, tx, tenantID, "billing.customer_linked", "tenants/"+tenantID.String()+"/billing", out)
	})
	return out, err
}

// GetBillingCustomer returns the tenant's billing link (ErrNotFound when none).
func (s *Store) GetBillingCustomer(ctx context.Context, sc Scope, tenantID uuid.UUID) (BillingCustomer, error) {
	var out BillingCustomer
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT tenant_id, provider, customer_id, subscription_id, version, updated_at
			FROM billing_customer WHERE tenant_id = $1`, tenantID).Scan(&out.TenantID, &out.Provider, &out.CustomerID,
			&out.SubscriptionID, &out.Version, &out.UpdatedAt))
	})
	return out, err
}

// BillableUsage is one usage event ready for a billing provider.
type BillableUsage struct {
	Seq            int64
	EventID        string // unique per installation: <tenant>:<app>:<event id>
	TenantID       uuid.UUID
	CustomerID     string
	SubscriptionID string
	Meter          string
	Quantity       int64
	Time           time.Time

	// Handed: it was handed to this provider in an earlier round, and what became of it was not learned.
	Handed bool
	// Doubt, when it is not empty, says why it must not be sent although it may not have been counted: a provider could
	// count it a second time.
	Doubt string
	// Elsewhere: another provider was handed it, and may have counted it.
	Elsewhere bool
	// EarlierID: a maturad from before migration 0116 may have sent it, with that version's form of a long id.
	EarlierID bool
}

// usageResendWindow is how long after usage was first handed to a provider it may be sent again to find out whether it
// was counted: Stripe remembers an identifier for 24 hours at least, and the other providers for longer.
const usageResendWindow = 23 * time.Hour

const usageSequencerLock = 7351018

// sequenceUsage gives committed usage its export position (export_seq), in the order the sequencer sees it. The
// insert-time seq follows insert order, not commit order, so a cursor over it would pass a row whose transaction
// commits late. Only one sequencer runs at a time (advisory lock); a caller that finds it busy leaves the work to it.
// It says whether everything committed when it began has its position now.
func (s *Store) sequenceUsage(ctx context.Context) (all bool, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, usageSequencerLock).Scan(&got); err != nil || !got {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT seq FROM usage_event WHERE export_seq IS NULL ORDER BY seq LIMIT $1 FOR UPDATE`,
			usageSequenceBatch)
		if err != nil {
			return err
		}
		seqs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		if all = len(seqs) < usageSequenceBatch; len(seqs) == 0 {
			return nil
		}
		var last int64
		// only the lock holder draws from usage_export_seq, so these values are consecutive
		if err := tx.QueryRow(ctx, `SELECT max(nextval('usage_export_seq')) FROM generate_series(1, $1)`, len(seqs)).
			Scan(&last); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE usage_event u SET export_seq = $2::bigint - $3::bigint + x.rn
			FROM (SELECT seq, row_number() OVER (ORDER BY seq) AS rn FROM unnest($1::bigint[]) AS seq) x
			WHERE u.seq = x.seq`, seqs, last, len(seqs))
		return err
	})
	return all && err == nil, err
}

const usageSequenceBatch = 5000

// earlierExportBatch is how many events past its cursor a maturad from before migration 0116 had in flight.
const earlierExportBatch = 500

// ExportStart says that usage began to be exported to a provider, and what was reported before that and no provider is
// known to have had: it is billed by nobody unless an operator rewinds the export.
type ExportStart struct {
	Unbilled int64 // events, counted up to BillingPendingMax
	Since    time.Time
}

// StartBillingExport makes the export to a provider ready; call it before PendingUsage. The first time, the export
// starts after everything reported so far, which another provider may have billed: only then is the answer not nil.
func (s *Store) StartBillingExport(ctx context.Context, provider string) (*ExportStart, error) {
	ctx = LongWork(ctx)
	var known bool
	if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		// a cursor that this version did not leave where it is was moved by one that does not mark what it sends. That
		// one may also have sent the events that follow, and stopped before it could say so.
		if _, err := tx.Exec(ctx, `UPDATE billing_export b SET marked_through = b.cursor,
			earlier_through = greatest(b.earlier_through, b.cursor, (SELECT max(export_seq) FROM (SELECT export_seq
				FROM usage_event WHERE export_seq > b.cursor ORDER BY export_seq LIMIT $1) next))
			WHERE b.marked_through IS DISTINCT FROM b.cursor`, earlierExportBatch); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM billing_export WHERE provider = $1)`, provider).Scan(&known)
	}); err != nil || known {
		return nil, err
	}
	for all := false; !all; {
		var err error
		if all, err = s.sequenceUsage(ctx); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var out ExportStart
	var since *time.Time
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*), min(occurred_at) FROM (SELECT occurred_at FROM usage_event
			WHERE export_seq > (SELECT coalesce(max(cursor), 0) FROM billing_export) ORDER BY export_seq LIMIT $1) u`,
			BillingPendingMax).Scan(&out.Unbilled, &since); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO billing_export (provider, cursor, marked_through)
			SELECT $1, head, head FROM (SELECT coalesce(max(export_seq), 0) AS head FROM usage_event) u
			ON CONFLICT DO NOTHING`, provider)
		return err
	})
	if since != nil {
		out.Since = *since
	}
	return &out, err
}

// unlinkedWindow is how many export positions one statement looks through for usage of a tenant that is linked.
const unlinkedWindow = 100000

// skipUnlinked moves the provider's cursor over the usage that follows it and is of tenants not linked to it, up to the
// first event of one that is, however many there are.
func (s *Store) skipUnlinked(ctx context.Context, provider string) error {
	for more := true; more; {
		if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
			var cursor, head int64
			if err := tx.QueryRow(ctx, `SELECT cursor, (SELECT coalesce(max(export_seq), 0) FROM usage_event)
				FROM billing_export WHERE provider = $1`, provider).Scan(&cursor, &head); err != nil {
				return mapErr(err)
			}
			end := min(head, cursor+unlinkedWindow)
			var next *int64
			if err := tx.QueryRow(ctx, `SELECT (SELECT u.export_seq FROM usage_event u
				WHERE u.export_seq > $2 AND u.export_seq <= $3 AND (u.billed_to = $1
					OR EXISTS (SELECT 1 FROM billing_customer b WHERE b.tenant_id = u.tenant_id AND b.provider = $1))
				ORDER BY u.export_seq LIMIT 1)`, provider, cursor, end).Scan(&next); err != nil {
				return err
			}
			if next != nil {
				end = *next - 1
			}
			more = next == nil && end < head
			if end <= cursor {
				return nil
			}
			_, err := tx.Exec(ctx, `UPDATE billing_export SET cursor = $2, marked_through = $2, updated_at = now(),
				skipped = skipped + (SELECT count(*) FROM usage_event WHERE export_seq > $3 AND export_seq <= $2)
				WHERE provider = $1 AND ($4 OR EXISTS (SELECT 1 FROM usage_event WHERE export_seq > $3 AND export_seq <= $2))`,
				provider, end, cursor, next == nil)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// PendingUsage returns usage after the provider's export cursor (at most limit events), with the billing customer
// of each tenant linked to that provider; events of tenants not linked are counted as skipped. What it returns to be
// sent (not Doubt, not Elsewhere, with a customer) is marked as handed to the provider in the same transaction, so
// that no other provider is sent it whatever happens next. UsageExported takes the mark off what did not get there.
func (s *Store) PendingUsage(ctx context.Context, provider string, limit int) (items []BillableUsage, cursor int64, err error) {
	if _, err := s.sequenceUsage(ctx); err != nil {
		return nil, 0, err
	}
	if err := s.skipUnlinked(LongWork(ctx), provider); err != nil {
		return nil, 0, err
	}
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var earlier, others int64 // up to where unmarked usage may have been sent: to this provider, to another one
		if err := tx.QueryRow(ctx, `SELECT cursor, earlier_through,
			(SELECT coalesce(max(earlier_through), 0) FROM billing_export WHERE provider <> $1)
			FROM billing_export WHERE provider = $1`, provider).Scan(&cursor, &earlier, &others); err != nil {
			return mapErr(err)
		}
		rows, err := tx.Query(ctx, `SELECT u.export_seq, u.tenant_id::text || ':' || u.app_id::text || ':' || u.event_id, u.tenant_id,
			coalesce(b.customer_id, ''), coalesce(b.subscription_id, ''), u.meter, u.quantity, u.occurred_at,
			coalesce(u.billed_to = $1, false),
			CASE WHEN u.billed_to IS DISTINCT FROM $1 THEN ''
				WHEN b.tenant_id IS NULL THEN 'its organisation is no longer linked'
				WHEN b.updated_at > u.billed_at THEN 'its organisation was linked anew since'
				WHEN u.billed_at < now() - $4 * interval '1 second' THEN 'the provider may have forgotten its id since'
				ELSE '' END,
			coalesce(u.billed_to <> $1, u.export_seq <= $5), u.export_seq <= $6
			FROM usage_event u LEFT JOIN billing_customer b ON b.tenant_id = u.tenant_id AND b.provider = $1
			WHERE u.export_seq > $2 ORDER BY u.export_seq LIMIT $3`,
			provider, cursor, limit, int64(usageResendWindow.Seconds()), others, earlier)
		if err != nil {
			return err
		}
		if items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (BillableUsage, error) {
			var b BillableUsage
			return b, r.Scan(&b.Seq, &b.EventID, &b.TenantID, &b.CustomerID, &b.SubscriptionID, &b.Meter, &b.Quantity, &b.Time,
				&b.Handed, &b.Doubt, &b.Elsewhere, &b.EarlierID)
		}); err != nil {
			return err
		}
		var handed []int64
		for _, it := range items {
			if !it.Handed && !it.Elsewhere && it.CustomerID != "" {
				handed = append(handed, it.Seq)
			}
		}
		if len(handed) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE usage_event SET billed_to = $1, billed_at = now() WHERE export_seq = ANY($2)`,
			provider, handed)
		return err
	})
	return items, cursor, err
}

// RejectedUsage is a usage event the billing provider refused for good.
type RejectedUsage struct {
	Seq    int64 // BillableUsage.Seq
	Status int   // the provider's HTTP status; 0 when it was not sent (BillableUsage.Doubt)
	Error  string
	// Counted: the provider may have counted it all the same, so it stays marked as handed over and only an operator
	// who names it has it sent again.
	Counted bool
}

// UsageExported moves the provider's cursor past what was sent (exported), skipped (no customer) and rejected; the
// rejected events are kept as dead letters in the same transaction. unsent are the events (BillableUsage.Seq) after the
// cursor that the provider has certainly not counted: they are no longer marked as handed to it.
func (s *Store) UsageExported(ctx context.Context, provider string, cursor int64, exported, skipped int,
	rejected []RejectedUsage, unsent []int64, sendErr error) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		free := slices.Clone(unsent)
		for _, r := range rejected {
			if !r.Counted {
				free = append(free, r.Seq)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO billing_dead_letter (provider, tenant_id, app_id, event_id, status, error)
				SELECT $1, tenant_id, app_id, event_id, $3, $4 FROM usage_event WHERE export_seq = $2
				ON CONFLICT (provider, tenant_id, app_id, event_id)
				DO UPDATE SET status = EXCLUDED.status, error = EXCLUDED.error, failed_at = now()`,
				provider, r.Seq, r.Status, storable(r.Error, 1000)); err != nil {
				return err
			}
		}
		if len(free) > 0 {
			if _, err := tx.Exec(ctx, `UPDATE usage_event SET billed_to = NULL, billed_at = NULL
				WHERE export_seq = ANY($1) AND billed_to = $2`, free, provider); err != nil {
				return err
			}
		}
		var msg *string
		if sendErr != nil {
			m := storable(sendErr.Error(), 1000)
			msg = &m
		}
		_, err := tx.Exec(ctx, `UPDATE billing_export SET cursor = greatest(cursor, $2),
			marked_through = greatest(cursor, $2), exported = exported + $3,
			skipped = skipped + $4, last_error = $5, last_run_at = now(), updated_at = now() WHERE provider = $1`,
			provider, cursor, exported, skipped, msg)
		return err
	})
}

// BillingExportStatus is the export state of one provider.
type BillingExportStatus struct {
	Provider  string     `json:"provider"`
	Cursor    int64      `json:"cursor"`
	Exported  int64      `json:"exported"`
	Skipped   int64      `json:"skipped"`
	Pending   int64      `json:"pending"`
	LastError *string    `json:"last_error"`
	LastRunAt *time.Time `json:"last_run_at"`
}

// BillingExports lists the export state per provider (operators).
func (s *Store) BillingExports(ctx context.Context) ([]BillingExportStatus, error) {
	var out []BillingExportStatus
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT provider, cursor, exported, skipped,
			(SELECT count(*) FROM usage_event WHERE export_seq IS NULL OR export_seq > b.cursor), last_error, last_run_at FROM billing_export b ORDER BY provider`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (BillingExportStatus, error) {
			var b BillingExportStatus
			return b, r.Scan(&b.Provider, &b.Cursor, &b.Exported, &b.Skipped, &b.Pending, &b.LastError, &b.LastRunAt)
		})
		return err
	})
	if out == nil {
		out = []BillingExportStatus{}
	}
	return out, err
}

// DeadLetter is usage set aside because the billing provider refused it.
type DeadLetter struct {
	ID       int64     `json:"id"`
	Provider string    `json:"provider"`
	TenantID uuid.UUID `json:"tenant_id"`
	App      string    `json:"app"`
	EventID  string    `json:"event_id"` // the app's id of the usage event
	Meter    string    `json:"meter"`
	Quantity int64     `json:"quantity"`
	Time     time.Time `json:"time"`
	Status   int       `json:"status"` // the provider's HTTP status; 0 when it was not sent again, for doubt
	Error    string    `json:"error"`
	FailedAt time.Time `json:"failed_at"`
	// MayBeCounted: the provider may have counted it. Replaying all leaves it out; look it up there first.
	MayBeCounted bool `json:"may_be_counted"`
}

// DeadLetters lists dead letters with an id over after, oldest first (operators).
func (s *Store) DeadLetters(ctx context.Context, after int64, limit int) ([]DeadLetter, error) {
	var out []DeadLetter
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT d.id, d.provider, d.tenant_id, a.slug, d.event_id, u.meter, u.quantity,
			u.occurred_at, d.status, d.error, d.failed_at, u.billed_to IS NOT NULL FROM billing_dead_letter d
			JOIN usage_event u ON (u.tenant_id, u.app_id, u.event_id) = (d.tenant_id, d.app_id, d.event_id)
			JOIN app a ON a.id = d.app_id WHERE d.id > $1 ORDER BY d.id LIMIT $2`, after, rowLimit(limit))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DeadLetter, error) {
			var d DeadLetter
			return d, r.Scan(&d.ID, &d.Provider, &d.TenantID, &d.App, &d.EventID, &d.Meter, &d.Quantity, &d.Time,
				&d.Status, &d.Error, &d.FailedAt, &d.MayBeCounted)
		})
		return err
	})
	return out, err
}

// ReplayDeadLetters puts the usage of one dead letter (id), or of all of them (id 0), back in the export queue: it
// gets a new export position, so the exporter sends it again with the tenant's current billing link. All leaves out
// those the provider may have counted (DeadLetter.MayBeCounted). It returns how many were queued; a given id that does
// not exist is ErrNotFound.
func (s *Store) ReplayDeadLetters(ctx context.Context, sc Scope, id int64) (int64, error) {
	var n int64
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `WITH d AS (DELETE FROM billing_dead_letter l WHERE id = $1 OR $1 = 0 AND EXISTS (
					SELECT 1 FROM usage_event v WHERE v.billed_to IS NULL
						AND (v.tenant_id, v.app_id, v.event_id) = (l.tenant_id, l.app_id, l.event_id))
				RETURNING tenant_id, app_id, event_id)
			UPDATE usage_event u SET export_seq = NULL, billed_to = NULL, billed_at = NULL FROM d
			WHERE (u.tenant_id, u.app_id, u.event_id) = (d.tenant_id, d.app_id, d.event_id)`, id)
		if err != nil {
			return err
		}
		if n = tag.RowsAffected(); n == 0 {
			if id != 0 {
				return ErrNotFound
			}
			return nil
		}
		return audit(ctx, tx, uuid.Nil, "billing.usage_replayed", "billing/dead-letters",
			map[string]any{"dead_letter": id, "events": n})
	})
	return n, err
}

// rewindBatch is how many events one rewind queues at most.
var rewindBatch = 50000

// Rewound is what a rewind did.
type Rewound struct {
	Queued int64 `json:"queued"` // events that will be sent
	More   bool  `json:"more"`   // there are more: ask again
	// Unknown is how many events from that time on stay out because a maturad from before migration 0116 exported usage
	// then and did not mark which (counted up to BillingPendingMax).
	Unknown int64 `json:"unknown"`
}

// RewindBillingExport queues usage that occurred from a time on and that the export to the provider in use passed over:
// reported before the export began, or before its tenant was linked. Usage that was handed to a provider, this one or
// another, is never queued, nor is what waits in a dead letter. Events get a new export position, as a replay's do; the
// cursor does not go back, so a maturad that does not know the marks sends nothing twice either.
func (s *Store) RewindBillingExport(ctx context.Context, sc Scope, provider string, from time.Time) (Rewound, error) {
	var out Rewound
	if from.IsZero() || from.After(time.Now()) {
		return out, invalid("from must be a time in the past, e.g. 2026-12-01T00:00:00Z")
	}
	const eligible = `FROM usage_event v JOIN billing_customer b ON b.tenant_id = v.tenant_id AND b.provider = $1
		WHERE v.occurred_at >= $2 AND v.billed_to IS NULL
			AND v.export_seq <= (SELECT cursor FROM billing_export WHERE provider = $1)
			AND NOT EXISTS (SELECT 1 FROM billing_dead_letter d
				WHERE (d.tenant_id, d.app_id, d.event_id) = (v.tenant_id, v.app_id, v.event_id))
			AND v.export_seq `
	const earlier = `(SELECT max(earlier_through) FROM billing_export)`
	err := s.tx(LongWork(ctx), sc, func(tx pgx.Tx) error {
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM billing_export WHERE provider = $1)`, provider).
			Scan(&known); err != nil {
			return err
		}
		if !known {
			return ErrNotFound
		}
		if provider != s.billingProvider {
			return invalid("usage is not exported to %s now", provider)
		}
		tag, err := tx.Exec(ctx, `UPDATE usage_event u SET export_seq = NULL WHERE (u.tenant_id, u.app_id, u.event_id) IN (
			SELECT v.tenant_id, v.app_id, v.event_id `+eligible+`> `+earlier+` ORDER BY v.occurred_at LIMIT $3)`,
			provider, from, rewindBatch)
		if err != nil {
			return err
		}
		out.Queued = tag.RowsAffected()
		out.More = out.Queued == int64(rewindBatch)
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 `+eligible+`<= `+earlier+` LIMIT $3) x`,
			provider, from, BillingPendingMax).Scan(&out.Unknown); err != nil {
			return err
		}
		return audit(ctx, tx, uuid.Nil, "billing.export_rewound", "billing/exports/"+provider,
			map[string]any{"provider": provider, "from": from.UTC(), "events": out.Queued, "unknown": out.Unknown})
	})
	return out, err
}

// MinUsageRetention is the shortest usage retention (MATURA_USAGE_RETENTION): usage may arrive this late, and an
// event id must stay known for as long as a retry of it can come.
const MinUsageRetention = usageWindow

// usagePruneBatch is how many usage events one statement deletes at most.
const usagePruneBatch = 10000

// PruneUsage deletes usage events that occurred more than retention ago, oldest first, in batches. With a billing
// provider (its name; empty: none) only events already exported to it go; events in a dead letter stay until the
// letter is replayed or dropped. Day counters older than the retention go too; month and total counters stay. After
// the retention an event id may be used again. It returns how many events it deleted.
func (s *Store) PruneUsage(ctx context.Context, retention time.Duration, provider string) (int64, error) {
	if retention < MinUsageRetention {
		return 0, invalid("usage is kept at least %d days", int(MinUsageRetention/(24*time.Hour)))
	}
	secs := retention.Seconds()
	var total int64
	for ctx.Err() == nil {
		var n int64
		err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM usage_event u WHERE (u.tenant_id, u.app_id, u.event_id) IN (
				SELECT v.tenant_id, v.app_id, v.event_id FROM usage_event v
				WHERE v.occurred_at < now() - make_interval(secs => $1)
					AND ($2 = '' OR v.export_seq <= coalesce((SELECT cursor FROM billing_export WHERE provider = $2), 0))
					AND NOT EXISTS (SELECT 1 FROM billing_dead_letter d
						WHERE (d.tenant_id, d.app_id, d.event_id) = (v.tenant_id, v.app_id, v.event_id))
				ORDER BY v.occurred_at LIMIT $3)`, secs, provider, usagePruneBatch)
			n = tag.RowsAffected()
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < usagePruneBatch {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return total, err
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM usage_counter WHERE period = 'day'
			AND period_start < now() - make_interval(secs => $1)`, secs)
		return err
	})
	return total, err
}

// ErrQuotaExceeded is a refused quota consume (the API answers 200 with allowed false; this is for SDK helpers).
var ErrQuotaExceeded = errors.New("quota exceeded")
