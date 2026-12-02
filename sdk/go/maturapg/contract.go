// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	matura "github.com/marunsct/Platform/sdk/go"
)

// Executor runs SQL: a pgx.Tx, *pgx.Conn, *pgxpool.Pool or *pgxpool.Conn. Run Apply inside a transaction so the inbox
// row, the upserts and the hooks commit together.
type Executor interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Hook runs after an event is applied, in the same transaction; an error rolls the transaction back.
type Hook func(ctx context.Context, db Executor, e *matura.Event) error

// Contract applies Matura changes to the contract tables (PostgreSQL) with the version rule, and runs the app's hooks.
//
// Every change, from a webhook, the change feed, a snapshot or a token, goes through Apply, which keeps a row only
// when its version is newer than the stored one. Order and duplicates therefore do not matter.
type Contract struct {
	mu    sync.RWMutex
	hooks map[string][]Hook
}

// NewContract returns a contract with no hooks.
func NewContract() *Contract {
	return &Contract{hooks: map[string][]Hook{}}
}

// On registers a hook for an object ("membership"), an exact event type ("matura.placement.provisioned") or every
// event ("*").
func (c *Contract) On(key string, h Hook) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hooks[key] = append(c.hooks[key], h)
}

// Create creates the contract tables (idempotent) and records the contract version. rls adds the shared-mode
// row-level security policies.
func (c *Contract) Create(ctx context.Context, db Executor, rls bool) error {
	for _, stmt := range matura.DDL(rls) {
		if _, err := db.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// Statements returns the SQL that applies one event (matura.EventStatements). Errors wrap matura.ErrInvalidEvent.
func (c *Contract) Statements(e *matura.Event) ([]matura.Statement, error) {
	return matura.EventStatements(e)
}

// FromPrincipal returns the rows a verified token can create (matura.PrincipalStatements).
func (c *Contract) FromPrincipal(p *matura.Principal) []matura.Statement {
	return matura.PrincipalStatements(p)
}

// Apply applies one event and runs its hooks, in the caller's transaction. It returns false for an event id already
// applied (matura_inbox); events without an id (snapshots) are not de-duplicated. An event that lacks a needed field
// returns an error wrapping ErrInvalidEvent before anything is written.
func (c *Contract) Apply(ctx context.Context, db Executor, e *matura.Event) (bool, error) {
	stmts, err := c.Statements(e)
	if err != nil {
		return false, err
	}
	if e.ID != "" {
		tag, err := db.Exec(ctx, `INSERT INTO matura_inbox (event_id, received_at) VALUES ($1, now())
			ON CONFLICT (event_id) DO NOTHING`, e.ID)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 0 {
			return false, nil
		}
	}
	for _, s := range stmts {
		if _, err := db.Exec(ctx, s.SQL, s.Args...); err != nil {
			return false, err
		}
	}
	c.mu.RLock()
	hooks := append(append(append([]Hook{}, c.hooks[e.Data.Object]...), c.hooks[e.Type]...), c.hooks["*"]...)
	c.mu.RUnlock()
	for _, h := range hooks {
		if err := h(ctx, db, e); err != nil {
			return false, err
		}
	}
	return true, nil
}

// ApplyPrincipal writes the just-in-time rows for a verified token (see FromPrincipal).
func (c *Contract) ApplyPrincipal(ctx context.Context, db Executor, p *matura.Principal) error {
	for _, s := range c.FromPrincipal(p) {
		if _, err := db.Exec(ctx, s.SQL, s.Args...); err != nil {
			return err
		}
	}
	return nil
}

// Cursor returns the stored change-feed cursor of a stream ("changes" by default), or "" before the first sync.
func (c *Contract) Cursor(ctx context.Context, db Executor, stream string) (string, error) {
	var cur string
	err := db.QueryRow(ctx, `SELECT cursor FROM matura_sync_cursor WHERE stream = $1`, streamOr(stream)).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return cur, err
}

// SaveCursor stores the change-feed cursor of a stream ("changes" by default).
func (c *Contract) SaveCursor(ctx context.Context, db Executor, cursor, stream string) error {
	_, err := db.Exec(ctx, `INSERT INTO matura_sync_cursor (stream, cursor, synced_at) VALUES ($1, $2, now())
		ON CONFLICT (stream) DO UPDATE SET cursor = excluded.cursor, synced_at = excluded.synced_at`,
		streamOr(stream), cursor)
	return err
}

// pruneBatch is the most rows one PruneInbox deletes.
const pruneBatch = 10000

// PruneInbox forgets event ids processed more than olderThan ago (default 7 days; the feed and the version rule cover
// anything older), at most 10,000 of them, and returns how many. Sync.CatchUp and TenantSync.CatchUp call it, at most
// once an hour.
func (c *Contract) PruneInbox(ctx context.Context, db Executor, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		olderThan = 7 * 24 * time.Hour
	}
	tag, err := db.Exec(ctx, `DELETE FROM matura_inbox WHERE event_id IN
		(SELECT event_id FROM matura_inbox WHERE received_at < $1 LIMIT $2)`, time.Now().Add(-olderThan), pruneBatch)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func streamOr(s string) string {
	if s == "" {
		return "changes"
	}
	return s
}
