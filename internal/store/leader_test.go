// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// stopsWith waits for a leader's context to end because the lock was lost.
func stopsWith(t *testing.T, lead context.Context) {
	t.Helper()
	select {
	case <-lead.Done():
		if cause := context.Cause(lead); !errors.Is(cause, store.ErrLeadershipLost) {
			t.Fatalf("stopped for %v", cause)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the leader did not notice that it lost its lock")
	}
}

func TestLeaderNoticesADeadLockConnection(t *testing.T) {
	ctx := context.Background()
	db := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, db.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	// the locks come from a pool of their own, as with MATURA_WORKER_DATABASE_URL
	locks, err := store.Open(ctx, db.Runtime+"&application_name=matura-locks")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(locks.Close)
	first, second := store.New(pool), store.New(pool)
	for _, s := range []*store.Store{first, second} {
		s.UseLockPool(locks)
		s.SetLeaderCheck(50 * time.Millisecond)
	}
	admin, err := pgx.Connect(ctx, db.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(ctx) })

	// a key with both halves set, as pg_locks shows them separately
	const key = int64(7)<<32 | 4_000_000_000
	lead, release, ok, err := first.TryLeader(ctx, key)
	if err != nil || !ok {
		t.Fatalf("leader: %v %v", ok, err)
	}
	if _, _, ok, err := second.TryLeader(ctx, key); ok || err != nil {
		t.Fatalf("a second leader: %v %v", ok, err)
	}
	time.Sleep(300 * time.Millisecond)
	if lead.Err() != nil {
		t.Fatalf("a healthy leader stopped: %v", context.Cause(lead))
	}
	var killed int
	if err := admin.QueryRow(ctx, `SELECT count(*) FILTER (WHERE pg_terminate_backend(a.pid)) FROM pg_locks l
		JOIN pg_stat_activity a ON a.pid = l.pid WHERE l.locktype = 'advisory' AND a.datname = current_database()
		AND a.application_name = 'matura-locks'`).Scan(&killed); err != nil || killed != 1 {
		t.Fatalf("terminating the lock connection: %d %v", killed, err)
	}
	stopsWith(t, lead)
	release()

	next, release, ok, err := second.TryLeader(ctx, key)
	if err != nil || !ok {
		t.Fatalf("the next leader: %v %v", ok, err)
	}
	release()
	if next.Err() == nil || errors.Is(context.Cause(next), store.ErrLeadershipLost) {
		t.Fatalf("after release: %v", context.Cause(next))
	}
	// released, so the lock is free again
	_, release, ok, err = first.TryLeader(ctx, key)
	if err != nil || !ok {
		t.Fatalf("after release: %v %v", ok, err)
	}
	release()
}
