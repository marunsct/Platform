// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/version"
)

// Matura erases a person inside an app (ADR 0012 §23, package W11): a turn of the erasure of one person's rows of one
// organisation in an app's database, for a service whose data map says delete.by: matura. It is a deletion turn in
// small: one connection of its own, straight to the database, with the registered delete login or the owner login of
// the app's shared database, the approved map, a time budget, and the connection closed afterwards.

// nextErase takes the next turn of an erasure by Matura that is due, and says whether there was one.
func (p *Provisioner) nextErase(ctx context.Context) (bool, error) {
	j, err := p.Store.NextEraseJob(ctx, p.Keys, p.deleteLease())
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// not while the organisation's login is being changed
	free, err := p.lanes.wait(ctx, j.TenantID)
	if err != nil {
		return false, err
	}
	defer free()
	jctx, cancel := context.WithTimeout(ctx, p.deleteLimit())
	defer cancel()
	var mu sync.Mutex
	last := time.Now()
	progress := func(r datamap.Report) error {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(last) < progressEvery {
			return nil
		}
		last = time.Now()
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		r.Runner.LoginID = j.LoginID
		return p.Store.EraseProgress(pctx, j.RunID, r)
	}
	rep, detail := runEraseJob(jctx, j, p.deleteBudget(), p.deleteStatement(), progress)
	rep.Runner.LoginID = j.LoginID
	if rep.Result != datamap.ResultErased && rep.Result != datamap.ResultRunning &&
		rep.Result != store.ResultSuperseded && rep.Result != store.ResultNothingToErase {
		// codes only, and no person: the run names them, the log does not
		code, table, sqlstate := "", "", ""
		if rep.Error != nil {
			code, table, sqlstate = rep.Error.Code, rep.Error.Table, rep.Error.SQLState
		}
		p.Log.Warn("erasing a person's data in an app stopped", "app", j.AppSlug, "service", j.Service,
			"tenant", j.TenantID, "shared", j.Shared, "run", j.RunID, "result", rep.Result, "code", code, "table", table,
			"sqlstate", sqlstate)
	}
	return true, p.Store.FinishEraseRun(ctx, j, rep, detail)
}

// eraseReport is the report of a turn that did not reach the engine: codes only.
func eraseReport(j store.EraseJob, result, code string) datamap.Report {
	now := time.Now().UTC()
	login := datamap.LoginDelete
	if j.Owner {
		login = datamap.LoginOwner
	}
	hash := ""
	if j.Map.Tables != nil {
		hash = j.Map.Hash()
	}
	tenant := j.TenantID.String()
	if j.Shared {
		tenant = "" // a run of the shared rows only names no organisation
	}
	r := datamap.Report{Format: datamap.ReportFormat, Kind: datamap.KindErase, Result: result, App: j.AppSlug,
		Service: j.Service, TenantID: tenant,
		Map:       datamap.MapInfo{Hash: hash, Version: 1, Tables: len(j.Map.Tables), By: j.Map.Delete.By},
		Runner:    datamap.RunnerInfo{By: "matura", Engine: version.Get().Version, Login: login, LoginID: j.LoginID},
		StartedAt: now, FinishedAt: now, Tables: []datamap.TableReport{}, Findings: []datamap.Finding{}}
	if code != "" {
		r.Error = &datamap.RunError{Code: code}
	}
	return r
}

// RunEraseJob runs one turn of an erasure and returns its report, and what a server said while the connection was
// being opened (for operators). It never returns an error: a turn that could not run is a report whose result is
// failed (or superseded, when the organisation or the binding is being deleted whole).
//
// It erases only when the job, read in the same turn with the run locked, says that the person's account is deleted
// and the organisation and its binding are not being deleted, and only by a map a person approved.
func RunEraseJob(ctx context.Context, j store.EraseJob, budget time.Duration,
	progress func(datamap.Report) error) (datamap.Report, string) {
	rep, detail := runEraseJob(ctx, j, budget, 0, progress)
	rep.Runner.LoginID = j.LoginID
	return rep, detail
}

func runEraseJob(ctx context.Context, j store.EraseJob, budget, statement time.Duration,
	progress func(datamap.Report) error) (datamap.Report, string) {
	switch {
	case j.Problem == store.ResultSuperseded || j.Superseded():
		return eraseReport(j, store.ResultSuperseded, ""), ""
	case j.Problem == store.ResultNothingToErase && j.Shared:
		// a run of the shared rows only, and no binding of the app's service on that server is left: Matura holds no
		// storage of the app there, and no login to it
		return eraseReport(j, store.ResultNothingToErase, ""), ""
	case j.Problem != "":
		return eraseReport(j, datamap.ResultFailed, j.Problem), ""
	case j.PersonStatus != "deleted":
		return eraseReport(j, datamap.ResultFailed, "confirmation"), ""
	}
	hash := j.Map.Hash()
	switch {
	case j.ApprovedHash == "":
		return eraseReport(j, datamap.ResultFailed, "unapproved"), ""
	case j.ApprovedHash != hash:
		return eraseReport(j, datamap.ResultFailed, "map-changed"), ""
	}
	conn, err := connectDataAs(ctx, j.Login, "matura erase")
	if err != nil {
		code := "unreachable"
		if loginRefused(err) {
			code = "login-refused"
		}
		return eraseReport(j, datamap.ResultFailed, code), err.Error()
	}
	// one connection per turn, closed afterwards, and a session of the server itself (no pooler)
	defer conn.Close(context.WithoutCancel(ctx))
	if direct, err := sessionIsDirect(ctx, conn); err != nil {
		return eraseReport(j, datamap.ResultFailed, "unreachable"), ""
	} else if !direct {
		return eraseReport(j, datamap.ResultFailed, "pooler"), ""
	}
	who := datamap.LoginDelete
	if j.Owner {
		who = datamap.LoginOwner
	}
	plan, err := datamap.Compile(ctx, conn, j.Map, who)
	var inv *datamap.InvalidError
	switch {
	case errors.As(err, &inv): // a stored map that this build's rules refuse (a shared table erased by deleting)
		// no turn can pass until the manifest is corrected and approved again: held with its own code and a long back-off
		return eraseReport(j, datamap.ResultFailed, store.EraseMapInvalid), ""
	case err != nil:
		return eraseReport(j, datamap.ResultFailed, "unreachable"), ""
	}
	plan.App, plan.Service = j.AppSlug, j.Service
	if plan.Hash != j.ApprovedHash {
		return eraseReport(j, datamap.ResultFailed, "map-changed"), ""
	}
	if plan.Who.Superuser || plan.Who.BypassRLS ||
		(!j.Owner && len(loginPowers(ctx, conn, plan, store.DataLoginDelete)) > 0) {
		return eraseReport(j, datamap.ResultFailed, "login-refused-by-test"), ""
	}
	o := datamap.Options{Runner: "matura", Budget: budget, StatementTimeout: statement, Before: j.Before,
		Sample: j.Sample, Progress: progress}
	var rep datamap.Report
	if j.Shared {
		// the person's rows of the shared tables of people only: no organisation of theirs is left to erase
		rep, err = plan.ErasePersonShared(ctx, conn, j.PersonID, datamap.ConfirmErasingShared(j.PersonID), o)
	} else {
		rep, err = plan.ErasePerson(ctx, conn, j.TenantID, j.PersonID, datamap.ConfirmErasing(j.TenantID, j.PersonID),
			o)
	}
	if err != nil && rep.Result != datamap.ResultRunning && rep.Error == nil {
		rep.Result, rep.Error = datamap.ResultFailed, &datamap.RunError{Code: "unreachable"}
	}
	if tooSlow(ctx, rep) {
		table := ""
		if rep.Error != nil {
			table = rep.Error.Table
		}
		rep.Error = &datamap.RunError{Code: "too-slow", Table: table}
	}
	return rep, ""
}
