// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestOperatorTokenRowSecurity: operator tokens are operator scope's only; a tenant transaction sees none and
// cannot make one.
func TestOperatorTokenRowSecurity(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	op := store.Scope{Operator: true}
	tok, err := st.CreateOperatorToken(ctx, op, ids.New(), store.NewOperatorToken{Name: "ci", Scopes: []string{"audit:read"}})
	if err != nil {
		t.Fatal(err)
	}
	count := func(scope string) (n int) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', $1, true)`, scope); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM operator_token`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count("tenant"); n != 0 {
		t.Errorf("tenant scope sees %d tokens", n)
	}
	if n := count("operator"); n != 1 {
		t.Errorf("operator scope sees %d tokens, want 1", n)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO operator_token (id, name, token_hash, scopes, created_by, expires_at)
			VALUES (gen_random_uuid(), 'x', '\x01', '{audit:read}', gen_random_uuid(), now() + interval '1 day')`)
		return err
	})
	if err == nil {
		t.Error("a tenant transaction made an operator token")
	}
	if _, err := st.ListOperatorTokens(ctx, store.Scope{}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.AuthenticateOperatorToken(ctx, tok.Secret); err != nil || got.ID != tok.ID {
		t.Fatalf("authenticate: %v %v", got, err)
	}
}

// TestOperatorTokenFirstUse: however many requests a token's first use comes with, it is recorded once; a token that
// does not match, or no longer lives, is not found.
func TestOperatorTokenFirstUse(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	op := store.Scope{Operator: true}
	until := time.Now().Add(time.Hour)
	tok, err := st.CreateOperatorToken(ctx, op, ids.New(), store.NewOperatorToken{Name: "ci",
		Scopes: []string{"audit:read", "audit:read", "keys:rewrap"}, ExpiresAt: &until})
	if err != nil || len(tok.Scopes) != 2 || !tok.ExpiresAt.Round(time.Second).Equal(until.Round(time.Second)) {
		t.Fatalf("made: %+v %v", tok, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := st.AuthenticateOperatorToken(ctx, tok.Secret); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	events, err := st.ListAudit(ctx, op, store.AuditQuery{Installation: true, Action: "operator_token.used_first"})
	if err != nil || len(events) != 1 || events[0].Actor.Kind != store.OperatorActorKind ||
		*events[0].Actor.ID != tok.ID {
		t.Fatalf("first use: %+v %v", events, err)
	}
	if _, err := st.AuthenticateOperatorToken(ctx, tok.Secret+"x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a wrong token: %v", err)
	}
	if err := st.RevokeOperatorToken(ctx, op, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateOperatorToken(ctx, tok.Secret); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a revoked token: %v", err)
	}
	if err := st.RevokeOperatorToken(ctx, op, tok.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("revoked twice: %v", err)
	}
}
