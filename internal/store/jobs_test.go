// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestJobRowSecurity: jobs are the installation's; a tenant's scope sees none.
func TestJobRowSecurity(t *testing.T) {
	st, pool := setup(t)
	op := ids.New()
	if _, err := st.CreateJob(store.WithActor(ctx, store.Actor{Kind: "operator", ID: op}), store.JobKeysRewrap, nil); err != nil {
		t.Fatal(err)
	}
	count := func(scope string) (n int) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', $1, true), set_config('matura.user_id', $2, true)`,
				scope, op.String()); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM job`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count("tenant"); n != 0 {
		t.Errorf("a tenant's scope sees %d jobs", n)
	}
	if n := count("operator"); n != 1 {
		t.Errorf("operator scope sees %d jobs, want 1", n)
	}
}

// TestJobLifecycle: a job is queued, claimed, beats, ends with its result and loses its request; one whose runner
// stopped is taken over, and after JobMaxAttempts starts it fails; ended jobs are pruned after JobRetention.
func TestJobLifecycle(t *testing.T) {
	st, pool := setup(t)
	alice, bob := ids.New(), ids.New()
	as := func(id uuid.UUID) context.Context {
		return store.WithActor(ctx, store.Actor{Kind: "operator", ID: id, Email: "a@op.test"})
	}
	if _, err := st.CreateJob(ctx, store.JobKeysRewrap, nil); err == nil {
		t.Fatal("a job without an actor")
	}
	j, err := st.CreateJob(as(alice), store.JobUsersImport, map[string]any{"users": []string{"x@acme.test"}})
	if err != nil || j.State != "queued" || string(j.Result) != "null" {
		t.Fatalf("create: %+v %v", j, err)
	}
	if _, err := st.GetJob(ctx, bob, j.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another's job: %v", err)
	}
	claimed, err := st.ClaimJob(ctx)
	if err != nil || claimed.ID != j.ID || claimed.State != "running" || claimed.Attempts != 1 ||
		claimed.Actor.ID != alice || claimed.Actor.Kind != "operator" || claimed.Actor.Email != "a@op.test" {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	var in map[string]any
	if err := json.Unmarshal(claimed.Input, &in); err != nil || in["users"] == nil {
		t.Fatalf("input: %s %v", claimed.Input, err)
	}
	if _, err := st.ClaimJob(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a running job claimed twice: %v", err)
	}
	if err := st.JobHeartbeat(ctx, j.ID, store.JobProgress{Done: 1, Total: 2}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetJob(ctx, alice, j.ID); err != nil || got.Progress != (store.JobProgress{Done: 1, Total: 2}) {
		t.Fatalf("progress: %+v %v", got, err)
	}
	if err := st.FinishJob(ctx, j.ID, store.JobProgress{Done: 2, Total: 2}, map[string]int{"created": 1}, ""); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob(ctx, alice, j.ID)
	if err != nil || got.State != "succeeded" || string(got.Result) != `{"created": 1}` || got.FinishedAt == nil ||
		got.ExpiresAt == nil || got.ExpiresAt.Sub(*got.FinishedAt) != store.JobRetention {
		t.Fatalf("finished: %+v %s %v", got, got.Result, err)
	}
	var input *string
	if err := operatorRow(pool, `SELECT input::text FROM job WHERE id = '`+j.ID.String()+`'`, &input); err != nil || input != nil {
		t.Fatalf("the request was kept: %v %v", input, err)
	}

	// a runner that stops writing its heartbeat is taken over, until the job has been started JobMaxAttempts times
	stuck, err := st.CreateJob(as(bob), store.JobKeysRewrap, nil)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= store.JobMaxAttempts; attempt++ {
		c, err := st.ClaimJob(ctx)
		if err != nil || c.ID != stuck.ID || c.Attempts != attempt {
			t.Fatalf("attempt %d: %+v %v", attempt, c, err)
		}
		staleHeartbeat(t, pool, stuck.ID)
	}
	if _, err := st.ClaimJob(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after the last attempt: %v", err)
	}
	if got, err := st.GetJob(ctx, bob, stuck.ID); err != nil || got.State != "failed" || got.Error == nil {
		t.Fatalf("given up: %+v %v", got, err)
	}

	// a job put back by its runner is claimed again at once
	again, err := st.CreateJob(as(bob), store.JobKeysRewrap, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimJob(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.RequeueJob(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if c, err := st.ClaimJob(ctx); err != nil || c.ID != again.ID || c.Attempts != 2 {
		t.Fatalf("requeued: %+v %v", c, err)
	}
	if err := st.FinishJob(ctx, again.ID, store.JobProgress{}, nil, "the key service refused"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetJob(ctx, bob, again.ID); got.State != "failed" || *got.Error != "the key service refused" ||
		string(got.Result) != "null" {
		t.Fatalf("failed: %+v", got)
	}

	// a page at a time, newest first, one requester's only
	mine, next, err := st.ListJobs(ctx, bob, store.Page{Limit: 1})
	if err != nil || len(mine) != 1 || mine[0].ID != again.ID || next == "" {
		t.Fatalf("first page: %v %v %v", mine, next, err)
	}
	if rest, next, err := st.ListJobs(ctx, bob, store.Page{Limit: 1, Cursor: next}); err != nil || len(rest) != 1 ||
		rest[0].ID != stuck.ID || next != "" {
		t.Fatalf("second page: %v %v %v", rest, next, err)
	}

	// pruned once expired
	if err := operatorExec(pool, `UPDATE job SET expires_at = now() - interval '1 second' WHERE id = '`+j.ID.String()+`'`); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneJobs(ctx); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	if _, err := st.GetJob(ctx, alice, j.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after pruning: %v", err)
	}
}

func staleHeartbeat(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	if err := operatorExec(pool, `UPDATE job SET heartbeat_at = now() - interval '1 hour' WHERE id = '`+id.String()+`'`); err != nil {
		t.Fatal(err)
	}
}

// operatorExec runs a statement in operator scope.
func operatorExec(pool *pgxpool.Pool, sql string) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql)
		return err
	})
}
