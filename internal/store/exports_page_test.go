// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

// TestListExportsPages: a tenant's exports come a page at a time, newest first, with a cursor while more are left,
// rather than cut at 50 without a sign (docs/review/2026-11-29-backend.md A9).
func TestListExportsPages(t *testing.T) {
	st, pool := setup(t)
	acme := tenant(t, st, user(t, st, "owner@acme.test"), "acme")
	if err := operatorExec(pool, `INSERT INTO tenant_export (id, tenant_id, state, created_at)
		SELECT gen_random_uuid(), '`+acme.ID.String()+`', 'expired', now() - make_interval(mins => n)
		FROM generate_series(1, 120) n`); err != nil {
		t.Fatal(err)
	}
	op := store.Scope{Operator: true}
	seen := map[string]bool{}
	cursor, pages := "", 0
	for {
		page, next, err := st.ListExports(ctx, op, acme.ID, store.Page{Limit: 50, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for i, e := range page {
			if seen[e.ID.String()] {
				t.Fatalf("export %s listed twice", e.ID)
			}
			seen[e.ID.String()] = true
			if i > 0 && page[i-1].CreatedAt.Before(e.CreatedAt) {
				t.Fatal("not newest first")
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != 120 || pages != 3 {
		t.Fatalf("%d exports in %d pages", len(seen), pages)
	}
	if _, _, err := st.ListExports(ctx, op, acme.ID, store.Page{Cursor: "bm90LWEtY3Vyc29y"}); !errors.Is(err, store.ErrBadCursor) {
		t.Fatalf("a cursor of another list: %v", err)
	}
}
