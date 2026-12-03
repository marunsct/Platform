// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/version"
)

// Options are a run's settings.
type Options struct {
	// Runner is who runs: matura, agent, app, operator or cli. Reports carry it.
	Runner string
	// Proven is the caller's own word that the login sees the rows of every mapped table (matura data check
	// --proven). maturad never sets it: its checks show that in each run (Sample, Before).
	Proven bool
	// StatementTimeout and LockTimeout bound every statement; zero means 30 s and 10 s.
	StatementTimeout time.Duration
	LockTimeout      time.Duration
	// Budget bounds the whole run: no statement starts after it has passed, and each statement's time-out is cut to
	// what is left. A check that runs out of it is unproven with the error code budget, and lists the tables it did
	// not count; an isolation check says so per table. Zero: no budget beyond the context.
	Budget time.Duration
	// Before are the organisation's tables as the count before its deletion found them, made with the same login and
	// map (the caller makes sure). A table where that count saw rows, with the same policies, needs no other proof
	// that the login sees its rows. Delete adds its own count before to it: a caller whose deletion goes on over
	// several runs gives the tables of the earlier runs' reports here (same login, same map hash).
	Before map[string]TableReport
	// Sample are other live organisations of the app. A table where row-level security applies to the login and this
	// run counted nothing is proven when, with one of their settings, the login sees one of their rows.
	Sample []uuid.UUID
	// Resume are the tables an earlier check of the same binding, with the same login and map, counted with nothing
	// left before its budget ended: they are taken over, not counted again.
	Resume map[string]TableReport

	// Deleting (W5). Batch is the rows one DELETE removes, 1 to 10000; zero takes the map's delete.batch.
	Batch int
	// Pause is the wait between two batches; zero means 50 ms, a negative value none.
	Pause time.Duration
	// Retries is how often a batch is tried again after a lock or statement time-out (zero: 5; negative: never), and
	// RetryPause the wait before each try (zero: 1 s).
	Retries    int
	RetryPause time.Duration
	// Progress, when set, is called after every batch is committed with the report so far (result running), so that
	// the caller keeps it: a run that is stopped then leaves a record of what it deleted. An error it returns stops
	// the run between two batches (error code progress). A stopped run needs nothing of it to go on: the next run
	// counts again and deletes what is left.
	Progress func(Report) error
}

// Default limits (ADR 0012 §4.5).
const (
	DefaultStatementTimeout = 30 * time.Second
	DefaultLockTimeout      = 10 * time.Second
	idleInTransaction       = 60 * time.Second
)

// setLimits bounds the transaction's statements; set_config(…, true) ends with the transaction, so nothing stays on
// the connection.
func setLimits(ctx context.Context, tx pgx.Tx, o Options) error {
	st, lt := o.StatementTimeout, o.LockTimeout
	if st <= 0 {
		st = DefaultStatementTimeout
	}
	if lt <= 0 {
		lt = DefaultLockTimeout
	}
	for _, s := range []struct {
		name string
		d    time.Duration
	}{{"statement_timeout", st}, {"lock_timeout", lt}, {"idle_in_transaction_session_timeout", idleInTransaction}} {
		// at least a millisecond: 0 would mean no limit at all
		if _, err := tx.Exec(ctx, sqlSetConfig, s.name, strconv.FormatInt(max(s.d.Milliseconds(), 1), 10)); err != nil {
			return err
		}
	}
	return nil
}

// budget is the end of a run's time budget; the zero time when it has none.
type budget time.Time

func newBudget(o Options) budget {
	if o.Budget <= 0 {
		return budget{}
	}
	return budget(time.Now().Add(o.Budget))
}

// over says whether the budget has run out.
func (b budget) over() bool {
	t := time.Time(b)
	return !t.IsZero() && !time.Now().Before(t)
}

// limit cuts a statement's time-out to what is left of the budget, at least a second.
func (b budget) limit(o Options) Options {
	t := time.Time(b)
	if t.IsZero() {
		return o
	}
	st := o.StatementTimeout
	if st <= 0 {
		st = DefaultStatementTimeout
	}
	o.StatementTimeout = max(min(st, time.Until(t)), time.Second)
	return o
}

// errBudget ends a run whose time budget has passed.
var errBudget = errors.New("datamap: the run's time budget ended")

// begin opens a transaction for one organisation: its limits, then the map's session settings, so that where the app
// has row-level security the database itself shows only that organisation's rows. Counting uses a REPEATABLE READ
// READ ONLY transaction per table, so that no lock on the app's tables is held longer than one statement; W5's
// batches open read-write ones through the same function.
func (p *Plan) begin(ctx context.Context, c *pgx.Conn, tenant string, o Options, access pgx.TxAccessMode) (pgx.Tx,
	error) {
	if c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return nil, errSimpleProtocol
	}
	iso := pgx.RepeatableRead
	if access == pgx.ReadWrite {
		iso = pgx.ReadCommitted
	}
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: iso, AccessMode: access})
	if err != nil {
		return nil, err
	}
	if err := setLimits(ctx, tx, o); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	for _, k := range slices.Sorted(maps.Keys(p.m.Session)) {
		v := p.m.Session[k]
		if v == tenantIDToken {
			v = tenant
		}
		if _, err := tx.Exec(ctx, sqlSetConfig, k, v); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	return tx, nil
}

// one runs one statement that answers two numbers in a transaction of its own for an organisation.
func (p *Plan) one(ctx context.Context, c *pgx.Conn, tenant string, o Options, s stmt, dest ...any) error {
	tx, err := p.begin(ctx, c, tenant, o, pgx.ReadOnly)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	return tx.QueryRow(ctx, s.SQL, s.values(tenant)...).Scan(dest...)
}

// newReport starts a report of the plan.
func (p *Plan) newReport(kind string, tenant uuid.UUID, o Options) Report {
	return Report{Format: ReportFormat, Kind: kind, App: p.App, Service: p.Service, TenantID: tenant.String(),
		Map:       MapInfo{Hash: p.Hash, Version: 1, Tables: len(p.m.Tables), By: p.m.Delete.By},
		Runner:    RunnerInfo{By: o.Runner, Engine: version.Get().Version, Login: p.Login, RLSSubject: p.RLSSubject()},
		StartedAt: time.Now().UTC(), Tables: []TableReport{}, Findings: p.Findings}
}

func finish(r *Report) {
	r.FinishedAt = time.Now().UTC()
	r.DurationMS = r.FinishedAt.Sub(r.StartedAt).Milliseconds()
	r.Totals.Tables = len(r.Tables)
}

// Count is the dry run (ADR 0012 §4.5, kind plan): the organisation's rows of every mapped table, each table in a
// read-only transaction of its own. It returns an error, and a report whose result is failed, when the run could not
// finish (the error code budget when its time budget ended first).
func (p *Plan) Count(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options) (Report, error) {
	r := p.newReport(KindPlan, tenant, o)
	if err := p.count(ctx, c, tenant, o, newBudget(o), &r); err != nil {
		if errors.Is(err, errBudget) {
			r.Result, r.Error = ResultFailed, &RunError{Code: "budget"}
			finish(&r)
		}
		return r, err
	}
	r.Result = ResultCounted
	finish(&r)
	return r, nil
}

// Check counts like Count and gives the verdict of ADR 0012 §4.5 (and §18): verified only when no finding stops
// counting, every table counts zero beyond its kept rows, the map covers the database, the login reads the app's live
// data, and for every table where row-level security applies to the login this run showed that the login sees its
// rows. A run whose budget ended before every table was counted is unproven (error code budget), unless rows remain
// in what it counted.
func (p *Plan) Check(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options) (Report, error) {
	r := p.newReport(KindCheck, tenant, o)
	b := newBudget(o)
	err := p.count(ctx, c, tenant, o, b, &r)
	ranOut := errors.Is(err, errBudget)
	if err != nil && !ranOut {
		return r, err
	}
	if !ranOut {
		if err := p.prove(ctx, c, tenant, o, b, &r); errors.Is(err, errBudget) {
			ranOut = true
		} else if err != nil {
			return r, p.failed(&r, err)
		}
	}
	r.Error = nil
	switch {
	case r.Totals.Remaining > 0:
		r.Result = ResultRowsRemain
	case slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Counting == EffectIncomplete }):
		r.Result = ResultIncomplete
	case ranOut:
		r.Result, r.Error = ResultUnproven, &RunError{Code: "budget"}
	case !r.Runner.Proven:
		r.Result = ResultUnproven
	default:
		r.Result = ResultVerified
	}
	finish(&r)
	return r, nil
}

// failed ends a report as failed, with the error's codes.
func (p *Plan) failed(r *Report, err error) error {
	r.Result, r.Error = ResultFailed, runError(err, "")
	finish(r)
	return err
}

// count fills the report's counts, one table per transaction. A table the caller took over from an earlier run
// (Options.Resume) is not counted again. When the budget ends, the tables not counted are listed with NotCounted and
// errBudget is returned.
func (p *Plan) count(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options, b budget, r *Report) error {
	fail := func(e *RunError, err error) error {
		r.Result, r.Error = ResultFailed, e
		finish(r)
		return err
	}
	if !p.CanCount() {
		return fail(&RunError{Code: "plan"}, fmt.Errorf("datamap: the plan has findings that stop counting"))
	}
	if c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return fail(runError(errSimpleProtocol, ""), errSimpleProtocol)
	}
	id := tenant.String()
	ranOut := false
	for _, t := range p.Tables {
		tr := TableReport{Table: t.Name, Order: t.Order}
		if t.RLSSubject {
			tr.Policies = t.policies
		}
		if prev, ok := o.Resume[t.Name]; ok && prev.Remaining == 0 && !prev.NotCounted && prev.Policies == tr.Policies {
			tr.Counted, tr.Kept, tr.Proof, tr.Carried = prev.Counted, prev.Kept, prev.Proof, true
			r.Tables = append(r.Tables, tr)
			r.Totals.add(tr)
			continue
		}
		if ranOut = ranOut || b.over(); ranOut {
			tr.NotCounted = true
			r.Tables = append(r.Tables, tr)
			continue
		}
		start := time.Now()
		var n, kept int64
		if err := p.one(ctx, c, id, b.limit(o), t.count, &n, &kept); err != nil {
			if b.over() && ctx.Err() == nil {
				ranOut, tr.NotCounted = true, true
				r.Tables = append(r.Tables, tr)
				continue
			}
			return fail(runError(err, t.Name), err)
		}
		tr.Counted, tr.Kept, tr.Remaining, tr.MS = n, kept, n-kept, time.Since(start).Milliseconds()
		if n > 0 && t.RLSSubject {
			tr.Proof = ProofRows
		}
		r.Tables = append(r.Tables, tr)
		r.Totals.add(tr)
		r.Runner.SawRows = r.Runner.SawRows || (n > 0 && t.RLSSubject)
		r.Runner.SawLive = r.Runner.SawLive || n > 0
	}
	for _, s := range p.Shared {
		if ranOut = ranOut || b.over(); ranOut {
			break
		}
		var n, kept int64
		if err := p.one(ctx, c, id, b.limit(o), s.count, &n, &kept); err != nil {
			if b.over() && ctx.Err() == nil {
				ranOut = true
				break
			}
			return fail(runError(err, s.Name), err)
		}
		tr := TableReport{Table: s.Name, Counted: n, Kept: kept}
		r.Shared = append(r.Shared, tr)
		r.Totals.add(tr)
		r.Runner.SawRows = r.Runner.SawRows || (n > 0 && s.RLSSubject)
		r.Runner.SawLive = r.Runner.SawLive || n > 0
	}
	for _, ct := range p.Contract {
		if ranOut = ranOut || b.over(); ranOut {
			break
		}
		var n int64
		if err := p.one(ctx, c, id, b.limit(o), ct.count, &n); err != nil {
			if b.over() && ctx.Err() == nil {
				ranOut = true
				break
			}
			return fail(runError(err, ct.Name), err)
		}
		cr := ContractReport{Table: ct.Name, Counted: n, Remaining: n}
		if ct.Kept {
			cr.Kept, cr.Remaining = n, 0
		}
		r.Contract = append(r.Contract, cr)
		r.Totals.Counted += cr.Counted
		r.Totals.Kept += cr.Kept
		r.Totals.Remaining += cr.Remaining
		r.Runner.SawRows = r.Runner.SawRows || (n > 0 && ct.rlsSubject)
		r.Runner.SawLive = r.Runner.SawLive || n > 0
	}
	p.judgeProof(o, r)
	if ranOut {
		return errBudget
	}
	return nil
}

// Proofs of a table (TableReport.Proof).
const (
	ProofRows   = "rows"   // this run counted the organisation's rows in the table
	ProofBefore = "before" // the count before the deletion did, with the same login, map and policies
	ProofOther  = "other"  // this run saw another live organisation's rows in the table
	ProofNone   = "none"   // nothing showed that the login sees the table's rows
)

// judgeProof fills each table's proof from this run and the count before the deletion, and the runner's verdict on
// it. A table that row-level security does not apply to needs no proof of its own; the run as a whole needs to have
// seen the app's live data (SawLive).
func (p *Plan) judgeProof(o Options, r *Report) {
	r.Runner.Unproven = nil
	for i := range r.Tables {
		tr := &r.Tables[i]
		if !p.tableRLSSubject(tr.Table) {
			tr.Proof = ""
			continue
		}
		if tr.Proof == "" || tr.Proof == ProofNone {
			if before, ok := o.Before[tr.Table]; ok && before.Counted > 0 && before.Policies == tr.Policies {
				tr.Proof = ProofBefore
			}
		}
		if o.Proven && (tr.Proof == "" || tr.Proof == ProofNone) {
			tr.Proof = ProofRows // the caller's own word (CLI)
		}
		if tr.Proof == "" {
			tr.Proof = ProofNone
		}
		if tr.Proof == ProofNone {
			r.Runner.Unproven = append(r.Runner.Unproven, tr.Table)
		}
	}
	for _, before := range o.Before {
		r.Runner.SawLive = r.Runner.SawLive || before.Counted > 0
	}
	if o.Proven {
		r.Runner.SawLive = true
	}
	r.Runner.Proven = r.Runner.SawLive && len(r.Runner.Unproven) == 0
}

func (p *Plan) tableRLSSubject(name string) bool {
	for _, t := range p.Tables {
		if t.Name == name {
			return t.RLSSubject
		}
	}
	return false
}

// prove looks, among the other live organisations given (Options.Sample), for a row the login sees in each table
// where row-level security applies to it and this run has no proof yet, and for any row at all when the run has not
// seen the app's live data. One organisation's settings per transaction, one statement each, stopping at the first
// row; the organisation being checked is never in the sample.
func (p *Plan) prove(ctx context.Context, c *pgx.Conn, tenant uuid.UUID, o Options, b budget, r *Report) error {
	want := map[string]bool{}
	for _, tr := range r.Tables {
		if tr.Proof == ProofNone {
			want[tr.Table] = true
		}
	}
	if len(want) == 0 && r.Runner.SawLive {
		return nil
	}
	for _, org := range o.Sample {
		if org == tenant {
			continue
		}
		if len(want) == 0 && r.Runner.SawLive {
			break
		}
		id := org.String()
		for _, t := range p.Tables {
			if !t.ok || !(want[t.Name] || (!r.Runner.SawLive && !t.RLSSubject)) {
				continue
			}
			if b.over() {
				return errBudget
			}
			var n int64
			if err := p.one(ctx, c, id, b.limit(o), t.exists, &n); err != nil {
				if b.over() && ctx.Err() == nil {
					return errBudget
				}
				return err
			}
			if n == 0 {
				continue
			}
			r.Runner.SawLive = true
			if want[t.Name] {
				delete(want, t.Name)
				for i := range r.Tables {
					if r.Tables[i].Table == t.Name {
						r.Tables[i].Proof = ProofOther
					}
				}
			}
		}
	}
	p.judgeProof(Options{Proven: o.Proven, Before: o.Before}, r)
	return nil
}

// Prove looks for one row among the organisations given, as the registration test of a login does (ADR 0012 §4.5):
// true when the login, with this map's session settings, counts at least one row of one of them in a table where
// row-level security applies to it. Without such a table there is nothing to prove, and it is true. It says that the
// login works; a check shows it again, table by table, in each run.
func (p *Plan) Prove(ctx context.Context, c *pgx.Conn, sample []uuid.UUID, o Options) (bool, error) {
	if !p.RLSSubject() {
		return true, nil
	}
	if !p.CanCount() {
		return false, fmt.Errorf("datamap: the plan has findings that stop counting")
	}
	for _, tenant := range sample {
		ok, err := p.proveOne(ctx, c, tenant.String(), o)
		if err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (p *Plan) proveOne(ctx context.Context, c *pgx.Conn, id string, o Options) (bool, error) {
	tx, err := p.begin(ctx, c, id, o, pgx.ReadOnly)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	try := func(s stmt) (bool, error) {
		var n int64
		err := tx.QueryRow(ctx, s.SQL, s.values(id)...).Scan(&n)
		return n > 0, err
	}
	// the tables that hold the organisation's column first: they are the cheapest to count
	tables := slices.Clone(p.Tables)
	slices.SortStableFunc(tables, func(a, b PlanTable) int { return len(a.chain) - len(b.chain) })
	for _, t := range tables {
		if t.RLSSubject && t.ok {
			if ok, err := try(t.exists); err != nil || ok {
				return ok, err
			}
		}
	}
	for _, s := range p.Shared {
		if s.RLSSubject {
			if ok, err := try(s.exists); err != nil || ok {
				return ok, err
			}
		}
	}
	return false, nil
}
