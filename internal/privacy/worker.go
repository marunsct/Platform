// SPDX-License-Identifier: Apache-2.0

// Package privacy runs maturad's data-protection background work (TS17, technical specification §14): it builds
// tenant export bundles, clears expired ones, purges audit events past each tenant's retention, verifies the
// audit chains a little at a time (§13), and deletes the sign-in accounts of erased users in the identity provider,
// trying again until it has.
package privacy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

const lockKey = 7351008

// Worker runs on every maturad replica; an advisory lock makes exactly one of them active.
type Worker struct {
	Store      *store.Store
	Log        *slog.Logger
	Interval   time.Duration // between export rounds; default 2 s
	PurgeEvery time.Duration // between retention runs; default 1 h
	// audit verification: how long it may take of each round (default 2 s), how long a chain checked to its head is
	// left alone (default 5 min), and how often a chain is checked again from its anchor (default 7 days)
	VerifyBudget time.Duration
	VerifyEvery  time.Duration
	FullEvery    time.Duration
	// Directory is where erased users' sign-in accounts are deleted; nil when Keycloak is not configured.
	Directory   Directory
	lastPurgeAt time.Time
}

// Directory deletes a user's sign-in account. An account that is already gone is not an error.
type Directory interface {
	DeleteUser(ctx context.Context, id uuid.UUID) error
}

func (w *Worker) defaults() {
	if w.Interval == 0 {
		w.Interval = 2 * time.Second
	}
	if w.PurgeEvery == 0 {
		w.PurgeEvery = time.Hour
	}
	if w.VerifyBudget == 0 {
		w.VerifyBudget = 2 * time.Second
	}
	if w.VerifyEvery == 0 {
		w.VerifyEvery = 5 * time.Minute
	}
	if w.FullEvery == 0 {
		w.FullEvery = 7 * 24 * time.Hour
	}
	if w.Log == nil {
		w.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// Run loops until ctx ends, taking over when the active replica goes away.
func (w *Worker) Run(ctx context.Context) {
	w.defaults()
	stats.Standing(stats.Privacy)
	for ctx.Err() == nil {
		lctx, release, ok, err := w.Store.TryLeader(ctx, lockKey)
		if err != nil && ctx.Err() == nil {
			w.Log.Warn("privacy worker: leader check failed", "err", err)
		}
		if ok {
			done := stats.Leading(stats.Privacy)
			w.lead(lctx)
			done()
			release()
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (w *Worker) lead(ctx context.Context) {
	// beside the rest: an identity provider that does not answer holds up nothing else
	var deletions sync.WaitGroup
	defer stats.Idle(stats.DirectoryDeletions) // after the loop has ended
	defer deletions.Wait()
	deletions.Add(1)
	go func() {
		defer deletions.Done()
		for {
			err := w.DirectoryDeletions(ctx)
			if ctx.Err() == nil {
				if w.Directory != nil { // without one the queue waits, and nothing was done
					stats.Round(stats.DirectoryDeletions, err)
				}
				if err != nil {
					w.Log.Warn("privacy worker: deleting sign-in accounts failed", "err", err)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.Interval):
			}
		}
	}()
	tick := time.NewTicker(w.Interval)
	defer tick.Stop()
	for {
		var failed []error // of this round's steps: one that fails does not hold up the others
		step := func(what string, err error) {
			if err != nil && ctx.Err() == nil {
				failed = append(failed, err)
				w.Log.Warn("privacy worker: "+what+" failed", "err", err)
			}
		}
		step("export round", w.Exports(ctx))
		if time.Since(w.lastPurgeAt) >= w.PurgeEvery {
			_, err := w.Purge(ctx)
			step("retention run", err)
			step("assistant retention run", w.Assistant(ctx))
			w.lastPurgeAt = time.Now()
		}
		step("audit verification", w.Verify(ctx))
		if ctx.Err() == nil {
			stats.Round(stats.Privacy, errors.Join(failed...))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

const (
	directoryBatch   = 50
	directoryTimeout = 15 * time.Second
	// directoryGiveWay ends a round after this many failures in a row: the identity provider is likely not answering
	directoryGiveWay = 3
)

// DirectoryDeletions deletes the sign-in accounts whose deletion is due. A failure is recorded and tried again later
// (store.DirectoryDeletionFailed). Without a Directory the queue waits.
func (w *Worker) DirectoryDeletions(ctx context.Context) error {
	w.defaults()
	if w.Directory == nil {
		return nil
	}
	due, err := w.Store.DueDirectoryDeletions(ctx, directoryBatch)
	if err != nil {
		return err
	}
	failures := 0
	for _, id := range due {
		dctx, cancel := context.WithTimeout(ctx, directoryTimeout)
		err := w.Directory.DeleteUser(dctx, id)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			failures = 0
			if err := w.Store.DirectoryDeletionDone(ctx, id); err != nil {
				return err
			}
			w.Log.Info("sign-in account deleted in the identity provider", "user", id)
			continue
		}
		w.Log.Warn("deleting a sign-in account in the identity provider failed; it will be tried again", "user", id,
			"err", err)
		if err := w.Store.DirectoryDeletionFailed(ctx, id, err.Error()); err != nil {
			return err
		}
		if failures++; failures == directoryGiveWay {
			break
		}
	}
	return nil
}

// Exports builds every queued export and clears expired bundles.
func (w *Worker) Exports(ctx context.Context) error {
	w.defaults()
	for ctx.Err() == nil {
		e, err := w.Store.ClaimExport(ctx)
		if errors.Is(err, store.ErrNotFound) {
			break
		}
		if err != nil {
			return err
		}
		if e.Attempts > store.MaxExportAttempts {
			w.Log.Error("tenant export given up on", "tenant", e.TenantID, "export", e.ID)
			if _, err := w.Store.FailExport(ctx, e, fmt.Sprintf("the export did not finish in %d attempts; ask your "+
				"operator", store.MaxExportAttempts)); err != nil {
				return err
			}
			continue
		}
		bundle, err := w.Store.BuildTenantBundle(ctx, e.TenantID, e.ID)
		if err != nil {
			w.Log.Error("tenant export failed", "tenant", e.TenantID, "export", e.ID, "err", err)
			reason := "the export could not be built; try again or ask your operator"
			if errors.Is(err, store.ErrExportTooLarge) {
				reason = err.Error()
			}
			if _, ferr := w.Store.FailExport(ctx, e, reason); ferr != nil {
				return ferr
			}
			continue
		}
		if _, err := w.Store.FinishExport(ctx, e, bundle); err != nil {
			return err
		}
	}
	_, err := w.Store.ExpireExports(ctx)
	return err
}

// Verify goes on with the verification of the audit chains for one round's budget and logs every broken chain it
// came across.
func (w *Worker) Verify(ctx context.Context) error {
	w.defaults()
	broken, err := w.Store.VerifyAuditChains(ctx, store.AuditCheck{Budget: w.VerifyBudget, Every: w.VerifyEvery,
		Full: w.FullEvery})
	for _, c := range broken {
		w.Log.Error("audit chain is broken: history was changed outside maturad", "chain", c.Chain,
			"seq", c.FirstBreak.Seq, "reason", c.FirstBreak.Reason)
	}
	return err
}

// Purge applies every tenant's audit retention and returns what it removed.
func (w *Worker) Purge(ctx context.Context) ([]store.Purge, error) {
	w.defaults()
	tenants, err := w.Store.AuditTenants(ctx)
	if err != nil {
		return nil, err
	}
	var out []store.Purge
	for _, tid := range tenants {
		p, err := w.Store.PurgeAudit(ctx, tid)
		if err != nil {
			w.Log.Error("audit retention failed", "tenant", tid, "err", err)
			continue
		}
		if p.Purged > 0 {
			w.Log.Info("audit retention purged events", "tenant", tid, "purged", p.Purged, "anchor_seq", p.AnchorSeq)
			out = append(out, p)
		}
	}
	return out, ctx.Err()
}
