// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The queue of sign-in accounts to delete in the identity provider (technical specification §14.2). A row stays until
// the identity provider has deleted the account. All of it is the installation's work, in operator scope.

// maxDirectoryError caps what is kept of the identity provider's answer.
const maxDirectoryError = 500

// queueDirectoryDeletion records, in tx (operator scope), that the account is to be deleted.
func queueDirectoryDeletion(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	_, err := tx.Exec(ctx, `INSERT INTO directory_deletion (user_id) VALUES ($1)
		ON CONFLICT (user_id) DO UPDATE SET next_attempt_at = now()`, userID)
	return err
}

// QueueDirectoryDeletion records that an account is to be deleted: one maturad made and cannot use, or one left
// behind by an erased user. It says false, and queues nothing, when a living user of Matura holds the account.
// DeleteUser queues an erased person's account itself.
func (s *Store) QueueDirectoryDeletion(ctx context.Context, userID uuid.UUID) (bool, error) {
	var queued bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user WHERE id = $1 AND status <> 'deleted')`,
			userID).Scan(&held); err != nil || held {
			return err
		}
		queued = true
		return queueDirectoryDeletion(ctx, tx, userID)
	})
	return queued && err == nil, err
}

// DueDirectoryDeletions lists up to limit accounts whose deletion is due, longest waiting first. A queued account
// that a living user of Matura has since come to use (a discarded account that was linked again) is taken off the
// queue instead: only accounts of erased users, and accounts Matura does not know, are ever deleted.
func (s *Store) DueDirectoryDeletions(ctx context.Context, limit int) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM directory_deletion d USING app_user u
			WHERE u.id = d.user_id AND u.status <> 'deleted'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT user_id FROM directory_deletion WHERE next_attempt_at <= now()
			ORDER BY next_attempt_at, user_id LIMIT $1`, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	return out, err
}

// DirectoryDeletionDone takes an account off the queue: the identity provider no longer has it.
func (s *Store) DirectoryDeletionDone(ctx context.Context, userID uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM directory_deletion WHERE user_id = $1`, userID)
		return err
	})
}

// DirectoryDeletionFailed counts a failed attempt and sets the next one: after 30 seconds, then twice as long each
// time, at most an hour. It is never given up.
func (s *Store) DirectoryDeletionFailed(ctx context.Context, userID uuid.UUID, cause string) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE directory_deletion SET attempts = attempts + 1, last_error = $2,
			next_attempt_at = now() + least(interval '1 hour', interval '30 seconds' * power(2, least(attempts, 10)))
			WHERE user_id = $1`, userID, truncate(cause, maxDirectoryError))
		return err
	})
}

// KeepDirectoryAccount takes a discarded account off the queue because it is about to be used again, and says whether
// it was on it. The account of an erased user stays on it.
func (s *Store) KeepDirectoryAccount(ctx context.Context, userID uuid.UUID) (bool, error) {
	var kept bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM directory_deletion WHERE user_id = $1 AND NOT EXISTS
			(SELECT 1 FROM app_user u WHERE u.id = $1 AND u.status = 'deleted')`, userID)
		kept = tag.RowsAffected() > 0
		return err
	})
	return kept && err == nil, err
}
