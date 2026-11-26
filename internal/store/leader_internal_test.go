// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A connection that is alive but whose session does not hold the lock, as behind a transaction pooler, fails the
// leader's check.
func TestHoldsLock(t *testing.T) {
	url := os.Getenv("MATURA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, key := range []int64{7351003, 1<<40 + 5, -42} {
		if err := holdsLock(ctx, conn, key); err == nil {
			t.Errorf("%d: held before it was taken", key)
		}
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
			t.Fatal(err)
		}
		if err := holdsLock(ctx, conn, key); err != nil {
			t.Errorf("%d: %v", key, err)
		}
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
			t.Fatal(err)
		}
	}
}
