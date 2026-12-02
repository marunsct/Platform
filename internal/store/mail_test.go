// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/lifecycle"
	"github.com/marunsct/Platform/internal/mail"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

type sendFunc func(to string) error

func (f sendFunc) Send(_ context.Context, to, _, _ string) error { return f(to) }

// TestEmailOutboxKeepsNoBodies: a message that is sent or given up on loses its body (it can hold an invitation link
// or a temporary password), a pending one keeps it for the retry, and rows older than 30 days are pruned.
func TestEmailOutboxKeepsNoBodies(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	operator := func(fn func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			return fn(tx)
		}); err != nil {
			t.Fatal(err)
		}
	}
	operator(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO email_outbox (to_address, subject, body_text, attempts)
			SELECT a, 's', 'https://id.example.test/invitations/accept?token=secret', n
			FROM (VALUES ('sent@x.test', 0), ('retry@x.test', 0), ('failed@x.test', $1::int)) v(a, n)`,
			store.MaxEmailAttempts-1)
		return err
	})
	mailer := &mail.Mailer{Store: st, Sender: sendFunc(func(to string) error {
		if to == "sent@x.test" {
			return nil
		}
		return errors.New("refused")
	})}
	if _, err := mailer.Round(ctx); err != nil {
		t.Fatal(err)
	}
	row := func(to string) (state, body string) {
		t.Helper()
		operator(func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state, body_text FROM email_outbox WHERE to_address = $1`, to).Scan(&state, &body)
		})
		return state, body
	}
	for to, want := range map[string]string{"sent@x.test": "sent", "failed@x.test": "failed"} {
		if state, body := row(to); state != want || body != "" {
			t.Errorf("%s: state %s, body %q; want %s and no body", to, state, body, want)
		}
	}
	if state, body := row("retry@x.test"); state != "pending" || body == "" {
		t.Errorf("a message to retry: state %s, body %q", state, body)
	}

	operator(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET created_at = now() - CASE to_address
			WHEN 'sent@x.test' THEN interval '29 days' ELSE interval '31 days' END`)
		return err
	})
	if _, _, err := (&lifecycle.Purger{Store: st}).Round(ctx); err != nil {
		t.Fatal(err)
	}
	var left []string
	operator(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT array_agg(to_address) FROM email_outbox`).Scan(&left)
	})
	if len(left) != 1 || left[0] != "sent@x.test" {
		t.Errorf("after pruning: %v, want only the 29 day old row", left)
	}
}
