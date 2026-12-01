// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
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
		return s.Contract.SaveCursor(ctx, tx, cursor, s.Stream)
	})
	return cursor, err
}

// CatchUp applies every change after the stored cursor (bootstrapping first when there is none, or when it expired)
// and returns how many events were new. maxPages 0 means 1000. At most once an hour it then prunes matura_inbox
// (Contract.PruneInbox); a failure of that is logged and not returned.
func (s *Sync) CatchUp(ctx context.Context, maxPages int) (int, error) {
	if maxPages <= 0 {
		maxPages = 1000
	}
	var cursor string
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) (err error) {
		cursor, err = s.Contract.Cursor(ctx, tx, s.Stream)
		return err
	})
	if err != nil {
		return 0, err
	}
	if cursor == "" {
		if cursor, err = s.Bootstrap(ctx); err != nil {
			return 0, err
		}
	}
	applied := 0
	for range maxPages {
		page, err := s.Client.Changes(ctx, s.App, cursor, s.Limit)
		if errors.Is(err, matura.ErrCursorExpired) {
			if cursor, err = s.Bootstrap(ctx); err != nil {
				return applied, err
			}
			continue
		}
		if err != nil {
			return applied, err
		}
		n := 0
		err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			for _, e := range page.Items {
				if e == nil {
					continue
				}
				if s.Revocations != nil {
					s.Revocations.Apply(e)
				}
				ok, err := s.Contract.Apply(ctx, tx, e)
				if err != nil {
					return err
				}
				if ok {
					n++
				}
			}
			return s.Contract.SaveCursor(ctx, tx, page.NextCursor, s.Stream)
		})
		if err != nil {
			return applied, err
		}
		applied += n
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
	return applied, nil
}
