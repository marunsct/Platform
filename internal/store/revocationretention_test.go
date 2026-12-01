// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestRevocationsAreKeptAsLongAsTokensLive: with longer tokens accepted, a revocation is applied and kept for that
// long too.
func TestRevocationsAreKeptAsLongAsTokensLive(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su := connect(t, urls.Super)
	st := store.New(pool)
	user, err := st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "r@example.test", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	operator := store.Scope{Operator: true}
	ages := []string{"0 seconds", "20 minutes", "90 minutes", "3 hours"}
	for _, age := range ages {
		var r store.Revocation
		if r, err = st.RevokeTokens(ctx, operator, [16]byte{}, user.ID, "", store.RevokeRequested); err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, `UPDATE token_revocation SET not_before = now() - $2::interval WHERE id = $1`, r.ID,
			age); err != nil {
			t.Fatal(err)
		}
	}
	listed := func() int {
		t.Helper()
		list, err := st.RecentRevocations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	kept := func() (n int) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT count(*) FROM token_revocation`).Scan(&n); err != nil && err != pgx.ErrNoRows {
			t.Fatal(err)
		}
		return n
	}
	for _, c := range []struct {
		max             time.Duration
		retention       time.Duration
		listed, pruneTo int
	}{
		{2 * time.Hour, 2*time.Hour + 5*time.Minute, 3, 3},
		{0, store.RevocationWindow, 1, 2},
		{time.Minute, store.RevocationWindow, 1, 2},
	} {
		st.SetMaxTokenLifetime(c.max)
		if got := st.RevocationRetention(); got != c.retention {
			t.Errorf("%s: kept %s, want %s", c.max, got, c.retention)
		}
		if got := listed(); got != c.listed {
			t.Errorf("%s: %d listed, want %d", c.max, got, c.listed)
		}
		if _, err := st.PruneRevocations(ctx); err != nil {
			t.Fatal(err)
		}
		if got := kept(); got != c.pruneTo {
			t.Errorf("%s: %d left, want %d", c.max, got, c.pruneTo)
		}
	}
}
