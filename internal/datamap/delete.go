// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The deleting half of the engine (ADR 0012 §4.5, package W5). A deletion takes the organisation's advisory lock,
// compiles the map again on its own connection, runs the cascade guards, counts every table (the dry run), deletes
// table by table in the plan's order (children first) in batches of its own transactions, and counts again. Only a
// count of zero beyond the kept rows, by a login shown to see the rows, is a deletion; anything else is an error.

// Default deletion settings (ADR 0012 §4.5).
const (
	DefaultPause      = 50 * time.Millisecond
	DefaultRetries    = 5
	DefaultRetryPause = time.Second

	// turnBatches is how many batches of one table a turn that goes on with a deletion deletes at most, and so how
	// far it counts the table (countTurn). With DefaultPause between them, no turn of maturad gets there.
	turnBatches = 1000
)

// Deleting is the caller's statement that the organisation is being deleted: in maturad, that the organisation is
// deleting and its binding retiring (ADR 0012 §4.5, step 1); in the CLI, the organisation's id typed again with
// --confirm-org. Delete refuses to run without it, and with one made for another organisation. The zero value
// confirms nothing.
type Deleting struct{ tenant uuid.UUID }

// ConfirmDeleting states that the organisation is being deleted. Call it only where that has been established.
func ConfirmDeleting(tenant uuid.UUID) Deleting { return Deleting{tenant: tenant} }

// Errors of a deletion. The report says the same in codes.
var (
	ErrNotConfirmed = errors.New("datamap: no confirmation that this organisation is being deleted")
	ErrBusy         = errors.New("datamap: another deletion of this organisation in this database is running")
	// ErrUnfinished is a deletion whose time budget (Options.Budget) ended between two batches, or whose turn deleted
	// as many rows of a table as it counted (countTurn): result running.
	ErrUnfinished = errors.New("datamap: the turn ended between two batches; run the deletion again to go on")
	// ErrRowsRemain is a deletion after which the organisation's rows are still counted.
	ErrRowsRemain = errors.New("datamap: rows remain after the deletion")
	// ErrUnproven is a deletion after which nothing showed that the login sees the rows it counted as zero.
	ErrUnproven = errors.New("datamap: the deletion counted zero, but nothing showed that the login sees the rows")

	errCountGuard = errors.New("datamap: a batch would delete more rows than were counted, beyond the allowance")
	errProgress   = errors.New("datamap: saving the progress failed")
)

// Delete deletes the organisation's rows by the map (ADR 0012 §4.5, kind delete). It returns a nil error only when
// the result is deleted: every mapped table and Matura's contract tables count zero beyond the kept rows afterwards,
// and the login was shown to see the rows (as Plan.Check judges it; Options.Sample and Options.Proven as there). Any
// other end is an error with a report that says how far it went: running (the budget ended, ErrUnfinished),
// rows_remain, unproven, incomplete or failed. What was deleted stays deleted; running it again counts and goes on.
//
// The plan's login must be delete or owner. The plan is compiled again on c before anything else, so that a deletion
// always follows the catalogue of that moment, as this connection's login sees it.
func (p *Plan) Delete(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, confirm Deleting, o Options) (Report,
	error) {
	r := p.newReport(KindDelete, tenant, o)
	switch {
	case tenant == uuid.Nil || confirm.tenant != tenant:
		return refuse(&r, &RunError{Code: "confirmation"}, ErrNotConfirmed)
	case p.Login != LoginDelete && p.Login != LoginOwner:
		return refuse(&r, &RunError{Code: "login"}, fmt.Errorf("datamap: a %q login does not delete", p.Login))
	}
	return p.deleteRun(ctx, c, tenant, o, false)
}

// DryRun is a deletion that writes nothing (ADR 0012 §4.4): the same compilation, refusals and cascade guards, and a
// count of every table in the order the deletion would take, each in a read-only transaction. Its report is of kind
// delete with dry_run set and the result counted; when a deletion would be refused it is failed, with the counts, and
// an error. It needs no confirmation and no lock.
func (p *Plan) DryRun(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options) (Report, error) {
	return p.deleteRun(ctx, c, tenant, o, true)
}

func refuse(r *Report, e *RunError, err error) (Report, error) {
	r.Result, r.Error = ResultFailed, e
	retotal(r)
	finish(r)
	return *r, err
}

// failing names the findings that stop deleting.
func (p *Plan) failing() string {
	var out []string
	for _, f := range p.Findings {
		if f.Deleting == EffectFails || f.Counting == EffectFails {
			s := f.Code
			if where := strings.Trim(f.Table+"."+f.Column, "."); where != "" {
				s += " (" + where + ")"
			}
			out = append(out, s)
		}
	}
	return strings.Join(slices.Compact(out), ", ")
}

func (p *Plan) deleteRun(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options, dry bool) (Report, error) {
	r := p.newReport(KindDelete, tenant, o)
	r.DryRun = dry
	if c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return refuse(&r, runError(errSimpleProtocol, ""), errSimpleProtocol)
	}
	if tenant == uuid.Nil {
		return refuse(&r, &RunError{Code: "confirmation"}, ErrNotConfirmed)
	}
	size := o.Batch
	if size == 0 {
		size = p.m.Delete.Batch
	}
	if size < 1 || size > maxBatch {
		return refuse(&r, &RunError{Code: "plan"}, fmt.Errorf("datamap: a batch of %d rows; it must be 1 to %d",
			size, maxBatch))
	}
	// the catalogue of this moment, as this connection's login sees it: a plan compiled earlier, or on another
	// connection, could name a table that has changed since, or judge row-level security for another login
	fresh, err := Compile(ctx, c, p.m, p.Login)
	if err != nil {
		return refuse(&r, runError(err, ""), err)
	}
	fresh.App, fresh.Service = p.App, p.Service
	r = fresh.newReport(KindDelete, tenant, o)
	r.DryRun = dry
	if fresh.Hash != p.Hash {
		return refuse(&r, &RunError{Code: "plan"}, errors.New("datamap: the map changed while compiling"))
	}
	var stop *RunError // a dry run goes on counting where a deletion would stop, and says why at the end
	var stopErr error
	if !fresh.CanCount() || !fresh.CanDelete() ||
		slices.ContainsFunc(fresh.Tables, func(t PlanTable) bool { return !t.ok || t.del.SQL == "" }) {
		stop = &RunError{Code: "plan"}
		stopErr = fmt.Errorf("datamap: the plan has findings that stop deleting: %s", fresh.failing())
		if !dry || !fresh.CanCount() {
			return refuse(&r, stop, stopErr)
		}
	}
	id := tenant.String()
	if !dry {
		got, err := fresh.lock(ctx, c, id)
		if err != nil {
			return refuse(&r, runError(err, ""), err)
		}
		if !got {
			return refuse(&r, &RunError{Code: "busy"}, ErrBusy)
		}
		defer fresh.unlock(ctx, c, id)
	}
	limits := Options{StatementTimeout: o.StatementTimeout, LockTimeout: o.LockTimeout}
	// the cascade guards: read only, before anything is deleted
	for _, g := range fresh.guards {
		var n int64
		if err := fresh.one(ctx, c, id, limits, g.s, &n); err != nil {
			return refuse(&r, runError(err, g.table), err)
		}
		if n > 0 && stop == nil {
			stop = &RunError{Code: "cross-reference", Table: g.table, Constraint: g.constraint}
			stopErr = fmt.Errorf("datamap: a row of %s that is not the organisation's points at one of its rows by "+
				"%s, whose action on delete would change it", g.table, g.constraint)
			if !dry {
				return refuse(&r, stop, stopErr)
			}
		}
	}

	// the count before: the dry run's answer, the count guard's measure, and the proof afterwards
	before := fresh.newReport(KindPlan, tenant, o)
	part := map[string]int64{} // tables counted only in part
	if dry {
		err = fresh.count(ctx, c, tenant, limits, budget{}, &before)
	} else {
		part, err = fresh.countTurn(ctx, c, tenant, limits, o, size, &before)
	}
	if err != nil {
		r.Tables, r.Shared, r.Contract = before.Tables, before.Shared, before.Contract
		e := before.Error
		if e == nil {
			e = runError(err, "")
		}
		return refuse(&r, e, err)
	}
	r.Tables, r.Shared, r.Contract = before.Tables, before.Shared, before.Contract
	r.Runner.SawRows, r.Runner.SawLive = before.Runner.SawRows, before.Runner.SawLive
	if len(r.Tables) != len(fresh.Tables) || slices.ContainsFunc(fresh.Tables, func(t PlanTable) bool {
		return r.Tables[t.Order-1].Table != t.Name
	}) {
		return refuse(&r, &RunError{Code: "plan"}, errors.New("datamap: the count does not follow the plan's order"))
	}
	if dry {
		if stop != nil {
			return refuse(&r, stop, stopErr)
		}
		r.Result = ResultCounted
		retotal(&r)
		finish(&r)
		return r, nil
	}

	d := drainer{p: fresh, c: c, id: id, o: o, size: size, b: newBudget(o), r: &r}
	for i := range fresh.Tables {
		tr := &r.Tables[i]
		start := time.Now()
		// the guard's measure is what the count before found to delete: the kept rows are not part of it. Of a table
		// counted in part it is the rows that count saw, and the turn ends when they are deleted
		counted := tr.Counted - tr.Kept
		if n, ok := part[tr.Table]; ok {
			counted, d.most = n, n
		}
		err := d.drain(ctx, fresh.Tables[i].del, false, counted, &tr.Deleted, nil, &tr.Batches)
		d.most = 0
		tr.MS = time.Since(start).Milliseconds()
		if err != nil {
			return d.stopped(ctx, tr.Table, err)
		}
	}
	// Matura's contract tables last (ADR 0012 §4.7): role grants, then memberships with the people no other
	// organisation has, then workspaces; the matura_tenant row stays
	inReport := func(name string) int {
		return slices.IndexFunc(r.Contract, func(cr ContractReport) bool { return cr.Table == name })
	}
	people := inReport(joinTable(fresh.m.Schema, "matura_user"))
	for _, name := range []string{"matura_role_grant", "matura_membership", "matura_workspace"} {
		name = joinTable(fresh.m.Schema, name)
		i := slices.IndexFunc(fresh.Contract, func(pc PlanContract) bool { return pc.Name == name })
		j := inReport(name)
		if i < 0 || j < 0 || fresh.Contract[i].del.SQL == "" {
			continue
		}
		cr := &r.Contract[j]
		var extra *int64
		members := strings.HasSuffix(name, ".matura_membership")
		if members && people >= 0 {
			extra = &r.Contract[people].Deleted
		}
		var batches int
		if err := d.drain(ctx, fresh.Contract[i].del, members, cr.Counted, &cr.Deleted, extra,
			&batches); err != nil {
			return d.stopped(ctx, cr.Table, err)
		}
	}

	// the count after, judged as a check: zero beyond the kept rows, and the login shown to see the rows (by this
	// run's count before, or by the sample)
	// a caller that deletes over several runs (the provisioner's turns, a run that was stopped) gives the tables of
	// the earlier runs' counts before (Options.Before): a table an earlier run emptied counts nothing in this one,
	// and its earlier count, under the same policies, is what shows that the login sees its rows
	beforeTables := maps.Clone(o.Before)
	if beforeTables == nil {
		beforeTables = map[string]TableReport{}
	}
	for _, tr := range before.Tables {
		if prev, ok := beforeTables[tr.Table]; !ok || tr.Counted > 0 || prev.Policies != tr.Policies {
			beforeTables[tr.Table] = tr
		}
	}
	chk, err := fresh.Check(ctx, c, tenant, Options{Runner: o.Runner, StatementTimeout: o.StatementTimeout,
		LockTimeout: o.LockTimeout, Proven: o.Proven, Before: beforeTables, Sample: o.Sample})
	if err != nil {
		e := chk.Error
		if e == nil {
			e = runError(err, "")
		}
		estimate(&r)
		return refuse(&r, e, err)
	}
	for i := range r.Tables {
		if i < len(chk.Tables) && chk.Tables[i].Table == r.Tables[i].Table {
			r.Tables[i].Kept, r.Tables[i].Remaining, r.Tables[i].Proof = chk.Tables[i].Kept, chk.Tables[i].Remaining,
				chk.Tables[i].Proof
		}
	}
	r.Shared = chk.Shared
	for i := range r.Contract {
		if i < len(chk.Contract) && chk.Contract[i].Table == r.Contract[i].Table {
			r.Contract[i].Kept, r.Contract[i].Remaining = chk.Contract[i].Kept, chk.Contract[i].Remaining
		}
	}
	r.Runner.Proven, r.Runner.SawLive, r.Runner.Unproven = chk.Runner.Proven, chk.Runner.SawLive, chk.Runner.Unproven
	r.Runner.SawRows = r.Runner.SawRows || chk.Runner.SawRows
	retotal(&r)
	r.Error = nil
	switch chk.Result {
	case ResultVerified:
		r.Result = ResultDeleted
		finish(&r)
		return r, nil
	case ResultRowsRemain:
		r.Result, r.Error = ResultRowsRemain, &RunError{Code: "rows-remain"}
		finish(&r)
		return r, fmt.Errorf("%w: %s", ErrRowsRemain, remainingTables(r))
	case ResultUnproven:
		r.Result, r.Error = ResultUnproven, &RunError{Code: "unproven"}
		finish(&r)
		return r, fmt.Errorf("%w of %s; give other live organisations to look at (Options.Sample)", ErrUnproven,
			strings.Join(r.Runner.Unproven, ", "))
	}
	r.Result, r.Error = chk.Result, chk.Error
	finish(&r)
	return r, fmt.Errorf("datamap: the count after the deletion says %s", chk.Result)
}

// countTurn is the count before of a deletion. A run with a time budget that goes on with a deletion (Options.Before
// holds an earlier count of a table's rows, under the same policies) counts such a table only as far as one turn
// deletes, turnBatches batches, so that a large organisation is not counted in full in every turn. Where the count
// got to the end it is exact. Where it did not, the table is in the answer with the rows the count saw, which is all
// that this run may delete of it: the count guard never relies on the earlier count, which only says, in the report,
// about how many rows are left. A table with a keep rule is counted in full.
func (p *Plan) countTurn(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, limits, o Options, size int,
	r *Report) (map[string]int64, error) {
	turn := *p
	turn.Tables = slices.Clone(p.Tables)
	most := int64(size) * turnBatches
	short := map[string]bool{}
	for i := range turn.Tables {
		t := &turn.Tables[i]
		b, ok := o.Before[t.Name]
		if !ok || o.Budget <= 0 || b.Counted <= 0 || b.NotCounted || t.entry.Keep != nil ||
			(t.RLSSubject && b.Policies != t.policies) || (!t.RLSSubject && b.Policies != "") {
			continue
		}
		t.count = countToStmt(t.chain, p.m.Tenant.Type, most+1)
		short[t.Name] = true
	}
	if err := turn.count(ctx, c, tenant, limits, budget{}, r); err != nil {
		return nil, err
	}
	part := map[string]int64{}
	for i := range r.Tables {
		tr := &r.Tables[i]
		if !short[tr.Table] || tr.Counted <= most {
			continue
		}
		part[tr.Table] = most
		b := o.Before[tr.Table]
		tr.Counted = max(tr.Counted, b.Counted-b.Kept-b.Deleted)
		tr.Remaining = tr.Counted
	}
	return part, nil
}

// remainingTables names the tables with rows left and their counts.
func remainingTables(r Report) string {
	var out []string
	for _, t := range r.Tables {
		if t.Remaining > 0 {
			out = append(out, fmt.Sprintf("%s %d", t.Table, t.Remaining))
		}
	}
	for _, t := range r.Contract {
		if t.Remaining > 0 {
			out = append(out, fmt.Sprintf("%s %d", t.Table, t.Remaining))
		}
	}
	return strings.Join(out, ", ")
}

// retotal adds the report's totals up again.
func retotal(r *Report) {
	r.Totals = Totals{}
	for _, t := range r.Tables {
		r.Totals.add(t)
	}
	for _, t := range r.Shared {
		r.Totals.add(t)
	}
	for _, t := range r.Contract {
		r.Totals.Counted += t.Counted
		r.Totals.Deleted += t.Deleted
		r.Totals.Kept += t.Kept
		r.Totals.Remaining += t.Remaining
	}
	r.Totals.Tables = len(r.Tables)
}

// estimate is the remaining rows of a deletion that has not counted again (running, or stopped): each table's count
// before, less its kept and its deleted rows. Only the count after says what is left.
func estimate(r *Report) {
	for i := range r.Tables {
		t := &r.Tables[i]
		t.Remaining = max(0, t.Counted-t.Kept-t.Deleted-t.Cleared)
	}
	for i := range r.Contract {
		t := &r.Contract[i]
		t.Remaining = max(0, t.Counted-t.Kept-t.Deleted)
	}
	retotal(r)
}

// lock takes the organisation's advisory lock for the session; false when another session holds it.
func (p *Plan) lock(ctx context.Context, c *pgx.Conn, id string) (bool, error) {
	var got bool
	err := c.QueryRow(ctx, sqlTryLock, lockSpace, id).Scan(&got)
	return got, err
}

// unlock gives the lock back. When the connection is gone, so is the lock.
func (p *Plan) unlock(ctx context.Context, c *pgx.Conn, id string) {
	if c.IsClosed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var ok bool
	_ = c.QueryRow(ctx, sqlUnlock, lockSpace, id).Scan(&ok)
}

// drainer runs the batches of one deletion.
type drainer struct {
	p    *Plan
	c    *pgx.Conn
	id   string
	o    Options
	size int
	b    budget
	r    *Report

	// most, when not zero, is how many rows of the table the run may delete: it ends as unfinished before a batch
	// that could pass it
	most int64

	// person is the person an erasure names (W11); empty for a deletion, whose statements name nobody
	person string
}

// drain deletes batches of one statement until a batch deletes no row. counted is the table's count before; the
// count guard allows max(batch, counted/100) rows more, for rows the app wrote since (ADR 0012 §4.5, step 6). A batch
// that would pass it is rolled back. extra, when not nil, adds the statement's second number (the people deleted with
// memberships).
func (d *drainer) drain(ctx context.Context, s stmt, two bool, counted int64, deleted, extra *int64, batches *int) error {
	allowance := max(int64(d.size), counted/100)
	pause := d.o.Pause
	if pause == 0 {
		pause = DefaultPause
	}
	for {
		if d.b.over() || (d.most > 0 && *deleted+int64(d.size) > d.most) {
			return ErrUnfinished
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		n, more, err := d.batchRetry(ctx, s, two, counted+allowance-*deleted)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		*deleted += n
		if extra != nil {
			*extra += more
		}
		*batches++
		if d.o.Progress != nil {
			snap := *d.r
			snap.Tables, snap.Contract = slices.Clone(d.r.Tables), slices.Clone(d.r.Contract)
			snap.Result = ResultRunning
			estimate(&snap)
			finish(&snap)
			if err := d.o.Progress(snap); err != nil {
				return fmt.Errorf("%w: %w", errProgress, err)
			}
		}
		if pause > 0 && !sleep(ctx, pause) {
			return ctx.Err()
		}
	}
}

// batchRetry runs one batch, again after a lock or statement time-out, a deadlock or a serialisation failure, up to
// Options.Retries times.
func (d *drainer) batchRetry(ctx context.Context, s stmt, two bool, room int64) (int64, int64, error) {
	retries := d.o.Retries
	switch {
	case retries == 0:
		retries = DefaultRetries
	case retries < 0:
		retries = 0
	}
	wait := d.o.RetryPause
	if wait <= 0 {
		wait = DefaultRetryPause
	}
	for attempt := 0; ; attempt++ {
		n, more, err := d.batch(ctx, s, two, room)
		if err == nil || ctx.Err() != nil || attempt >= retries || !retryable(err) {
			return n, more, err
		}
		if !sleep(ctx, wait) {
			return 0, 0, ctx.Err()
		}
	}
}

// batch is one transaction: the limits, the map's session settings, one DELETE, and a commit, unless the batch would
// pass the count guard.
func (d *drainer) batch(ctx context.Context, s stmt, two bool, room int64) (int64, int64, error) {
	tx, err := d.p.begin(ctx, d.c, d.id, d.b.limit(d.o), pgx.ReadWrite)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // nothing to undo after a commit
	var n, more int64
	args := s.bindAll(d.id, d.person, int64(d.size))
	if two {
		err = tx.QueryRow(ctx, s.SQL, args...).Scan(&n, &more)
	} else {
		var tag pgconn.CommandTag
		tag, err = tx.Exec(ctx, s.SQL, args...)
		n = tag.RowsAffected()
	}
	if err != nil {
		return 0, 0, err
	}
	if n > room || n > int64(d.size) {
		return 0, 0, errCountGuard // rolled back
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return n, more, nil
}

// stopped ends a deletion that did not get to its count after.
func (d *drainer) stopped(ctx context.Context, table string, err error) (Report, error) {
	r := d.r
	estimate(r)
	switch {
	case errors.Is(err, ErrUnfinished):
		r.Result, r.Error = ResultRunning, nil
		finish(r)
		return *r, err
	case errors.Is(err, errCountGuard):
		return refuse(r, &RunError{Code: "count-guard", Table: table}, fmt.Errorf("%w (%s)", err, table))
	case errors.Is(err, errProgress):
		return refuse(r, &RunError{Code: "progress", Table: table}, err)
	case ctx.Err() != nil:
		return refuse(r, &RunError{Code: "interrupted", Table: table}, fmt.Errorf("datamap: the deletion was "+
			"stopped at %s: %w", table, ctx.Err()))
	}
	e := runError(err, table)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && retryable(err) {
		e.Code = "lock-timeout" // a lock or statement time-out, a deadlock: tried again, and again it failed
	}
	return refuse(r, e, err)
}

// retryable is a lock time-out, a statement time-out, a deadlock or a serialisation failure.
func retryable(err error) bool {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return false
	}
	switch pg.Code {
	case "55P03", "57014", "40P01", "40001":
		return true
	}
	return false
}

// sleep waits, or returns false when the context ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
