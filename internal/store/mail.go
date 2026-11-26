// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Email is a message in the email outbox. It is queued in the same transaction as the change that sends it, so a
// rolled-back change sends nothing and a committed one is delivered even if maturad restarts.
type Email struct {
	ID       int64
	TenantID uuid.UUID
	To       string
	Subject  string
	Body     string
	Attempts int
}

// MaxEmailAttempts is how often the mailer tries before marking a message failed.
const MaxEmailAttempts = 8

// EmailRetention is how long a row of the email outbox is kept, whatever its state.
const EmailRetention = 30 * 24 * time.Hour

func enqueueEmail(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, e Email) error {
	var tid any
	if tenantID != uuid.Nil {
		tid = tenantID
	}
	_, err := tx.Exec(ctx, `INSERT INTO email_outbox (tenant_id, to_address, subject, body_text) VALUES ($1, $2, $3, $4)`,
		tid, e.To, e.Subject, e.Body)
	return err
}

// storable makes text from another server (an error reply, a response body) fit a text column: at most max bytes of
// UTF-8 without NUL, which Postgres refuses.
func storable(s string, max int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "")
	if len(s) <= max {
		return s
	}
	for !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// DueEmails returns pending messages whose next attempt is due, oldest first (the mailer's work list).
func (s *Store) DueEmails(ctx context.Context, limit int) ([]Email, error) {
	var out []Email
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, coalesce(tenant_id, '00000000-0000-0000-0000-000000000000'),
			to_address, subject, body_text, attempts FROM email_outbox
			WHERE state = 'pending' AND next_attempt_at <= now() ORDER BY id LIMIT $1`, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Email, error) {
			var e Email
			return e, r.Scan(&e.ID, &e.TenantID, &e.To, &e.Subject, &e.Body, &e.Attempts)
		})
		return err
	})
	return out, err
}

func (s *Store) EmailSent(ctx context.Context, id int64) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET state = 'sent', sent_at = now(), attempts = attempts + 1,
			last_error = NULL, body_text = '' WHERE id = $1`, id)
		return err
	})
}

// EmailFailed records a failed attempt; the message is retried with backoff until MaxEmailAttempts, after which its
// body is cleared as a sent one's is (it can hold an invitation link or a temporary password).
func (s *Store) EmailFailed(ctx context.Context, id int64, attempts int, reason string) error {
	backoff := time.Duration(1<<min(attempts, 6)) * time.Minute // 1, 2, 4 … 64 minutes
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET attempts = attempts + 1, last_error = $2,
			next_attempt_at = now() + $3 * interval '1 second',
			state = CASE WHEN attempts + 1 >= $4 THEN 'failed' ELSE 'pending' END,
			body_text = CASE WHEN attempts + 1 >= $4 THEN '' ELSE body_text END WHERE id = $1`,
			id, storable(reason, 1000), int64(backoff.Seconds()), MaxEmailAttempts)
		return err
	})
}

// PruneEmails deletes outbox rows older than EmailRetention, including ones never sent (no mail relay configured):
// by then the links and passwords in them have expired.
func (s *Store) PruneEmails(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM email_outbox WHERE created_at < now() - $1 * interval '1 second'`,
			int64(EmailRetention.Seconds()))
		n = tag.RowsAffected()
		return err
	})
	return n, err
}
