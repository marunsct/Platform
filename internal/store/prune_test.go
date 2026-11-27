// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestPruneOutboxFromTheOldestRow: the prune deletes the oldest part of the feed, in batches, up to the first row the
// feed still keeps. A row younger than that stays, wherever older rows follow it, and the horizon is the last row gone.
func TestPruneOutboxFromTheOldestRow(t *testing.T) {
	ctx := context.Background()
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Close)
	st := store.New(pool)
	defer store.SetPruneBatch(3)()

	// 1 to 8 are old, 9 is not, 10 is old again (its transaction began long before it committed), 11 has no position yet
	if _, err := su.Exec(ctx, `INSERT INTO outbox (version, type, subject, payload, created_at, seq)
		SELECT g, 'matura.test', 'test', '{}', now() - CASE WHEN g = 9 THEN interval '1 day' ELSE interval '40 days' END,
			nullif(g, 11)
		FROM generate_series(1, 11) g`); err != nil {
		t.Fatal(err)
	}
	check := func(wantDeleted, wantThrough int64, wantLeft []int64) {
		t.Helper()
		n, err := st.PruneOutbox(ctx, 30*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		var through int64
		var left []int64
		if err := su.QueryRow(ctx, `SELECT pruned_through, (SELECT array_agg(version ORDER BY version) FROM outbox)
			FROM outbox_horizon`).Scan(&through, &left); err != nil {
			t.Fatal(err)
		}
		if n != wantDeleted || through != wantThrough || !slices.Equal(left, wantLeft) {
			t.Fatalf("deleted %d, pruned through %d, left %v; want %d, %d, %v", n, through, left, wantDeleted, wantThrough,
				wantLeft)
		}
	}
	check(8, 8, []int64{9, 10, 11})
	check(0, 8, []int64{9, 10, 11})
	// once the row in the way is old, it goes with what followed it
	if _, err := su.Exec(ctx, `UPDATE outbox SET created_at = now() - interval '31 days' WHERE version = 9`); err != nil {
		t.Fatal(err)
	}
	check(2, 10, []int64{11})
}
