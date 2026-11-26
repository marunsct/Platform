// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestOperatorSecondFactorDefault: a new installation asks operators for proof of a second factor; one that somebody
// had signed in to before this version does not until it is told to (plan 23 F2).
func TestOperatorSecondFactorDefault(t *testing.T) {
	st := store.New(testdb.New(t))
	if got, err := st.OperatorSecondFactorDefault(ctx); err != nil || got != "required" {
		t.Fatalf("a new installation: %q, %v", got, err)
	}

	for _, used := range []bool{false, true} {
		urls := testdb.NewURLs(t, false)
		const runtimeRole = "matura_test_app"
		owner := connect(t, urls.Owner)
		if err := store.MigrateBefore(ctx, owner, runtimeRole, "0052"); err != nil {
			t.Fatal(err)
		}
		if used {
			if _, err := connect(t, urls.Super).Exec(ctx, `INSERT INTO app_user (id, status, version)
				VALUES ($1, 'active', 1)`, ids.New()); err != nil {
				t.Fatal(err)
			}
		}
		// twice: what the first migration decided stays
		for range 2 {
			if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
				t.Fatal(err)
			}
		}
		pool, err := pgxpool.New(ctx, urls.Runtime)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		want := map[bool]string{false: "required", true: "off"}[used]
		if got, err := store.New(pool).OperatorSecondFactorDefault(ctx); err != nil || got != want {
			t.Fatalf("upgraded, used %v: %q, %v; want %q", used, got, err, want)
		}
	}
}
