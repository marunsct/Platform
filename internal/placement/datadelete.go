// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/version"
)

// Matura deletes (ADR 0012 §5.3, package W7): a turn of the deletion of an organisation's rows in an app's database,
// for a service whose data map says delete.by: matura. A turn opens one connection of its own, straight to the
// database, with the registered delete login (manager: app) or the owner login of the app's shared database (shared +
// platform), runs the engine's deletion within a time budget, and closes the connection. A deletion that is not done
// when the budget ends takes its next turn after the loop's other work, and goes on from the database's own state:
// nothing is kept in memory, so a restart in the middle loses nothing.

// DefaultDeleteBudget is how long a turn deletes before it gives the loop back (datamap.Options.Budget): no batch
// starts after it.
const DefaultDeleteBudget = 30 * time.Second

// progressEvery spaces the records of a turn's progress (the report after a batch) in the control plane.
const progressEvery = 5 * time.Second

// deleteBudget is the time a turn deletes for.
func (p *Provisioner) deleteBudget() time.Duration {
	if p.DeleteBudget > 0 {
		return p.DeleteBudget
	}
	return DefaultDeleteBudget
}

// deleteLimit bounds a whole turn: the budget covers the batches only, and the engine counts every table before and
// after them (W5 review, finding 9), each count bounded like a check (DataTimeout), and the end of the last statement.
// It is also the longest the loop's other work (a password, a placement) waits behind one turn: 2 m 45 s with the
// defaults. Another organisation's suspension does not wait for it (lanes).
func (p *Provisioner) deleteLimit() time.Duration {
	return p.deleteBudget() + 2*p.dataTimeout() + budgetMargin
}

// deleteStatement is how long one statement of a turn may take: a count of one table may take as long as a check's
// whole count (DataTimeout), so that raising MATURA_DATA_CHECK_BUDGET helps a database whose tables are slow to count;
// never less than the engine's own limit.
func (p *Provisioner) deleteStatement() time.Duration {
	return max(datamap.DefaultStatementTimeout, p.dataTimeout())
}

// deleteLease is how long a turn may go without reporting before the next leader takes it for interrupted.
func (p *Provisioner) deleteLease() time.Duration {
	return p.deleteLimit() + 2*time.Minute
}

// nextDelete takes the next turn of a deletion by Matura that is due, and says whether there was one.
func (p *Provisioner) nextDelete(ctx context.Context) (bool, error) {
	j, err := p.Store.NextDeleteJob(ctx, p.Keys, p.deleteLease())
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
		// short and bounded: it runs between two batches, on the deleting goroutine (W5 review, item 9)
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		r.Runner.LoginID = j.LoginID
		return p.Store.DeleteProgress(pctx, j.RunID, r)
	}
	rep, detail := runDeleteJob(jctx, j, p.deleteBudget(), p.deleteStatement(), progress)
	rep.Runner.LoginID = j.LoginID
	if rep.Result != datamap.ResultDeleted && rep.Result != datamap.ResultRunning {
		// codes only: what the database said during a deletion may hold row values (W5 review, item 5)
		code, table, sqlstate, constraint := "", "", "", ""
		if rep.Error != nil {
			code, table, sqlstate, constraint = rep.Error.Code, rep.Error.Table, rep.Error.SQLState, rep.Error.Constraint
		}
		p.Log.Warn("a deletion of an organisation's data stopped", "app", j.AppSlug, "service", j.Service,
			"tenant", j.TenantID, "result", rep.Result, "code", code, "table", table, "sqlstate", sqlstate,
			"constraint", constraint)
	}
	return true, p.Store.FinishDeleteRun(ctx, j, rep, detail)
}

// failedDelete is the report of a turn that could not start: codes only, never a server's own text.
func failedDelete(j store.DeleteJob, code string) datamap.Report {
	now := time.Now().UTC()
	login := datamap.LoginDelete
	if j.Owner {
		login = datamap.LoginOwner
	}
	hash := ""
	if j.Problem != "no-map" {
		hash = j.Map.Hash()
	}
	return datamap.Report{Format: datamap.ReportFormat, Kind: datamap.KindDelete, Result: datamap.ResultFailed,
		App: j.AppSlug, Service: j.Service, TenantID: j.TenantID.String(),
		Map:       datamap.MapInfo{Hash: hash, Version: 1, Tables: len(j.Map.Tables), By: j.Map.Delete.By},
		Runner:    datamap.RunnerInfo{By: "matura", Engine: version.Get().Version, Login: login, LoginID: j.LoginID},
		StartedAt: now, FinishedAt: now, Tables: []datamap.TableReport{}, Findings: []datamap.Finding{},
		Error: &datamap.RunError{Code: code}}
}

// RunDeleteJob runs one turn of a deletion and returns its report, and what a server said while the connection was
// being opened (for operators; nothing the database says during the deletion is returned). It never returns an
// error: a turn that could not run is a report whose result is failed.
//
// It deletes only when the job, read in the same turn with the binding locked, says that the organisation is
// deleting and the binding retiring, and only by a map a person approved: the approved hash must be the map's and the
// plan's. It never states the login proven (datamap.Options.Proven); the proof is this turn's counts, the earlier
// turns' (Before) and other live organisations' rows (Sample).
func RunDeleteJob(ctx context.Context, j store.DeleteJob, budget time.Duration,
	progress func(datamap.Report) error) (datamap.Report, string) {
	rep, detail := runDeleteJob(ctx, j, budget, 0, progress)
	rep.Runner.LoginID = j.LoginID
	return rep, detail
}

// sessionIsDirect says whether the connection is a session of the database server itself: the process the server names
// for the session is the one it named when the connection was opened. A connection pooler (PgBouncer, Odyssey, pgcat,
// Supavisor and their kind) answers the opening itself, with a number of its own, so the two differ. Through one, the
// engine's lock, which belongs to a session, could be taken on one server connection and given back on another: two
// deletions could run at once, or the lock stay held (W5 review, finding 10). A pooler that keeps one server
// connection per client would be safe and is refused all the same: it cannot be told from one that does not.
func sessionIsDirect(ctx context.Context, c *pgx.Conn) (bool, error) {
	var pid int32
	if err := c.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		return false, err
	}
	return uint32(pid) == c.PgConn().PID(), nil
}

// tooSlow says whether a turn failed, having deleted nothing, because a statement or the whole turn ran out of time:
// the counts before or after (or one batch) take longer than a turn allows, and no later turn will do better.
func tooSlow(ctx context.Context, rep datamap.Report) bool {
	if rep.Result != datamap.ResultFailed || rep.Totals.Deleted != 0 {
		return false
	}
	if errors.Is(ctx.Err(), context.Canceled) { // stopped (the leader went away): not the database's doing
		return false
	}
	if rep.Error != nil && rep.Error.SQLState == "57014" { // a statement's time-out, or the turn's deadline
		return true
	}
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func runDeleteJob(ctx context.Context, j store.DeleteJob, budget, statement time.Duration,
	progress func(datamap.Report) error) (datamap.Report, string) {
	if j.Problem != "" {
		return failedDelete(j, j.Problem), ""
	}
	// ADR 0012 §4.5 step 1: never during the grace period, never for a live organisation, never for a binding that is
	// not retiring
	if j.TenantStatus != "deleting" || j.BindingState != "retiring" {
		return failedDelete(j, "confirmation"), ""
	}
	hash := j.Map.Hash()
	switch {
	case j.ApprovedHash == "":
		return failedDelete(j, "unapproved"), ""
	case j.ApprovedHash != hash:
		return failedDelete(j, "map-changed"), ""
	}
	conn, err := connectDataAs(ctx, j.Login, "matura delete")
	if err != nil {
		code := "unreachable"
		if loginRefused(err) {
			code = "login-refused"
		}
		return failedDelete(j, code), err.Error()
	}
	// one connection per turn, closed afterwards: never used again after an interrupted run (W5 review, item 4)
	defer conn.Close(context.WithoutCancel(ctx))
	// and a session of the server itself: the engine's lock is not safe through a pooler
	if direct, err := sessionIsDirect(ctx, conn); err != nil {
		return failedDelete(j, "unreachable"), ""
	} else if !direct {
		return failedDelete(j, "pooler"), ""
	}
	who := datamap.LoginDelete
	if j.Owner {
		who = datamap.LoginOwner
	}
	plan, err := datamap.Compile(ctx, conn, j.Map, who)
	if err != nil {
		return failedDelete(j, "unreachable"), ""
	}
	plan.App, plan.Service = j.AppSlug, j.Service
	if plan.Hash != j.ApprovedHash {
		return failedDelete(j, "map-changed"), ""
	}
	// the login's powers are looked at again before every turn: a role given more since its test is not used (M2);
	// the owner login is Matura's own, which owns the tables by design, and is never a superuser
	if plan.Who.Superuser || plan.Who.BypassRLS ||
		(!j.Owner && len(loginPowers(ctx, conn, plan, store.DataLoginDelete)) > 0) {
		return failedDelete(j, "login-refused-by-test"), ""
	}
	o := datamap.Options{Runner: "matura", Budget: budget, StatementTimeout: statement, Before: j.Before,
		Sample: j.Sample, Progress: progress}
	rep, err := plan.Delete(ctx, conn, j.TenantID, datamap.ConfirmDeleting(j.TenantID), o)
	if err != nil && rep.Result != datamap.ResultRunning && rep.Error == nil {
		rep.Result, rep.Error = datamap.ResultFailed, &datamap.RunError{Code: "unreachable"}
	}
	if tooSlow(ctx, rep) {
		// said as what it is, with what an operator can do, instead of a time-out that every later turn would repeat
		// (W7's own risk 3: a deletion that can never go on)
		table := ""
		if rep.Error != nil {
			table = rep.Error.Table
		}
		rep.Error = &datamap.RunError{Code: "too-slow", Table: table}
	}
	return rep, ""
}
