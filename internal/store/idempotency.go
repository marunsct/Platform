// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// StoredResponse is a response kept for an idempotency key.
type StoredResponse struct {
	Status      int
	Body        []byte
	ContentType string
	// Withheld: the response held a one-time secret, so only its status was kept and it cannot be replayed.
	Withheld bool
}

var (
	// ErrIdempotencyInFlight: the first request with this key is still running.
	ErrIdempotencyInFlight = &InvalidError{Msg: "a request with this Idempotency-Key is still running; retry shortly"}
	// ErrIdempotencyMismatch: the key was used before for a different request.
	ErrIdempotencyMismatch = &InvalidError{Msg: "this Idempotency-Key was already used for a different request"}
	// ErrIdempotencyUnknown: the first request with this key did not record how it ended, and its lease is over.
	ErrIdempotencyUnknown = &InvalidError{Msg: "the first request with this Idempotency-Key ended without recording " +
		"a response, so it may or may not have taken effect. Check what it made, and if it has to run again, send it " +
		"with a new Idempotency-Key"}
)

// IdempotencyLease is how long a request without a recorded response counts as still running. It is longer than the
// longest an ordinary request may run; a caller whose requests may take longer passes its own lease.
const IdempotencyLease = 2 * time.Minute

// ClaimIdempotencyKey records that a request with this key is starting. It returns the stored response when the
// same request already completed, ErrIdempotencyInFlight when it is still running, ErrIdempotencyUnknown when it has
// had no response for longer than the lease (IdempotencyLease unless given), ErrIdempotencyMismatch when the key was
// used for something else, and (nil, nil) when the caller should run the request. A request is never run twice: a
// process that ended mid-request may have committed its change.
func (s *Store) ClaimIdempotencyKey(ctx context.Context, principal uuid.UUID, key string, requestHash []byte,
	lease ...time.Duration) (*StoredResponse, error) {
	abandonedAfter := IdempotencyLease
	if len(lease) > 0 {
		abandonedAfter = lease[0]
	}
	var out *StoredResponse
	err := s.tx(ctx, Scope{UserID: principal}, func(tx pgx.Tx) error {
		// keys live IdempotencyTTL: an expired one the purger has not deleted yet (PruneIdempotencyKeys) is replaced
		tag, err := tx.Exec(ctx, `INSERT INTO idempotency_key (principal, key, request_hash) VALUES ($1, $2, $3)
			ON CONFLICT (principal, key) DO UPDATE SET request_hash = EXCLUDED.request_hash, status = NULL,
				response = NULL, content_type = NULL, replayable = true, created_at = now()
			WHERE idempotency_key.created_at < now() - make_interval(secs => $4)`,
			principal, key, requestHash, IdempotencyTTL.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			return nil
		}
		var hash, body []byte
		var status *int
		var ctype *string
		var replayable, abandoned bool
		// the age is taken by the database's clock, which stamped the claim
		if err := tx.QueryRow(ctx, `SELECT request_hash, status, response, content_type, replayable,
			created_at <= now() - make_interval(secs => $3) FROM idempotency_key WHERE principal = $1 AND key = $2`,
			principal, key, abandonedAfter.Seconds()).
			Scan(&hash, &status, &body, &ctype, &replayable, &abandoned); err != nil {
			return mapErr(err)
		}
		switch {
		case !bytes.Equal(hash, requestHash):
			return ErrIdempotencyMismatch
		case status == nil && abandoned:
			return ErrIdempotencyUnknown
		case status == nil:
			return ErrIdempotencyInFlight
		}
		out = &StoredResponse{Status: *status, Body: body, Withheld: !replayable}
		if ctype != nil {
			out.ContentType = *ctype
		}
		return nil
	})
	return out, err
}

// CompleteIdempotencyKey stores the response for replays. A Withheld response stores its status alone: the body is
// never written.
func (s *Store) CompleteIdempotencyKey(ctx context.Context, principal uuid.UUID, key string, r StoredResponse) error {
	if r.Withheld {
		r.Body, r.ContentType = nil, ""
	}
	return s.tx(ctx, Scope{UserID: principal}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE idempotency_key SET status = $3, response = $4, content_type = $5, replayable = $6
			WHERE principal = $1 AND key = $2`, principal, key, r.Status, r.Body, r.ContentType, !r.Withheld)
		return err
	})
}

// IdempotencyTTL is how long a key is kept with its response (technical specification §2).
const IdempotencyTTL = 24 * time.Hour

// idempotencyPruneBatch is how many expired keys one statement deletes at most.
const idempotencyPruneBatch = 10000

// PruneIdempotencyKeys deletes the keys older than IdempotencyTTL, in batches (the lifecycle purger, each round). A
// claim replaces an expired key that is still there, so this only keeps the table small.
func (s *Store) PruneIdempotencyKeys(ctx context.Context) (int64, error) {
	var total int64
	for ctx.Err() == nil {
		var n int64
		err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `DELETE FROM idempotency_key WHERE ctid = ANY (ARRAY(
				SELECT ctid FROM idempotency_key WHERE created_at < now() - make_interval(secs => $1)
				ORDER BY created_at LIMIT $2))`, IdempotencyTTL.Seconds(), idempotencyPruneBatch)
			n = tag.RowsAffected()
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < idempotencyPruneBatch {
			break
		}
	}
	return total, ctx.Err()
}

// ReleaseIdempotencyKey forgets a key whose request failed on the server side, so the client can retry.
func (s *Store) ReleaseIdempotencyKey(ctx context.Context, principal uuid.UUID, key string) error {
	return s.tx(ctx, Scope{UserID: principal}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM idempotency_key WHERE principal = $1 AND key = $2 AND status IS NULL`,
			principal, key)
		return err
	})
}
