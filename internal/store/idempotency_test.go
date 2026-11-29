// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestIdempotencyLease: a key without a response is in flight for its lease and unknown after it, is never handed out
// to run again, and a response stored late is still replayed.
func TestIdempotencyLease(t *testing.T) {
	st, pool := setup(t)
	caller, hash := ids.New(), []byte("h")
	claim := func(lease ...time.Duration) error {
		t.Helper()
		out, err := st.ClaimIdempotencyKey(ctx, caller, "k", hash, lease...)
		if out != nil {
			t.Fatalf("a stored response: %+v", out)
		}
		return err
	}
	age := func(d time.Duration) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE idempotency_key SET created_at = now() - make_interval(secs => $1)`, d.Seconds())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := claim(); err != nil {
		t.Fatal(err)
	}
	age(store.IdempotencyLease - 10*time.Second)
	if err := claim(); !errors.Is(err, store.ErrIdempotencyInFlight) {
		t.Fatalf("within the lease: %v", err)
	}
	age(store.IdempotencyLease + time.Second)
	for range 2 {
		if err := claim(); !errors.Is(err, store.ErrIdempotencyUnknown) {
			t.Fatalf("after the lease: %v", err)
		}
	}
	if err := claim(10 * time.Minute); !errors.Is(err, store.ErrIdempotencyInFlight) {
		t.Fatalf("within a longer lease: %v", err)
	}
	if _, err := st.ClaimIdempotencyKey(ctx, caller, "k", []byte("other")); !errors.Is(err, store.ErrIdempotencyMismatch) {
		t.Fatalf("another request: %v", err)
	}
	if err := st.CompleteIdempotencyKey(ctx, caller, "k", store.StoredResponse{Status: 201, Body: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	if out, err := st.ClaimIdempotencyKey(ctx, caller, "k", hash); err != nil || out == nil || out.Status != 201 {
		t.Fatalf("replay: %+v %v", out, err)
	}
}
