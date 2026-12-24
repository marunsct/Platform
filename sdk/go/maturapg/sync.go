// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
)

const (
	// pruneEvery is how often Sync and TenantSync prune matura_inbox at most.
	pruneEvery = time.Hour
	// pruneBatches is the most batches one pruning deletes: the next one goes on.
	pruneBatches = 10
)

// pruning says when matura_inbox was last pruned. The zero value is ready.
type pruning struct {
	mu   sync.Mutex
	last time.Time
	now  func() time.Time // tests only
}

// due says whether it is time to prune, and counts this as the time when it is.
func (p *pruning) due() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.now != nil {
		now = p.now()
	}
	if !p.last.IsZero() && now.Sub(p.last) < pruneEvery {
		return false
	}
	p.last = now
	return true
}

// prune forgets old event ids, batch by batch, each in a transaction of its own made by transaction.
func prune(ctx context.Context, c *Contract, transaction func(func(pgx.Tx) error) error) error {
	for range pruneBatches {
		var n int64
		if err := transaction(func(tx pgx.Tx) (err error) {
			n, err = c.PruneInbox(ctx, tx, 0)
			return err
		}); err != nil || n < pruneBatch {
			return err
		}
	}
	return nil
}

// Sync keeps the contract tables current from the change feed: Bootstrap once, then CatchUp at start-up and hourly.
// Each page is applied and its cursor stored in one transaction, so a crash repeats at most one page. DB connects as
// a role that may write every tenant's rows (the owner role in shared mode).
//
// One tenant holds nobody back: when an event of a tenant cannot be applied (its hook fails, say), that tenant's events
// wait, in order, and the others go on. Its place in the feed is kept in matura_sync_cursor, under "blocked:<tenant>",
// and the next catch-up starts with it. An event that lacks what the contract needs is skipped.
type Sync struct {
	Client   *matura.Client
	App      string // the app's slug (its client id), as in /v1/apps/{app}/changes
	Contract *Contract
	DB       TxBeginner
	Stream   string // matura_sync_cursor.stream (default "changes")
	Limit    int    // page size of the feed (default 500)
	// SnapshotLimit is the page size of a snapshot (default matura.DefaultSnapshotPage).
	SnapshotLimit int
	// Revocations, when set, get each matura.revocation.created event the feed carries.
	Revocations *matura.Revocations

	pruned pruning
}

func (s *Sync) applyAll(ctx context.Context, events []*matura.Event) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error { return s.apply(ctx, tx, events) })
}

func (s *Sync) apply(ctx context.Context, tx pgx.Tx, events []*matura.Event) error {
	for _, e := range events {
		if s.Revocations != nil {
			s.Revocations.Apply(e)
		}
		if _, err := s.Contract.Apply(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}

// Bootstrap snapshots every tenant that has the app, a page at a time, each page applied in a transaction of its own;
// gives the tenants that left the events they missed (Contract.ApplyLeft); repairs what a snapshot cannot carry as
// rows, deleted roles and purged tenants (Contract.Reconcile); and then stores the cursor of the index's first page.
func (s *Sync) Bootstrap(ctx context.Context) (string, error) {
	var index *matura.SnapshotIndex
	err := s.Client.SnapshotPages(ctx, s.App, "", s.SnapshotLimit, func(p *matura.Snapshot) error {
		if index == nil {
			index = &matura.SnapshotIndex{Cursor: p.Cursor, AsOfVersion: p.AsOfVersion, Roles: p.Roles}
		} else {
			p.Roles = nil // every page carries them: the first page's are applied
		}
		index.Tenants = append(index.Tenants, p.Tenants...)
		index.TenantsLeft = append(index.TenantsLeft, p.TenantsLeft...)
		return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			if err := s.apply(ctx, tx, matura.SnapshotEvents(p)); err != nil {
				return err
			}
			return s.Contract.ApplyLeft(ctx, tx, s.App, p.TenantsLeft)
		})
	})
	if err != nil {
		return "", err
	}
	for _, tid := range index.Tenants {
		err := s.Client.SnapshotPages(ctx, s.App, tid, s.SnapshotLimit, func(p *matura.Snapshot) error {
			p.Roles = nil // the index's are applied
			return s.applyAll(ctx, matura.SnapshotEvents(p))
		})
		var api *matura.APIError
		if errors.As(err, &api) && api.Status == http.StatusNotFound {
			continue // gone since the index was read: the feed says so
		}
		if err != nil {
			return "", err
		}
	}
	cursor := string(index.Cursor)
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := s.Contract.Reconcile(ctx, tx, index, listedIn(index)); err != nil {
			return err
		}
		// every tenant is as the snapshot has it: none waits for an event any more
		if _, err := tx.Exec(ctx, `DELETE FROM matura_sync_cursor WHERE starts_with(stream, $1)`,
			s.blockedStream("")); err != nil {
			return err
		}
		return s.Contract.SaveCursor(ctx, tx, cursor, s.Stream)
	})
	return cursor, err
}

// FeedReport is what one catch-up did.
type FeedReport struct {
	Applied int               // events that were new
	Skipped map[string]string // event id: why it is invalid; it is not tried again
	Blocked map[string]string // tenant: why its events wait; the next catch-up tries again
}

// OK reports whether every event read was applied.
func (r *FeedReport) OK() bool { return len(r.Skipped) == 0 && len(r.Blocked) == 0 }

func newFeedReport() *FeedReport {
	return &FeedReport{Skipped: map[string]string{}, Blocked: map[string]string{}}
}

func (r *FeedReport) add(o *FeedReport) {
	r.Applied += o.Applied
	maps.Copy(r.Skipped, o.Skipped)
	maps.Copy(r.Blocked, o.Blocked)
}

// blockedStream is where a blocked tenant's place in the feed is kept; with no tenant, what all of them start with.
func (s *Sync) blockedStream(tenant string) string {
	if stream := streamOr(s.Stream); stream != "changes" {
		return stream + ":blocked:" + tenant
	}
	return "blocked:" + tenant
}

// blockedTenants returns the tenants whose events wait, with the cursor each goes on from.
func (s *Sync) blockedTenants(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	prefix := s.blockedStream("")
	rows, err := tx.Query(ctx, `SELECT stream, cursor FROM matura_sync_cursor WHERE starts_with(stream, $1)`, prefix)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var stream, cursor string
	_, err = pgx.ForEachRow(rows, []any{&stream, &cursor}, func() error {
		out[strings.TrimPrefix(stream, prefix)] = cursor
		return nil
	})
	return out, err
}

// applyOne applies one event in a savepoint. An invalid event is noted as skipped; the failure of a tenant's event is
// noted as blocking that tenant; the error returned is one that stops the feed.
func (s *Sync) applyOne(ctx context.Context, tx pgx.Tx, e *matura.Event, report *FeedReport) error {
	if _, err := tx.Exec(ctx, `SAVEPOINT matura_event`); err != nil {
		return err
	}
	ok, err := s.Contract.Apply(ctx, tx, e)
	if err == nil {
		_, err = tx.Exec(ctx, `RELEASE SAVEPOINT matura_event`)
	}
	if err == nil {
		if ok {
			report.Applied++
		}
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	if _, lost := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT matura_event`); lost != nil {
		return err // the connection is gone: nobody's event is at fault
	}
	switch tenant := strings.ToLower(e.TenantID); {
	case errors.Is(err, matura.ErrInvalidEvent):
		report.Skipped[e.ID] = err.Error()
	case tenant != "":
		report.Blocked[tenant] = err.Error()
	default:
		return fmt.Errorf("matura: apply event %s: %w", e.ID, err)
	}
	return nil
}

// resume gives a blocked tenant the events it waits for, up to the cursor the others are at or the end of the feed.
func (s *Sync) resume(ctx context.Context, tenant, cursor, others string, maxPages int, report *FeedReport) error {
	stream := s.blockedStream(tenant)
	for range maxPages {
		page, err := s.Client.Changes(ctx, s.App, cursor, s.Limit)
		if err != nil {
			return err
		}
		done := !page.HasMore || page.NextCursor == others
		part := newFeedReport()
		err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			for _, e := range page.Items {
				if e == nil || !strings.EqualFold(e.TenantID, tenant) {
					continue
				}
				if err := s.applyOne(ctx, tx, e, part); err != nil {
					return err
				}
				if len(part.Blocked) > 0 {
					return nil // it stays at the start of this page
				}
			}
			if done { // unless another process moved it meanwhile
				_, err := tx.Exec(ctx, `DELETE FROM matura_sync_cursor WHERE stream = $1 AND cursor = $2`, stream, cursor)
				return err
			}
			return s.Contract.SaveCursor(ctx, tx, page.NextCursor, stream)
		})
		if err != nil {
			return err
		}
		report.add(part)
		if done || len(part.Blocked) > 0 {
			return nil
		}
		cursor = page.NextCursor
	}
	report.Blocked[tenant] = "it has not caught up yet"
	return nil
}

// CatchUp is CatchUpReport for callers that only count the new events: it logs the events skipped and the tenants
// blocked.
func (s *Sync) CatchUp(ctx context.Context, maxPages int) (int, error) {
	report, err := s.CatchUpReport(ctx, maxPages)
	for id, why := range report.Skipped {
		slog.Default().Warn("matura: skipped an invalid event", "event", id, "err", why)
	}
	for tenant, why := range report.Blocked {
		slog.Default().Error("matura: the events of a tenant wait for the next catch-up", "tenant", tenant, "err", why)
	}
	return report.Applied, err
}

// CatchUpReport applies every change after the stored cursor (bootstrapping first when there is none, or when it
// expired), after those that blocked tenants wait for, and says what it did; the report is never nil. The error is one
// that concerns every tenant: maturad or the database cannot be reached, or an event of no tenant cannot be applied.
// maxPages 0 means 1000. At most once an hour it then prunes matura_inbox (Contract.PruneInbox); a failure of that is
// logged and not returned.
func (s *Sync) CatchUpReport(ctx context.Context, maxPages int) (*FeedReport, error) {
	report := newFeedReport()
	if maxPages <= 0 {
		maxPages = 1000
	}
	var cursor string
	var blocked map[string]string
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) (err error) {
		if cursor, err = s.Contract.Cursor(ctx, tx, s.Stream); err != nil {
			return err
		}
		blocked, err = s.blockedTenants(ctx, tx)
		return err
	})
	if err != nil {
		return report, err
	}
	if cursor == "" {
		if cursor, err = s.Bootstrap(ctx); err != nil {
			return report, err
		}
		blocked = nil
	}
	for _, tenant := range slices.Sorted(maps.Keys(blocked)) {
		err := s.resume(ctx, tenant, blocked[tenant], cursor, maxPages, report)
		if errors.Is(err, matura.ErrCursorExpired) { // the feed no longer has what it waits for
			fresh, failed := s.Bootstrap(ctx)
			if failed == nil {
				cursor = fresh
				clear(report.Blocked)
				break
			}
			if ctx.Err() != nil {
				return report, failed
			}
			report.Blocked[tenant] = failed.Error()
			err = nil
		}
		if err != nil {
			return report, err
		}
	}
	for range maxPages {
		page, err := s.Client.Changes(ctx, s.App, cursor, s.Limit)
		if errors.Is(err, matura.ErrCursorExpired) {
			if cursor, err = s.Bootstrap(ctx); err != nil {
				return report, err
			}
			clear(report.Blocked)
			continue
		}
		if err != nil {
			return report, err
		}
		part := newFeedReport()
		err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			for _, e := range page.Items {
				if e == nil {
					continue
				}
				if s.Revocations != nil {
					s.Revocations.Apply(e)
				}
				tenant := strings.ToLower(e.TenantID)
				if report.Blocked[tenant] != "" || part.Blocked[tenant] != "" {
					continue
				}
				if err := s.applyOne(ctx, tx, e, part); err != nil {
					return err
				}
				if part.Blocked[tenant] == "" {
					continue
				}
				// from this page on; where another process already has it waiting since earlier, from there
				if _, err := tx.Exec(ctx, `INSERT INTO matura_sync_cursor (stream, cursor, synced_at)
					VALUES ($1, $2, now()) ON CONFLICT (stream) DO NOTHING`, s.blockedStream(tenant), cursor); err != nil {
					return err
				}
			}
			return s.Contract.SaveCursor(ctx, tx, page.NextCursor, s.Stream)
		})
		if err != nil {
			return report, err
		}
		report.add(part)
		cursor = page.NextCursor
		if !page.HasMore {
			break
		}
	}
	if s.pruned.due() {
		if err := prune(ctx, s.Contract, func(fn func(pgx.Tx) error) error { return pgx.BeginFunc(ctx, s.DB, fn) }); err != nil {
			slog.Default().Warn("matura: pruning matura_inbox failed", "err", err)
		}
	}
	return report, nil
}
