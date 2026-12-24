// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
)

// Erasing a person by the data map, as the agent beside the app (ADR 0012 §23, package W11). maturad lists the erase
// runs of the app's service that are due (a person was erased, and the map says delete.by: agent); the agent runs each
// with the map maturad holds and its own database login, one direct connection per run, and sends the engine's report.
// It logs codes and the run's id, never the person's id.

// agentErasure is one erase run maturad asks the agent to run.
type agentErasure struct {
	RunID    uuid.UUID `json:"run_id"`
	TenantID uuid.UUID `json:"tenant_id"`
	// Shared: clear the person's rows of the shared tables of people only; the run names no organisation (ADR 0012
	// §23.7)
	Shared   bool      `json:"shared"`
	Service  string    `json:"service"`
	PersonID uuid.UUID `json:"person_id"`
}

func (c *agentClient) erasures(ctx context.Context) ([]agentErasure, error) {
	var out struct {
		Items []agentErasure `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/data/erasures", nil, nil, &out)
	return out.Items, err
}

func (c *agentClient) erasureReport(ctx context.Context, run uuid.UUID, r datamap.Report) error {
	return c.do(ctx, http.MethodPost, "/data/erasures/"+url.PathEscape(run.String())+":report", nil,
		struct {
			Report datamap.Report `json:"report"`
		}{r}, nil)
}

// eraseDue runs the erase runs maturad lists as due, one after the other, and returns how many did not end erased.
func (a *agent) eraseDue(ctx context.Context, stdout io.Writer) int {
	items, err := a.api.erasures(ctx)
	var ae *apiError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return 0 // a maturad from before erasures by the map: nothing to run
	case err != nil:
		a.log.Error("cannot list the erasures to run", "error", errorCode(err))
		return 1
	}
	failed := 0
	for _, e := range items {
		if ctx.Err() != nil {
			break
		}
		if a.o.service != "" && e.Service != a.o.service {
			continue
		}
		a.alive()
		if err := a.erase(ctx, e, stdout); err != nil {
			failed++
		}
	}
	return failed
}

// erase runs one erase run and sends its report; a dry run counts and prints, and sends nothing.
func (a *agent) erase(ctx context.Context, e agentErasure, stdout io.Writer) error {
	log := a.log.With("organisation", e.TenantID.String(), "erasure", e.RunID.String())
	fail := func(step, code string) error {
		log.Error("the erasure did not finish; maturad lists it again later", "step", step, "code", code)
		a.count("erase-failed")
		return stepError{step, code}
	}
	if (e.TenantID == uuid.Nil) != e.Shared || e.PersonID == uuid.Nil {
		return fail("list", "incomplete")
	}
	reportTenant := e.TenantID.String()
	if e.Shared {
		reportTenant = "" // a run of the shared rows only names no organisation
	}
	service := e.Service
	views, err := a.api.maps(ctx)
	if err != nil {
		return fail("map", errorCode(err))
	}
	mv, code := pickAgentMap(views, &service)
	if code != "" || service != e.Service {
		if code == "" {
			code = "other-service"
		}
		return fail("map", code)
	}
	var mp datamap.Map
	if err := json.Unmarshal(mv.Map, &mp); err != nil {
		return fail("map", "unreadable")
	}
	if mp.Hash() != mv.Hash || (a.o.localHash != "" && a.o.localHash != mv.Hash) {
		return fail("map", "hash-mismatch")
	}
	conn, err := a.connect(ctx)
	if err != nil {
		var ce connectError
		if errors.As(err, &ce) {
			return fail("database", ce.code)
		}
		return fail("database", "no-address")
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var pid int32
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		return fail("database", errorCode(err))
	}
	if uint32(pid) != conn.PgConn().PID() {
		return fail("database", "pooler")
	}
	plan, err := datamap.Compile(ctx, conn, mp, datamap.Login(a.o.login))
	var inv *datamap.InvalidError
	if errors.As(err, &inv) {
		// a map this build's rules refuse (one applied by an older maturad that erases a shared table's rows by
		// deleting them): no pass can run it until the manifest is corrected and approved again. maturad is told, so
		// that the run is held where operators see it, instead of being tried in silence at every pass
		if !a.o.dry {
			now := time.Now().UTC()
			rep := datamap.Report{Format: datamap.ReportFormat, Kind: datamap.KindErase, Result: datamap.ResultFailed,
				App: a.o.app, Service: service, TenantID: reportTenant,
				Map:    datamap.MapInfo{Hash: mv.Hash, Version: 1, Tables: len(mp.Tables), By: mp.Delete.By},
				Runner: datamap.RunnerInfo{By: "agent"}, StartedAt: now, FinishedAt: now,
				Tables: []datamap.TableReport{}, Findings: []datamap.Finding{},
				Error: &datamap.RunError{Code: "map-invalid"}}
			if serr := a.api.erasureReport(ctx, e.RunID, rep); serr != nil {
				return fail("report", errorCode(serr))
			}
		}
		return fail("plan", "map-invalid")
	}
	if err != nil {
		return fail("plan", errorCode(err))
	}
	plan.App, plan.Service = a.o.app, service
	if code := loginTooPowerful(plan); code != "" {
		return fail("database", code)
	}
	opts := datamap.Options{Runner: "agent", StatementTimeout: a.o.statement, Batch: a.o.batch, Pause: a.o.pause,
		Budget: a.o.budget}
	if !e.Shared {
		opts.Sample = a.sample(ctx, e.TenantID)
	}
	if a.o.pause == 0 {
		opts.Pause = -1
	}
	// earlier counts are evidence only for the same map and database role, and for this run
	key := mv.Hash + " " + plan.Who.Name
	opts.Before = a.loadBefore(e.RunID, key)
	opts.Progress = func(r datamap.Report) error { a.alive(); a.saveBefore(e.RunID, key, r); return nil }
	if a.o.dry {
		var rep datamap.Report
		var err error
		if e.Shared {
			rep, err = plan.EraseSharedDryRun(ctx, conn, e.PersonID, opts)
		} else {
			rep, err = plan.EraseDryRun(ctx, conn, e.TenantID, e.PersonID, opts)
		}
		printReport(stdout, rep)
		a.count("erase-dry-run")
		if err != nil {
			return stepError{"dry-run", rep.Result}
		}
		return nil
	}
	if !plan.CanErase() {
		var codes []string
		for _, f := range plan.Findings {
			if f.Erasing == datamap.EffectFails || f.Counting == datamap.EffectFails {
				codes = append(codes, f.Code)
			}
		}
		log.Error("the plan cannot erase", "findings", strings.Join(slices.Compact(slices.Sorted(slices.Values(codes))), ","))
	}
	var rep datamap.Report
	for ctx.Err() == nil {
		if e.Shared {
			rep, err = plan.ErasePersonShared(ctx, conn, e.PersonID, datamap.ConfirmErasingShared(e.PersonID), opts)
		} else {
			rep, err = plan.ErasePerson(ctx, conn, e.TenantID, e.PersonID, datamap.ConfirmErasing(e.TenantID,
				e.PersonID), opts)
		}
		a.saveBefore(e.RunID, key, rep)
		if errors.Is(err, datamap.ErrUnfinished) {
			opts.Before = a.loadBefore(e.RunID, key)
			continue
		}
		break
	}
	if ctx.Err() != nil && rep.Result == datamap.ResultRunning {
		return fail("erase", "interrupted")
	}
	// the report goes to maturad whatever it says: an erasure that did not end is held there, and listed again
	if serr := a.api.erasureReport(ctx, e.RunID, rep); serr != nil {
		return fail("report", errorCode(serr))
	}
	if err != nil {
		code := rep.Result
		if rep.Error != nil {
			code = rep.Error.Code
		}
		return fail("erase", code)
	}
	a.dropBefore(e.RunID)
	a.count("erased")
	log.Info("erased and reported", "deleted", rep.Totals.Deleted, "cleared", rep.Totals.Cleared, "map", mv.Hash)
	return nil
}
