// SPDX-License-Identifier: Apache-2.0

package mail_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/mail"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var ctx = context.Background()

// sender records what it was asked to send and fails as fail says.
type sender struct {
	mu   sync.Mutex
	sent []string
	fail func(ctx context.Context, to string) error
}

func (s *sender) Send(ctx context.Context, to, _, _ string) error {
	if s.fail != nil {
		if err := s.fail(ctx, to); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, to)
	return nil
}

func (s *sender) list() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.sent, ",")
}

func queue(t *testing.T, pool *pgxpool.Pool, to ...string) {
	t.Helper()
	for _, a := range to {
		// anyone may queue mail (migration 0007)
		if _, err := pool.Exec(ctx, `INSERT INTO email_outbox (to_address, subject, body_text)
			VALUES ($1, 'Invitation', 'secret link')`, a); err != nil {
			t.Fatal(err)
		}
	}
}

type row struct {
	state, body, lastError string
	attempts               int
	wait                   time.Duration // until the next attempt
	sentAt                 bool
}

func read(t *testing.T, pool *pgxpool.Pool, to string) (r row) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT state, body_text, coalesce(last_error, ''), attempts, next_attempt_at - now(),
		sent_at IS NOT NULL FROM email_outbox WHERE to_address = $1`, to).
		Scan(&r.state, &r.body, &r.lastError, &r.attempts, &r.wait, &r.sentAt); err != nil {
		t.Fatal(err)
	}
	return r
}

func makeDue(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := pgxExec(pool, `UPDATE email_outbox SET next_attempt_at = now() WHERE state = 'pending'`); err != nil {
		t.Fatal(err)
	}
}

func pgxExec(pool *pgxpool.Pool, sql string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TestMailerRound: due mail goes out oldest first and its body is cleared; a failed message is retried later without
// holding back the others, and given up on, body cleared, after the last attempt.
func TestMailerRound(t *testing.T) {
	pool := testdb.New(t)
	s := &sender{fail: func(_ context.Context, to string) error {
		if to == "down@x.test" {
			return errors.New("450 mailbox unavailable")
		}
		return nil
	}}
	m := &mail.Mailer{Store: store.New(pool), Sender: s}
	queue(t, pool, "a@x.test", "down@x.test", "b@x.test")
	if n, err := m.Round(ctx); err != nil || n != 2 || s.list() != "a@x.test,b@x.test" {
		t.Fatalf("sent %d (%v): %s", n, err, s.list())
	}
	if r := read(t, pool, "a@x.test"); r.state != "sent" || r.body != "" || !r.sentAt || r.attempts != 1 {
		t.Fatalf("sent row: %+v", r)
	}
	r := read(t, pool, "down@x.test")
	if r.state != "pending" || r.body != "secret link" || r.attempts != 1 || r.lastError != "450 mailbox unavailable" ||
		r.wait < 30*time.Second || r.wait > time.Minute {
		t.Fatalf("failed row: %+v", r)
	}
	if n, err := m.Round(ctx); err != nil || n != 0 {
		t.Fatalf("a message not yet due was tried: %d %v", n, err)
	}
	for attempt := 2; attempt <= store.MaxEmailAttempts; attempt++ {
		makeDue(t, pool)
		if _, err := m.Round(ctx); err != nil {
			t.Fatal(err)
		}
		r = read(t, pool, "down@x.test")
		if r.attempts != attempt {
			t.Fatalf("attempt %d: %+v", attempt, r)
		}
		// 1, 2, 4 … 64 minutes
		if low := time.Minute << min(attempt-1, 6); r.wait > low || r.wait < low-15*time.Second {
			t.Errorf("after attempt %d the wait is %s, want %s", attempt, r.wait, low)
		}
	}
	if r.state != "failed" || r.body != "" {
		t.Fatalf("after the last attempt: %+v", r)
	}
	makeDue(t, pool)
	if _, err := m.Round(ctx); err != nil || read(t, pool, "down@x.test").attempts != store.MaxEmailAttempts {
		t.Fatalf("a failed message was tried again: %v", err)
	}
}

// TestMailerRecordsDeliveryWhileStopping: a message the server accepted as maturad was stopping is marked sent, so
// the next leader does not send it again.
func TestMailerRecordsDeliveryWhileStopping(t *testing.T) {
	pool := testdb.New(t)
	run, stop := context.WithCancel(ctx)
	defer stop()
	s := &sender{fail: func(context.Context, string) error { stop(); return nil }}
	m := &mail.Mailer{Store: store.New(pool), Sender: s}
	queue(t, pool, "a@x.test")
	_, _ = m.Round(run)
	if r := read(t, pool, "a@x.test"); r.state != "sent" {
		t.Fatalf("a delivered message is still %s", r.state)
	}
}

// TestMailerSurvivesUnstorableErrors: a mail server's reply that is not UTF-8, or holds a NUL, is still recorded, and
// the messages behind it are sent.
func TestMailerSurvivesUnstorableErrors(t *testing.T) {
	pool := testdb.New(t)
	s := &sender{fail: func(_ context.Context, to string) error {
		if to == "latin1@x.test" {
			return errors.New("550 bo\xeete pleine\x00")
		}
		return nil
	}}
	m := &mail.Mailer{Store: store.New(pool), Sender: s}
	queue(t, pool, "latin1@x.test", "b@x.test")
	if n, err := m.Round(ctx); err != nil || n != 1 || s.list() != "b@x.test" {
		t.Fatalf("sent %d (%v): %q", n, err, s.list())
	}
	if r := read(t, pool, "latin1@x.test"); r.attempts != 1 || r.lastError != "550 bo?te pleine" {
		t.Fatalf("row: %+v", r)
	}
}

// TestMailerRun: the loop sends what is queued while it leads, and stops when told to.
func TestMailerRun(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	s := &sender{}
	m := &mail.Mailer{Store: st, Sender: s, Interval: 10 * time.Millisecond}
	run, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() { m.Run(run); close(done) }()
	for _, a := range []string{"first@x.test", "later@x.test"} {
		queue(t, pool, a)
		for end := time.Now().Add(10 * time.Second); !strings.Contains(s.list(), a); {
			if time.Now().After(end) {
				t.Fatalf("%s was never sent", a)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	if s.list() != "first@x.test,later@x.test" {
		t.Fatalf("each once: %s", s.list())
	}
}
