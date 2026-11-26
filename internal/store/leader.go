// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Leader election (technical specification §8.1). A background loop runs on the replica that holds its
// session-level advisory lock. The lock belongs to one database connection: when that connection ends, Postgres
// gives the lock to another replica, so the leader watches it and stops.

const (
	leaderCheck   = 2 * time.Second // default time between two checks of a lock connection
	leaderTimeout = 5 * time.Second // longest a check or an unlock may take
)

// ErrLeadershipLost is the cause of a leader's context when its lock connection no longer holds the lock.
var ErrLeadershipLost = errors.New("leadership lost")

// UseLockPool takes leader locks from pool instead of the store's own. It must connect to Postgres directly: a
// transaction pooler hands every statement to another server session, which a session lock cannot survive
// (MATURA_WORKER_DATABASE_URL). Call it before any loop starts.
func (s *Store) UseLockPool(pool *pgxpool.Pool) { s.lockPool = pool }

// SetLeaderCheck sets how often a leader checks its lock connection (default 2 s).
func (s *Store) SetLeaderCheck(d time.Duration) { s.leaderCheck = d }

// TryLeader takes a session-level advisory lock on a connection of its own, so one replica runs a background loop.
// ok is false when another replica holds the lock. The loop must work under lead, which ends when ctx does and,
// with cause ErrLeadershipLost, when the connection dies or stops holding the lock. release unlocks and returns the
// connection; call it once the loop has stopped.
func (s *Store) TryLeader(ctx context.Context, key int64) (lead context.Context, release func(), ok bool, err error) {
	pool := s.lockPool
	if pool == nil {
		pool = s.pool
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, nil, false, err
	}
	lead, cancel := context.WithCancelCause(ctx)
	every := s.leaderCheck
	if every <= 0 {
		every = leaderCheck
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	var lost bool // written before stopped is closed, read after
	go func() {
		defer close(stopped)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if err := holdsLock(ctx, conn, key); err != nil {
				lost = true
				slog.Warn("a background loop lost its lock and stops until it is elected again", "lock", key, "err", err)
				cancel(fmt.Errorf("%w: %w", ErrLeadershipLost, err))
				return
			}
		}
	}()
	return lead, func() {
		close(stop)
		<-stopped
		cancel(nil)
		c, done := context.WithTimeout(context.WithoutCancel(ctx), leaderTimeout)
		defer done()
		if _, err := conn.Exec(c, `SELECT pg_advisory_unlock($1)`, key); err != nil || lost {
			_ = conn.Conn().Close(c) // a closed connection holds no lock, and the pool discards it
		}
		conn.Release()
	}, true, nil
}

// holdsLock fails unless the server session behind conn still holds the lock. Behind a transaction pooler the
// statement can reach another session, which is reported too: such a connection cannot guarantee one leader.
func holdsLock(ctx context.Context, conn *pgxpool.Conn, key int64) error {
	// not ctx itself: a statement cancelled half way would close the connection that release still has to unlock
	c, done := context.WithTimeout(context.WithoutCancel(ctx), leaderTimeout)
	defer done()
	var held bool
	// a bigint lock key is shown as its two halves in classid and objid, with objsubid 1
	if err := conn.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND granted
			AND pid = pg_backend_pid() AND objsubid = 1 AND classid::bigint = (($1::bigint >> 32) & 4294967295)
			AND objid::bigint = ($1::bigint & 4294967295))`, key).Scan(&held); err != nil {
		return err
	}
	if !held {
		return errors.New("the connection's session does not hold the lock (is it behind a transaction pooler?)")
	}
	return nil
}
