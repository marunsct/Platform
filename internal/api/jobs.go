// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

// Jobs (docs/review/2026-11-29-backend.md A6): POST /admin/v1/users:import and POST /admin/v1/keys:rewrap sent with
// "Prefer: respond-async" (RFC 7240) answer 202 with a job instead of doing the work in the request, whose answer a cut
// connection or a restarted replica would lose. One replica, the jobs leader, runs the jobs one at a time; the operator
// who started one follows it with GET /admin/v1/jobs/{id}, which ends with what the call would have answered. Without
// the preference both calls answer as before, in the request.

// jobsLock is the advisory lock (store.TryLeader) of the replica that runs the jobs.
const jobsLock = 7351098

const (
	// jobPoll is how often the leader looks for a job when none was waiting.
	jobPoll = 2 * time.Second
	// jobBeat is how often a running job's heartbeat and progress are written: well within store.JobStale.
	jobBeat = 15 * time.Second
	// jobPruneEvery is how often the jobs that ended more than store.JobRetention ago are deleted.
	jobPruneEvery = time.Hour
)

// respondAsync says whether the request prefers a job to waiting (RFC 7240: Prefer: respond-async).
func respondAsync(r *http.Request) bool {
	for _, h := range r.Header.Values("Prefer") {
		for _, pref := range strings.Split(h, ",") {
			name, _, _ := strings.Cut(pref, ";")
			name, _, _ = strings.Cut(name, "=")
			if strings.EqualFold(strings.TrimSpace(name), "respond-async") {
				return true
			}
		}
	}
	return false
}

// startJob queues a job of kind with its input and answers 202 with it.
func (s *Server) startJob(w http.ResponseWriter, r *http.Request, kind string, input any) {
	j, err := s.store.CreateJob(r.Context(), kind, input)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.wakeJobs()
	w.Header().Set("Location", "/admin/v1/jobs/"+j.ID.String())
	w.Header().Set("Preference-Applied", "respond-async")
	writeJSON(w, http.StatusAccepted, j)
}

// jobRequester is whom the caller's jobs belong to: the operator's account, or the operator token.
func jobRequester(r *http.Request) uuid.UUID {
	p := principalFrom(r.Context())
	if p.OperatorTokenID != uuid.Nil {
		return p.OperatorTokenID
	}
	return p.UserID
}

// GET /admin/v1/jobs/{id}: a job the caller started. Another's answers 404.
func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	j, err := s.store.GetJob(r.Context(), jobRequester(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // an import's result names people
	writeJSON(w, http.StatusOK, j)
}

// GET /admin/v1/jobs: the jobs the caller started, newest first (the list convention).
func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	out, next, err := s.store.ListJobs(r.Context(), jobRequester(r), page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, listPage(out, next))
}

// jobsWake is how a replica that queued a job tells its own runner, so that a job started on the leader begins at once
// rather than at the next poll.
type jobsWake struct {
	once sync.Once
	ch   chan struct{}
}

func (s *Server) jobsWakeCh() chan struct{} {
	s.jobsWake.once.Do(func() { s.jobsWake.ch = make(chan struct{}, 1) })
	return s.jobsWake.ch
}

func (s *Server) wakeJobs() {
	select {
	case s.jobsWakeCh() <- struct{}{}:
	default:
	}
}

// RunJobs runs the jobs until ctx ends, on the replica that holds the jobs lock.
func (s *Server) RunJobs(ctx context.Context) {
	stats.Standing(stats.Jobs)
	for ctx.Err() == nil {
		lctx, release, ok, err := s.store.TryLeader(ctx, jobsLock)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("jobs: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.Jobs)
			s.leadJobs(lctx)
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Server) leadJobs(ctx context.Context) {
	var pruned time.Time
	for ctx.Err() == nil {
		var err error
		if time.Since(pruned) > jobPruneEvery {
			if _, err = s.store.PruneJobs(ctx); err == nil {
				pruned = time.Now()
			}
		}
		ran := false
		if err == nil {
			ran, err = s.RunOneJob(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		stats.Round(stats.Jobs, err)
		if err != nil {
			s.log.Warn("jobs: a round failed", "err", err)
		}
		if ran && err == nil {
			continue // another may be waiting
		}
		select {
		case <-ctx.Done():
		case <-s.jobsWakeCh():
		case <-time.After(jobPoll):
		}
	}
}

// RunOneJob runs the oldest waiting job, if there is one, and says whether there was. Its error is the runner's (the
// database), not the job's: a job that fails is recorded as failed.
func (s *Server) RunOneJob(ctx context.Context) (bool, error) {
	j, err := s.store.ClaimJob(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	jctx := store.WithActor(ctx, j.Actor)
	var mu sync.Mutex
	progress := store.JobProgress{}
	report := func(done, total int) {
		mu.Lock()
		progress = store.JobProgress{Done: done, Total: total}
		mu.Unlock()
	}
	current := func() store.JobProgress {
		mu.Lock()
		defer mu.Unlock()
		return progress
	}
	// the heartbeat, with the progress, while the work goes on
	beating := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(jobBeat)
		defer t.Stop()
		for {
			select {
			case <-beating:
				return
			case <-t.C:
				if err := s.store.JobHeartbeat(ctx, j.ID, current()); err != nil && ctx.Err() == nil {
					s.log.Warn("jobs: heartbeat not written", "job", j.ID, "err", err)
				}
			}
		}
	}()
	result, failure := s.doJob(jctx, j, report)
	close(beating)
	<-stopped
	// written even as maturad stops: the job is put back for the next runner, or its end recorded
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return true, s.store.RequeueJob(wctx, j.ID)
	}
	if failure != "" {
		s.log.Warn("jobs: a job failed", "job", j.ID, "kind", j.Kind, "err", failure)
	}
	return true, s.store.FinishJob(wctx, j.ID, current(), result, failure)
}

// doJob does a job's work: its result, or why it failed.
func (s *Server) doJob(ctx context.Context, j store.Job, progress func(done, total int)) (any, string) {
	switch j.Kind {
	case store.JobUsersImport:
		var in importRequest
		if err := json.Unmarshal(j.Input, &in); err != nil {
			return nil, "the job's request cannot be read: " + err.Error()
		}
		if s.kc == nil {
			return nil, "this installation has not configured Keycloak's admin API (MATURA_KEYCLOAK_CLIENT_SECRET)"
		}
		self := uuid.Nil // the operator's own account joins only tenants it owns (store.ImportSelf)
		if j.Actor.Kind == "operator" || j.Actor.Kind == "user" {
			self = j.Actor.ID
		}
		return s.runImport(ctx, self, in, progress), ""
	case store.JobKeysRewrap:
		if s.ring == nil {
			return nil, "this server's keys cannot be rewrapped"
		}
		res, err := s.runRewrap(ctx, progress)
		if err != nil {
			return nil, errorMessage(err)
		}
		return res, ""
	}
	return nil, fmt.Sprintf("no job of kind %q is known to this maturad", j.Kind)
}
