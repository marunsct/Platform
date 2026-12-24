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
	// InvitationID and InvitationSend say which sending (Invitation.SentCount) of which invitation the message is:
	// one whose link stopped working before it left is dropped. Zero for any other message.
	InvitationID   uuid.UUID
	InvitationSend int
}

// MaxEmailAttempts is how often the mail server may refuse a message for the time being before it is marked failed. A
// server that cannot be reached, or refuses maturad itself, uses up none of them.
const MaxEmailAttempts = 8

// EmailRetention is how long a row of the email outbox is kept, whatever its state.
const EmailRetention = 30 * 24 * time.Hour

func enqueueEmail(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, e Email) error {
	var tid, invitation, send any
	if tenantID != uuid.Nil {
		tid = tenantID
	}
	if e.InvitationID != uuid.Nil {
		invitation, send = e.InvitationID, e.InvitationSend
	}
	_, err := tx.Exec(ctx, `INSERT INTO email_outbox (tenant_id, to_address, subject, body_text, invitation_id,
		invitation_send) VALUES ($1, $2, $3, $4, $5, $6)`, tid, e.To, e.Subject, e.Body, invitation, send)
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

// DueEmails returns pending messages whose next attempt is due (the mailer's work list): the oldest of every
// organisation, then the second of every organisation and so on, so that a long queue of one does not hold up the
// others. Messages about invitations whose link no longer works (sent again since, withdrawn, accepted or expired) are
// deleted instead.
func (s *Store) DueEmails(ctx context.Context, limit int) ([]Email, error) {
	var out []Email
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM email_outbox e USING invitation i WHERE e.state = 'pending'
			AND e.handed_over_at IS NULL AND i.id = e.invitation_id
			AND (i.state <> 'pending' OR i.sent_count > e.invitation_send OR i.expires_at <= now())`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT e.id, coalesce(e.tenant_id, '00000000-0000-0000-0000-000000000000'),
			e.to_address, e.subject, e.body_text, e.attempts FROM email_outbox e JOIN (
				SELECT id, row_number() OVER (PARTITION BY tenant_id ORDER BY id) AS turn FROM email_outbox
				WHERE state = 'pending' AND handed_over_at IS NULL AND next_attempt_at <= now()
				ORDER BY turn, id LIMIT $1) due ON due.id = e.id
			ORDER BY due.turn, e.id`, limit)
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

// EmailHandover marks a message as going to the mail server now, before its text does. From then on it is not due,
// whoever leads the mailer, until EmailDeferred or EmailFailed says the server did not take it. False: another mailer
// was first, or it is no longer pending; do not send it.
func (s *Store) EmailHandover(ctx context.Context, id int64) (bool, error) {
	var ok bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE email_outbox SET handed_over_at = now()
			WHERE id = $1 AND state = 'pending' AND handed_over_at IS NULL`, id)
		ok = tag.RowsAffected() == 1
		return err
	})
	return ok, err
}

func (s *Store) EmailSent(ctx context.Context, id int64) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET state = 'sent', sent_at = now(), attempts = attempts + 1,
			last_error = NULL, body_text = '' WHERE id = $1`, id)
		return err
	})
}

// EmailFailed records that the mail server refused the message for the time being; it is retried with backoff until
// MaxEmailAttempts, after which its body is cleared as a sent one's is (it can hold an invitation link or a temporary
// password).
//
// handed, here and below, says that the caller marked the message (EmailHandover). A caller that did not leaves a
// message alone that another mailer has marked since.
func (s *Store) EmailFailed(ctx context.Context, id int64, handed bool, attempts int, reason string) error {
	backoff := time.Duration(1<<min(attempts, 6)) * time.Minute // 1, 2, 4 … 64 minutes
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET attempts = attempts + 1, last_error = $2, handed_over_at = NULL,
			next_attempt_at = now() + $3 * interval '1 second',
			state = CASE WHEN attempts + 1 >= $4 THEN 'failed' ELSE 'pending' END,
			body_text = CASE WHEN attempts + 1 >= $4 THEN '' ELSE body_text END WHERE id = $1 AND state = 'pending'
			AND (handed_over_at IS NULL OR $5)`,
			id, storable(reason, 1000), int64(backoff.Seconds()), MaxEmailAttempts, handed)
		return err
	})
}

// EmailDeferred records that the message did not leave for a reason that is not its own (the mail server is away): it
// is due again after wait and no attempt is counted.
func (s *Store) EmailDeferred(ctx context.Context, id int64, handed bool, reason string, wait time.Duration) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET last_error = $2, handed_over_at = NULL,
			next_attempt_at = now() + $3 * interval '1 second' WHERE id = $1 AND state = 'pending'
			AND (handed_over_at IS NULL OR $4)`, id, storable(reason, 1000), int64(wait.Seconds()), handed)
		return err
	})
}

// giveUp is what every message given up without another try gets; next_attempt_at is as after the last attempt, which
// is how Backlog tells when it was.
const giveUp = `state = 'failed', body_text = '', next_attempt_at = now() + interval '64 minutes'`

// EmailGivenUp marks a message failed without another try: the mail server refused it for good, or may have taken it.
func (s *Store) EmailGivenUp(ctx context.Context, id int64, handed bool, reason string) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE email_outbox SET `+giveUp+`, attempts = attempts + 1, last_error = $2
			WHERE id = $1 AND state = 'pending' AND (handed_over_at IS NULL OR $3)`, id, storable(reason, 1000), handed)
		return err
	})
}

// EmailsUnconfirmed gives up the messages handed to the mail server longer than after ago whose outcome was never
// recorded (maturad stopped in between): the server may have delivered them, so they are not sent again.
func (s *Store) EmailsUnconfirmed(ctx context.Context, after time.Duration, reason string) (int64, error) {
	return s.giveUpEmails(ctx, `handed_over_at < now() - $1 * interval '1 second'`, after, reason)
}

// EmailsExpired gives up the unsent messages queued longer than after ago.
func (s *Store) EmailsExpired(ctx context.Context, after time.Duration, reason string) (int64, error) {
	return s.giveUpEmails(ctx, `handed_over_at IS NULL AND created_at < now() - $1 * interval '1 second'`, after, reason)
}

func (s *Store) giveUpEmails(ctx context.Context, which string, after time.Duration, reason string) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE email_outbox SET `+giveUp+`, last_error = $2
			WHERE state = 'pending' AND `+which, int64(after.Seconds()), storable(reason, 1000))
		n = tag.RowsAffected()
		return err
	})
	return n, err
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
