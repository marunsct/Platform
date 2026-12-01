// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestSharedTableRowSecurity: idempotency keys are the caller's own, and webhook endpoints and queued account
// deletions are operator-only at the database too (decision D3), while expired keys of other callers are still cleared.
func TestSharedTableRowSecurity(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	alice, bob := ids.New(), ids.New()
	for _, p := range []uuid.UUID{alice, bob} {
		if _, err := st.ClaimIdempotencyKey(ctx, p, "k", []byte("h")); err != nil {
			t.Fatal(err)
		}
	}
	as := func(user uuid.UUID, scope string, fn func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			u := ""
			if user != uuid.Nil {
				u = user.String()
			}
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.user_id', $1, true), set_config('matura.scope', $2, true)`,
				u, scope); err != nil {
				return err
			}
			return fn(tx)
		})
	}
	count := func(user uuid.UUID, scope, sql string) (n int) {
		t.Helper()
		if err := as(user, scope, func(tx pgx.Tx) error { return tx.QueryRow(ctx, sql).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const keys = `SELECT count(*) FROM idempotency_key`
	if n := count(uuid.Nil, "tenant", keys); n != 0 {
		t.Errorf("no caller sees %d idempotency keys, want 0", n)
	}
	if n := count(alice, "tenant", keys); n != 1 {
		t.Errorf("a caller sees %d idempotency keys, want its own", n)
	}
	if n := count(uuid.Nil, "operator", keys); n != 2 {
		t.Errorf("operator scope sees %d idempotency keys, want 2", n)
	}
	if err := as(alice, "tenant", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO idempotency_key (principal, key, request_hash) VALUES ($1, 'x', 'h')`, bob)
		return err
	}); err == nil {
		t.Error("a caller wrote a key for someone else")
	}

	// another caller's expired key is cleared by the purger's batch, in operator scope
	if err := as(uuid.Nil, "operator", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE idempotency_key SET created_at = now() - interval '25 hours' WHERE principal = $1`, bob)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneIdempotencyKeys(ctx); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if n := count(alice, "tenant", keys); n != 1 {
		t.Errorf("the caller's own key went too: %d left", n)
	}
	if n := count(bob, "tenant", keys); n != 0 {
		t.Errorf("%d expired keys left", n)
	}

	if err := as(uuid.Nil, "operator", func(tx pgx.Tx) error {
		app := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO app (id, slug, name, client_id, manifest, status, version)
			VALUES ($1, 'devflow', 'DevFlow', 'devflow', '{}', 'active', 1)`, app); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO webhook_endpoint (id, app_id, url, secret, cursor)
			VALUES ($1, $2, 'https://app.example.test', 'x', 0)`, ids.New(), app)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const hooks = `SELECT count(*) FROM webhook_endpoint`
	if n := count(alice, "tenant", hooks); n != 0 {
		t.Errorf("tenant scope sees %d webhook endpoints, want 0", n)
	}
	if n := count(uuid.Nil, "operator", hooks); n != 1 {
		t.Errorf("operator scope sees %d webhook endpoints, want 1", n)
	}

	// a person's linked identities are their own (migration 0074)
	for _, p := range []uuid.UUID{alice, bob} {
		if err := as(uuid.Nil, "operator", func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'human', 'active', 1)
				ON CONFLICT DO NOTHING`, p); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO user_identity (user_id, alias, external_username) VALUES ($1, 'google', 'x')`, p)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	const identities = `SELECT count(*) FROM user_identity`
	if n := count(alice, "tenant", identities); n != 1 {
		t.Errorf("a person sees %d linked identities, want their own", n)
	}
	if n := count(uuid.Nil, "tenant", identities); n != 0 {
		t.Errorf("no person sees %d linked identities, want 0", n)
	}
	if n := count(uuid.Nil, "operator", identities); n != 2 {
		t.Errorf("operator scope sees %d linked identities, want 2", n)
	}
	if err := as(alice, "tenant", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO user_identity (user_id, alias) VALUES ($1, 'github')`, bob)
		return err
	}); err == nil {
		t.Error("a person recorded a linked identity for someone else")
	}
	for _, sql := range []string{`DELETE FROM user_identity WHERE user_id <> '` + alice.String() + `'`,
		`UPDATE user_identity SET external_username = 'y' WHERE user_id <> '` + alice.String() + `'`} {
		if err := as(alice, "tenant", func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql)
			if err == nil && tag.RowsAffected() != 0 {
				t.Errorf("a person's scope: %s changed %d rows of someone else", sql, tag.RowsAffected())
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	if queued, err := st.QueueDirectoryDeletion(ctx, ids.New()); err != nil || !queued {
		t.Fatalf("queueing an account deletion: %v %v", queued, err)
	}
	const deletions = `SELECT count(*) FROM directory_deletion`
	if n := count(alice, "tenant", deletions); n != 0 {
		t.Errorf("tenant scope sees %d queued deletions, want 0", n)
	}
	if n := count(uuid.Nil, "operator", deletions); n != 1 {
		t.Errorf("operator scope sees %d queued deletions, want 1", n)
	}
	if err := as(alice, "tenant", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO directory_deletion (user_id) VALUES ($1)`, bob)
		return err
	}); err == nil {
		t.Error("tenant scope queued an account deletion")
	}
	for _, sql := range []string{`DELETE FROM directory_deletion`, `UPDATE directory_deletion SET attempts = 9`} {
		if err := as(alice, "tenant", func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql)
			if err == nil && tag.RowsAffected() != 0 {
				t.Errorf("tenant scope: %s changed %d rows", sql, tag.RowsAffected())
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestConstraintsAreValidated: no migration leaves a NOT VALID constraint behind.
func TestConstraintsAreValidated(t *testing.T) {
	var left []string
	if err := testdb.New(t).QueryRow(context.Background(), `SELECT coalesce(array_agg(conname::text), '{}')
		FROM pg_constraint WHERE NOT convalidated`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("constraints never validated: %v", left)
	}
}
