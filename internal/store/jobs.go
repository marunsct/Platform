// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Jobs: operators' long work, run by the jobs leader (internal/api/jobs.go) rather than in the request that asked for
// it, so that its result outlives the connection and the replica (docs/review/2026-11-29-backend.md A6). All of it is
// the installation's, in operator scope.

// The kinds of job.
const (
	JobUsersImport = "users.import"
	JobKeysRewrap  = "keys.rewrap"
)

const (
	// JobRetention is how long a job, and the result it holds, is kept after it ended.
	JobRetention = 24 * time.Hour
	// JobStale is how long a running job may go without a heartbeat before another runner takes it over.
	JobStale = 2 * time.Minute
	// JobMaxAttempts is how many times a job is started: one whose runner stopped (a replica restarted) is started
	// again, until it has been started this often.
	JobMaxAttempts = 3
)

// Job is one piece of long work as GET /admin/v1/jobs/{id} shows it.
type Job struct {
	ID         uuid.UUID       `json:"id"`
	Kind       string          `json:"kind"`
	State      string          `json:"state"` // queued, running, succeeded or failed
	Progress   JobProgress     `json:"progress"`
	Result     json.RawMessage `json:"result"` // what the call answers when it is not a job; null until it succeeded
	Error      *string         `json:"error"`
	Attempts   int             `json:"attempts"`
	CreatedAt  time.Time       `json:"created_at"`
	StartedAt  *time.Time      `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at"`
	ExpiresAt  *time.Time      `json:"expires_at"`

	// for the runner, never shown
	Actor Actor           `json:"-"`
	Input json.RawMessage `json:"-"`
}

// JobProgress is how much of a job is done, in units of its kind: people for an import (each counted when their
// account is done, and again when their memberships are), stored secrets for a rewrap.
type JobProgress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

const jobCols = `id, kind, state, done, total, result, error, attempts, created_at, started_at, finished_at, expires_at`

func scanJob(row pgx.Row) (Job, error) {
	var j Job
	var result []byte
	err := row.Scan(&j.ID, &j.Kind, &j.State, &j.Progress.Done, &j.Progress.Total, &result, &j.Error, &j.Attempts,
		&j.CreatedAt, &j.StartedAt, &j.FinishedAt, &j.ExpiresAt)
	if err != nil {
		return j, mapErr(err)
	}
	j.Result = json.RawMessage("null")
	if len(result) > 0 {
		j.Result = result
	}
	return j, nil
}

// jobActor is what a job keeps of who started it, to do the work in their name.
type jobActor struct {
	Kind      string    `json:"kind"`
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
}

// CreateJob queues a job of kind with its input, started by the context's actor (who alone sees it).
func (s *Store) CreateJob(ctx context.Context, kind string, input any) (Job, error) {
	a := ActorFrom(ctx)
	if a.ID == uuid.Nil {
		return Job{}, fmt.Errorf("a job needs the operator or token that starts it")
	}
	in, err := json.Marshal(input)
	if err != nil {
		return Job{}, err
	}
	actor, err := json.Marshal(jobActor{Kind: a.Kind, ID: a.ID, Email: a.Email, RequestID: a.RequestID})
	if err != nil {
		return Job{}, err
	}
	var out Job
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = scanJob(tx.QueryRow(ctx, `INSERT INTO job (id, kind, actor, requested_by, input)
			VALUES ($1, $2, $3, $4, $5) RETURNING `+jobCols, ids.New(), kind, actor, a.ID, in))
		return err
	})
	return out, err
}

// GetJob returns a job its requester (an operator's user id, or an operator token's id) started; ErrNotFound for any
// other.
func (s *Store) GetJob(ctx context.Context, requester, id uuid.UUID) (Job, error) {
	var out Job
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = scanJob(tx.QueryRow(ctx, `SELECT `+jobCols+` FROM job WHERE id = $1 AND requested_by = $2`, id,
			requester))
		return err
	})
	return out, err
}

// ListJobs lists the jobs requester started, newest first, a page at a time.
func (s *Store) ListJobs(ctx context.Context, requester uuid.UUID, p Page) (out []Job, next string, err error) {
	after, err := p.after("jobs", "tu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+jobCols+` FROM job WHERE requested_by = $1
				AND ($2 OR (created_at, id) < ($3, $4::uuid))
			ORDER BY created_at DESC, id DESC LIMIT $5`, requester, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Job, error) { return scanJob(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "jobs", func(j Job) []string { return []string{timeKey(j.CreatedAt), j.ID.String()} })
	return out, next, nil
}

// errJobStopped is the error of a job that was started JobMaxAttempts times and never ended.
var errJobStopped = errors.New("the job was started " + fmt.Sprint(JobMaxAttempts) + " times and stopped each time " +
	"before it ended (its replica restarted or lost the jobs lock); start it again")

// ClaimJob takes the oldest job that is waiting: one queued, or one running whose runner stopped writing its heartbeat.
// It marks it running and returns it with its input and the actor to run it as; ErrNotFound when none waits. A job
// started JobMaxAttempts times already fails instead.
func (s *Store) ClaimJob(ctx context.Context) (Job, error) {
	var out Job
	found := false
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		for {
			var id uuid.UUID
			var attempts int
			err := tx.QueryRow(ctx, `SELECT id, attempts FROM job WHERE state = 'queued'
					OR (state = 'running' AND heartbeat_at < now() - make_interval(secs => $1))
				ORDER BY created_at, id LIMIT 1 FOR UPDATE SKIP LOCKED`, JobStale.Seconds()).Scan(&id, &attempts)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // what failed above is kept
			}
			if err != nil {
				return err
			}
			if attempts >= JobMaxAttempts {
				if _, err := tx.Exec(ctx, `UPDATE job SET state = 'failed', error = $2, input = NULL,
					finished_at = now(), expires_at = now() + make_interval(secs => $3) WHERE id = $1`, id,
					errJobStopped.Error(), JobRetention.Seconds()); err != nil {
					return err
				}
				continue
			}
			var actor, input []byte
			row := tx.QueryRow(ctx, `UPDATE job SET state = 'running', attempts = attempts + 1, done = 0,
				started_at = coalesce(started_at, now()), heartbeat_at = now() WHERE id = $1
				RETURNING `+jobCols+`, actor, input`, id)
			var result []byte
			j := Job{}
			if err := row.Scan(&j.ID, &j.Kind, &j.State, &j.Progress.Done, &j.Progress.Total, &result, &j.Error,
				&j.Attempts, &j.CreatedAt, &j.StartedAt, &j.FinishedAt, &j.ExpiresAt, &actor, &input); err != nil {
				return err
			}
			var a jobActor
			if err := json.Unmarshal(actor, &a); err != nil {
				return err
			}
			j.Actor = Actor{Kind: a.Kind, ID: a.ID, Email: a.Email, RequestID: a.RequestID}
			j.Input, j.Result = input, json.RawMessage("null")
			out, found = j, true
			return nil
		}
	})
	if err == nil && !found {
		err = ErrNotFound
	}
	return out, err
}

// JobHeartbeat records that a running job is still being worked on, and how far it got.
func (s *Store) JobHeartbeat(ctx context.Context, id uuid.UUID, p JobProgress) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE job SET heartbeat_at = now(), done = $2, total = $3
			WHERE id = $1 AND state = 'running'`, id, p.Done, p.Total)
		return err
	})
}

// FinishJob ends a running job: with its result, or with failure's message when failure is not "". The request it
// held is cleared, and the job is kept for JobRetention.
func (s *Store) FinishJob(ctx context.Context, id uuid.UUID, p JobProgress, result any, failure string) error {
	state, out := "succeeded", []byte(nil)
	if failure != "" {
		state = "failed"
	} else {
		var err error
		if out, err = json.Marshal(result); err != nil {
			return err
		}
	}
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE job SET state = $2, result = $3, error = nullif($4, ''), input = NULL,
			done = $5, total = $6, finished_at = now(), expires_at = now() + make_interval(secs => $7)
			WHERE id = $1 AND state = 'running'`, id, state, out, failure, p.Done, p.Total, JobRetention.Seconds())
		return err
	})
}

// RequeueJob puts a running job back in the queue: its runner stops before it ended (maturad shuts down, or the jobs
// lock was lost), and the next runner starts it again.
func (s *Store) RequeueJob(ctx context.Context, id uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE job SET state = 'queued', heartbeat_at = NULL WHERE id = $1 AND state = 'running'`,
			id)
		return err
	})
}

// PruneJobs deletes the jobs that ended more than JobRetention ago, and says how many.
func (s *Store) PruneJobs(ctx context.Context) (int64, error) {
	var n int64
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM job WHERE expires_at < now()`)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}
