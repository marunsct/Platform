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
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The isolation check (ADR 0012 §8, package V4): whether an app's database keeps the organisations of its data map
// apart, shown from the catalogue and from what the registered read-only login may do. It reads only. It changes no
// session beyond the transactions it opens (set_config(…, true) ends with the transaction), and a report holds names
// from the map and the catalogue, counts and codes, never a row's content.

// Results of an isolation run: ResultPassed, ResultFindings, and the check's own ResultUnproven ("nothing wrong was
// found, and nothing could be shown": the function check had no two organisations with rows to tell apart, the login
// bypasses row-level security, or the runtime role is not named) and ResultFailed (the run could not finish).
const (
	ResultPassed   = "passed"   // nothing found, and the function check showed that the policies hide other organisations
	ResultFindings = "findings" // at least one finding that says the separation is missing or broken
)

// Severities of an isolation finding.
type Severity string

// The three severities.
const (
	SeverityFails    Severity = "fails"    // the separation is missing, or it is broken
	SeverityUnproven Severity = "unproven" // something could not be shown
	SeverityNoted    Severity = "noted"    // reported; the owner of the app decides
)

// Isolation finding codes (ADR 0012 §8). The plan's own codes (missing-table and the others that stop counting) are
// reported as MapMismatch, with the plan's finding in its detail.
const (
	IsoMapMismatch       = "map-mismatch"
	IsoUnmappedTable     = "unmapped-table"
	IsoUnmappedTenantCol = "unmapped-tenant-table"
	IsoNullableTenant    = "nullable-tenant"
	IsoNullTenant        = "null-tenant"
	IsoUnknownTenant     = "unknown-tenant"
	IsoCrossTenantParent = "cross-tenant-parent"
	IsoOrphanRows        = "orphan-rows"
	IsoRLSOff            = "rls-off"
	IsoRLSNotForced      = "rls-not-forced"
	IsoNoPolicy          = "no-policy"
	IsoRuntimeUnnamed    = "runtime-role-unnamed"
	IsoRuntimeMissing    = "runtime-role-missing"
	IsoRuntimeSuperuser  = "runtime-superuser"
	IsoRuntimeBypassRLS  = "runtime-bypassrls"
	IsoRuntimeOwner      = "runtime-owner"
	IsoRLSLeak           = "rls-leak"
	IsoRLSOpen           = "rls-open"
	IsoRLSNullVisible    = "rls-null-visible"
	IsoRLSUntested       = "rls-untested"
	IsoCountFailed       = "count-failed"
	IsoRowsNotCounted    = "rows-not-counted"
	IsoCheckSkipped      = "check-skipped"
	// IsoRolePolicies: a policy that lets rows be read applies to the runtime role and not to the check login, so what
	// the check saw is not what the app sees (ADR 0012 §18).
	IsoRolePolicies = "rls-role-policies"
	// IsoRoleUnproven: the check cannot show that the runtime role meets the policies the check login met: a
	// restrictive policy holds the check login and not the runtime role, or a condition looks at the role itself.
	IsoRoleUnproven = "rls-role-unproven"
	// IsoBudget: the check's time budget ended before this was counted.
	IsoBudget          = "budget"
	isolationSampleMax = 10 // organisations the function check uses
	isolationNoteMax   = 50 // findings of one code beyond this are summed into one line
)

// IsolationCodes are the codes a run gives a result for, in the order reports list them.
var IsolationCodes = []string{IsoMapMismatch, IsoUnmappedTable, IsoUnmappedTenantCol, IsoNullableTenant, IsoNullTenant,
	IsoUnknownTenant, IsoCrossTenantParent, IsoOrphanRows, IsoRLSOff, IsoRLSNotForced, IsoNoPolicy, IsoRuntimeUnnamed,
	IsoRuntimeMissing, IsoRuntimeSuperuser, IsoRuntimeBypassRLS, IsoRuntimeOwner, IsoRLSLeak, IsoRLSOpen,
	IsoRLSNullVisible, IsoRLSUntested, IsoRolePolicies, IsoRoleUnproven, IsoCountFailed, IsoBudget, IsoRowsNotCounted,
	IsoCheckSkipped}

// rlsCodes are the codes that only mean something when the map names tables protected by row-level security.
var rlsCodes = []string{IsoRLSOff, IsoRLSNotForced, IsoNoPolicy, IsoRuntimeUnnamed, IsoRuntimeMissing,
	IsoRuntimeSuperuser, IsoRuntimeBypassRLS, IsoRuntimeOwner, IsoRLSLeak, IsoRLSOpen, IsoRLSNullVisible, IsoRLSUntested,
	IsoRolePolicies, IsoRoleUnproven}

// Results of one code.
const (
	CheckPass     = "pass"
	CheckFail     = "fail"
	CheckUnproven = "unproven"
	CheckNoted    = "noted"
	CheckSkipped  = "skipped" // nothing in this map for the code to look at
)

// IsolationFinding is one thing the check found. Count is how many rows (up to the cap) when the finding is about
// rows; the rows themselves are never part of a report.
type IsolationFinding struct {
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	Table    string   `json:"table,omitempty"`
	Column   string   `json:"column,omitempty"`
	Count    int64    `json:"count,omitempty"`
	// AtLeast is true when Count stopped at the cap.
	AtLeast bool   `json:"at_least,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// IsolationCheck is the result for one code: pass, fail, unproven, noted, or skipped.
type IsolationCheck struct {
	Code     string `json:"code"`
	Result   string `json:"result"`
	Findings int    `json:"findings"`
}

// Function states of a table (IsolationTable.Function).
const (
	FunctionShown    = "shown"     // two organisations hold rows, and one session saw only its own
	FunctionNotShown = "not-shown" // no two organisations held rows here, or the login bypasses the policies
	FunctionLeaks    = "leaks"     // a session saw another organisation's rows
	FunctionApp      = "app"       // the map says the app's code separates this table, not the database
	FunctionNone     = "not-run"   // the table could not be counted
)

// IsolationTable is what one mapped table showed.
type IsolationTable struct {
	Table      string `json:"table"`
	Protection string `json:"protection"`
	RLS        bool   `json:"rls"`
	Forced     bool   `json:"forced"`
	Policies   int    `json:"policies"`
	Function   string `json:"function"`
}

// IsolationReport is the isolation part of a report (kind isolation).
type IsolationReport struct {
	// Protection is the service's declared protection.
	Protection  string `json:"protection"`
	RuntimeRole string `json:"runtime_role,omitempty"`
	RLSTables   int    `json:"rls_tables"`
	AppTables   int    `json:"app_tables"`
	// Sampled is how many organisations the function check used.
	Sampled int `json:"organisations_sampled"`
	// Proven is true when the function check showed, on every table the map says the database protects, that a
	// session set to one organisation saw only its rows while another organisation held rows. Without it a passing
	// run is not possible when the map names tables protected by row-level security.
	Proven bool `json:"function_shown"`
	// ShownTables is on how many of those tables the function check showed it.
	ShownTables int `json:"shown_tables"`
	// OpenChecked is true when the check also looked at what a session sees with the organisation's setting unset.
	OpenChecked bool `json:"open_checked"`
	// NotCounted lists the tables whose rows the login cannot see through row-level security: counts of null,
	// unknown and orphaned organisation ids were not made for them.
	NotCounted []string           `json:"not_counted,omitempty"`
	Checks     []IsolationCheck   `json:"checks"`
	Tables     []IsolationTable   `json:"tables"`
	Findings   []IsolationFinding `json:"findings"`
}

// effectiveProtection is a table's protection: its own entry, or the service's.
func (p *Plan) effectiveProtection(t Table) string {
	if t.Protection != "" {
		return t.Protection
	}
	return p.m.Protection
}

// isoSession is a read-only transaction the check reopens when a statement ends it.
type isoSession struct {
	p      *Plan
	c      *pgx.Conn
	o      Options
	b      budget
	tenant string // "" with unset: the {tenant_id} settings are left out
	unset  bool
	tx     pgx.Tx
}

func (s *isoSession) open(ctx context.Context) error {
	if s.tx != nil {
		return nil
	}
	if s.c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return errSimpleProtocol
	}
	tx, err := s.c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	if err := setLimits(ctx, tx, s.b.limit(s.o)); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(s.p.m.Session)) {
		v := s.p.m.Session[k]
		if v == tenantIDToken {
			if s.unset {
				continue
			}
			v = s.tenant
		}
		if _, err := tx.Exec(ctx, sqlSetConfig, k, v); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return err
		}
	}
	s.tx = tx
	return nil
}

func (s *isoSession) close(ctx context.Context) {
	if s.tx != nil {
		_ = s.tx.Rollback(context.WithoutCancel(ctx))
		s.tx = nil
	}
}

// count runs a statement that answers one number, in a transaction of its own: no lock on the app's tables is held
// longer than one statement, so that the app's own migrations do not wait behind the check. The error is the
// statement's own, or errBudget when the check's time budget has ended; ctx and a closed connection end the whole run.
func (s *isoSession) count(ctx context.Context, st stmt, tenant string) (int64, error) {
	if s.b.over() {
		return 0, errBudget
	}
	if err := s.open(ctx); err != nil {
		return 0, &sessionError{err}
	}
	defer s.close(ctx)
	var n int64
	if err := s.tx.QueryRow(ctx, st.SQL, st.values(tenant)...).Scan(&n); err != nil {
		if ctx.Err() != nil || s.c.IsClosed() {
			return 0, &sessionError{err}
		}
		if s.b.over() {
			return 0, errBudget
		}
		return 0, err
	}
	return n, nil
}

// sessionError is a failure that ends the run: the connection, the settings or the time.
type sessionError struct{ err error }

func (e *sessionError) Error() string { return e.err.Error() }
func (e *sessionError) Unwrap() error { return e.err }

type isoRun struct {
	p        *Plan
	rep      *IsolationReport
	b        budget
	findings []IsolationFinding
}

func (r *isoRun) add(f IsolationFinding) { r.findings = append(r.findings, f) }

// failedStatement turns a statement's error into a finding by its SQLSTATE, naming the table.
func failedStatement(table, what string, err error) IsolationFinding {
	f := IsolationFinding{Code: IsoCountFailed, Severity: SeverityUnproven, Table: table}
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, errBudget):
		f.Code, f.Detail = IsoBudget, what+": not counted, the check's time budget ended (too large for the budget)"
	case errors.As(err, &pg):
		f.Detail = what + ": the database refused it (SQLSTATE " + pg.Code + ")"
	case errors.Is(err, context.DeadlineExceeded):
		f.Detail = what + ": ran out of time"
	default:
		f.Detail = what + ": failed"
	}
	return f
}

// Isolation runs the isolation check (ADR 0012 §8): the structure the catalogue shows, the login the app runs as, the
// counts that need no row-level security to be seen through, and the function check, per sampled organisation, in
// read-only transactions with the map's session settings for it. It never changes a row or a setting beyond a
// transaction. The report's result is passed, findings, unproven or failed; the error is non-nil only when the run
// could not finish.
func (p *Plan) Isolation(ctx context.Context, c *pgx.Conn, sample []uuid.UUID, o Options) (Report, error) {
	r := p.newReport(KindIsolation, uuid.Nil, o)
	r.TenantID = ""
	rep := &IsolationReport{Protection: p.m.Protection, RuntimeRole: p.m.RuntimeRole, Checks: []IsolationCheck{},
		Tables: []IsolationTable{}, Findings: []IsolationFinding{}}
	r.Isolation = rep
	run := &isoRun{p: p, rep: rep, b: newBudget(o)}
	fail := func(err error) (Report, error) {
		r.Result, r.Error = ResultFailed, runError(err, "")
		finish(&r)
		return r, err
	}
	if c.Config().DefaultQueryExecMode == pgx.QueryExecModeSimpleProtocol {
		return fail(errSimpleProtocol)
	}
	// the tables, as the plan and the catalogue say; nothing connects here
	rlsTables := p.isoTables(run)
	p.isoPlanFindings(run)
	p.isoUnmapped(run)
	p.isoStructure(run)

	if err := run.runtime(ctx, c, rlsTables); err != nil {
		return fail(err)
	}
	quality := &isoSession{p: p, c: c, o: o, b: run.b, unset: true}
	defer quality.close(ctx)
	if err := run.quality(ctx, quality); err != nil {
		return fail(err)
	}
	quality.close(ctx)
	if len(rlsTables) > 0 {
		if len(sample) > isolationSampleMax {
			sample = sample[:isolationSampleMax]
		}
		if err := run.function(ctx, c, o, rlsTables, sample); err != nil {
			return fail(err)
		}
	}
	run.finish(&r, len(rlsTables) > 0)
	finish(&r)
	return r, nil
}

// isoTables lists each mapped table with its protection, and returns the ones the database is to protect and that
// could be compiled.
func (p *Plan) isoTables(run *isoRun) []PlanTable {
	var rls []PlanTable
	for _, t := range p.Tables {
		prot := p.effectiveProtection(t.entry)
		it := IsolationTable{Table: t.Name, Protection: prot, RLS: t.RLS, Forced: t.ForceRLS, Policies: t.Policies,
			Function: FunctionNone}
		switch {
		case prot != ProtectionRLS:
			run.rep.AppTables++
			it.Function = FunctionApp
		default:
			run.rep.RLSTables++
			if t.ok {
				rls = append(rls, t)
			}
		}
		run.rep.Tables = append(run.rep.Tables, it)
	}
	return rls
}

// isoPlanFindings takes the plan's findings that stop counting into the report: the map does not fit the database.
func (p *Plan) isoPlanFindings(run *isoRun) {
	for _, f := range p.Findings {
		if f.Counting != EffectFails {
			continue
		}
		d := f.Code
		if f.Detail != "" {
			d += ": " + f.Detail
		}
		run.add(IsolationFinding{Code: IsoMapMismatch, Severity: SeverityFails, Table: f.Table, Column: f.Column,
			Detail: d})
	}
}

// tenantColumnNames are the names an organisation's column commonly has, besides the ones the map itself uses.
var tenantColumnNames = []string{"tenant_id", "org_id", "organization_id", "organisation_id", "tenant", "matura_tenant_id"}

// isoUnmapped finds the tables of the map's schemas that the map does not name, and says which of them hold a
// column that looks like an organisation's: the case the audit fears most, a table with data of organisations that
// nothing protects or deletes.
func (p *Plan) isoUnmapped(run *isoRun) {
	names := map[string]bool{}
	for _, name := range tenantColumnNames {
		names[name] = true
	}
	for _, t := range p.m.Tables {
		if t.Form() != FormParent {
			names[t.Column] = true
		}
	}
	for _, f := range p.Findings {
		if f.Code != FindUnmappedTable {
			continue
		}
		rel := p.cat.relations[f.Table]
		var cols []string
		if rel != nil {
			for name := range rel.columns {
				if names[name] {
					cols = append(cols, name)
				}
			}
		}
		slices.Sort(cols)
		if len(cols) == 0 {
			run.add(IsolationFinding{Code: IsoUnmappedTable, Severity: SeverityFails, Table: f.Table,
				Detail: "the map names this table in neither tables nor shared"})
			continue
		}
		run.add(IsolationFinding{Code: IsoUnmappedTenantCol, Severity: SeverityFails, Table: f.Table, Column: cols[0],
			Detail: "the table has " + strings.Join(cols, ", ") + " and the map names it in neither tables nor shared: " +
				"it may hold organisations' rows that nothing here protects"})
	}
}

// isoStructure reads what the catalogue shows without a single count: nullable organisation columns, and row-level
// security on the tables the map says the database protects.
func (p *Plan) isoStructure(run *isoRun) {
	for _, t := range p.Tables {
		rel := p.cat.relations[t.Name]
		if rel == nil {
			continue
		}
		if col := rel.column(t.entry.Column); col != nil && !col.notNull {
			run.add(IsolationFinding{Code: IsoNullableTenant, Severity: SeverityNoted, Table: t.Name,
				Column: t.entry.Column, Detail: "the column may hold null: such rows belong to no organisation"})
		}
		if p.effectiveProtection(t.entry) != ProtectionRLS {
			continue
		}
		switch {
		case !t.RLS:
			run.add(IsolationFinding{Code: IsoRLSOff, Severity: SeverityFails, Table: t.Name,
				Detail: "the map says the database protects this table, and row-level security is not enabled"})
		case !t.ForceRLS:
			run.add(IsolationFinding{Code: IsoRLSNotForced, Severity: SeverityFails, Table: t.Name,
				Detail: "row-level security is enabled but not forced: the table's owner reads every row"})
		}
		if t.RLS && t.Policies == 0 {
			run.add(IsolationFinding{Code: IsoNoPolicy, Severity: SeverityFails, Table: t.Name,
				Detail: "row-level security is enabled and the table has no policy"})
		}
	}
}

// runtime checks the login the app's requests use: it must exist, and must not be able to see past the policies.
func (r *isoRun) runtime(ctx context.Context, c *pgx.Conn, rlsTables []PlanTable) error {
	p := r.p
	if r.rep.RLSTables == 0 {
		return nil
	}
	if p.m.RuntimeRole == "" {
		r.add(IsolationFinding{Code: IsoRuntimeUnnamed, Severity: SeverityUnproven,
			Detail: "the map has no runtime_role: Matura cannot tell whether the login the app uses bypasses " +
				"row-level security or owns the tables"})
		return nil
	}
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	if err := setLimits(ctx, tx, Options{}); err != nil {
		return err
	}
	var oid uint32
	var super, bypass, memberSuper, memberBypass bool
	err = tx.QueryRow(ctx, sqlRuntimeRole, p.m.RuntimeRole).Scan(&oid, &super, &bypass, &memberSuper, &memberBypass)
	if errors.Is(err, pgx.ErrNoRows) {
		r.add(IsolationFinding{Code: IsoRuntimeMissing, Severity: SeverityFails, Detail: "the role named by runtime_role " +
			"does not exist in this database's server"})
		return nil
	}
	if err != nil {
		return err
	}
	if super || memberSuper {
		d := "the runtime role is a superuser"
		if !super {
			d = "the runtime role is a member of a superuser role"
		}
		r.add(IsolationFinding{Code: IsoRuntimeSuperuser, Severity: SeverityFails, Detail: d + ": it bypasses every policy"})
	}
	if bypass || memberBypass {
		d := "the runtime role has BYPASSRLS"
		if !bypass {
			d = "the runtime role is a member of a role with BYPASSRLS"
		}
		r.add(IsolationFinding{Code: IsoRuntimeBypassRLS, Severity: SeverityFails, Detail: d + ": it bypasses every policy"})
	}
	oids := make([]uint32, 0, len(rlsTables))
	byOID := map[uint32]string{}
	for _, t := range rlsTables {
		if rel := p.cat.relations[t.Name]; rel != nil {
			oids = append(oids, rel.oid)
			byOID[rel.oid] = t.Name
		}
	}
	rows, _ := tx.Query(ctx, sqlRuntimeOwns, oid, oids)
	owned, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return err
	}
	for _, o := range owned {
		r.add(IsolationFinding{Code: IsoRuntimeOwner, Severity: SeverityFails, Table: byOID[o],
			Detail: "the runtime role owns this table or belongs to the role that does, and the owner is not held to " +
				"row-level security unless it is forced and the role has no way round it"})
	}
	return r.rolePolicies(ctx, tx, oid, oids, byOID)
}

// rolePolicies compares the policies that govern reading for the runtime role with those the check login meets. The
// function check shows what the check login sees; that says something about the app's own login only when the app's
// login sees no more: every permissive policy (which lets rows be read) that applies to the runtime role applies to
// the check login too, and every restrictive one (which narrows them) that holds the check login holds the runtime
// role too. A policy whose condition looks at the role itself cannot be shown from another login.
func (r *isoRun) rolePolicies(ctx context.Context, tx pgx.Tx, role uint32, oids []uint32, byOID map[uint32]string) error {
	rows, err := tx.Query(ctx, sqlRuntimePolicies, role, oids, roleCondition)
	if err != nil {
		return err
	}
	var rel uint32
	var name string
	var permissive, runtime, checker, roleBound bool
	_, err = pgx.ForEachRow(rows, []any{&rel, &name, &permissive, &runtime, &checker, &roleBound}, func() error {
		table, policy := byOID[rel], printable(name)
		switch {
		case permissive && runtime && !checker:
			r.add(IsolationFinding{Code: IsoRolePolicies, Severity: SeverityFails, Table: table,
				Detail: "the policy " + policy + " lets the runtime role read rows and does not apply to the check " +
					"login: what the check saw is not what the app sees"})
		case !permissive && checker && !runtime:
			r.add(IsolationFinding{Code: IsoRoleUnproven, Severity: SeverityUnproven, Table: table,
				Detail: "the restrictive policy " + policy + " holds the check login and not the runtime role: the " +
					"check cannot show that the app sees no more than it did"})
		case roleBound && (runtime || checker):
			r.add(IsolationFinding{Code: IsoRoleUnproven, Severity: SeverityUnproven, Table: table,
				Detail: "the condition of the policy " + policy + " looks at the role itself, so what the check " +
					"login sees says nothing about the runtime role"})
		}
		return nil
	})
	return err
}

// printable replaces control and format characters of a name read from the catalogue, for a report.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || invisible(r) {
			return '?'
		}
		return r
	}, s)
}

// quality makes the counts that need the login to see every row of a table: null organisation ids, ids that are no
// organisation of the app, children under a parent of another organisation, and rows that match no parent. A table
// the login sees through row-level security is left out and listed, because a count of zero there would prove nothing.
func (r *isoRun) quality(ctx context.Context, s *isoSession) error {
	p := r.p
	contractSchema := ""
	for _, c := range p.Contract {
		if strings.HasSuffix(c.Name, ".matura_tenant") {
			contractSchema, _, _ = strings.Cut(c.Name, ".")
		}
	}
	entries := map[string]PlanTable{}
	for _, t := range p.Tables {
		entries[t.Name] = t
	}
	canRead := func(table, column string) bool {
		rel := p.cat.relations[table]
		col := rel.column(column)
		return rel != nil && col != nil && col.canRead
	}
	one := func(t PlanTable, code string, sev Severity, st stmt, column, detail string) error {
		n, err := s.count(ctx, st, "")
		var se *sessionError
		switch {
		case errors.As(err, &se):
			return err
		case err != nil:
			r.add(failedStatement(t.Name, code, err))
		case n > 0:
			r.add(IsolationFinding{Code: code, Severity: sev, Table: t.Name, Column: column, Count: n,
				AtLeast: n >= isolationCap, Detail: detail})
		}
		return nil
	}
	for _, t := range p.Tables {
		if !t.ok {
			continue
		}
		if t.RLSSubject {
			r.rep.NotCounted = append(r.rep.NotCounted, t.Name)
			continue
		}
		col := t.entry.Column
		if !canRead(t.Name, col) {
			continue
		}
		chain := t.chain
		if err := one(t, IsoNullTenant, SeverityNoted, isoNullStmt(chain[0]), col,
			"rows whose organisation (or link) column is null"); err != nil {
			return err
		}
		switch t.Form {
		case FormDirect:
			if contractSchema != "" {
				if err := one(t, IsoUnknownTenant, SeverityNoted, isoUnknownStmt(chain[0], contractSchema), col,
					"rows whose organisation is not one the app's matura_tenant table knows"); err != nil {
					return err
				}
			}
		case FormPrefix:
			if err := one(t, IsoOrphanRows, SeverityNoted, isoOrphanPrefixStmt(chain[0]), col,
				"rows whose value does not have the form the map describes"); err != nil {
				return err
			}
		case FormParent:
			if t.entry.Link != LinkSoft {
				break
			}
			parent := entries[t.entry.Parent]
			if parent.Name == "" || len(chain) < 2 {
				break
			}
			if parent.RLSSubject || !canRead(parent.Name, t.entry.ParentColumn) {
				r.add(IsolationFinding{Code: IsoCheckSkipped, Severity: SeverityNoted, Table: t.Name, Column: col,
					Detail: "rows without a parent were not counted: the check login cannot see all of " + parent.Name})
				break
			}
			if err := one(t, IsoOrphanRows, SeverityNoted, isoOrphanSoftStmt(chain[0], chain[1]), col,
				"rows whose parent does not exist"); err != nil {
				return err
			}
		}
	}
	return r.crossParents(ctx, s, canRead)
}

// crossLink is a foreign key between two mapped tables that each have an organisation column of their own.
type crossLink struct {
	child, parent  PlanTable
	fkColumn       string // in the child
	refColumn      string // in the parent
	parentTenantCo string // the parent's organisation column
}

// crossLinks finds the foreign keys the cross-tenant-parent count can look at: one column to one column, between two
// tables of the direct form that compiled, with organisation columns of one type family.
func (p *Plan) crossLinks() []crossLink {
	entries := map[string]PlanTable{}
	for _, t := range p.Tables {
		entries[t.Name] = t
	}
	var out []crossLink
	for _, fk := range p.cat.foreignKeys {
		from, to := p.cat.byOID[fk.from], p.cat.byOID[fk.to]
		if from == nil || to == nil || len(fk.cols) != 1 || len(fk.refCols) != 1 {
			continue
		}
		child, parent := entries[joinTable(from.schema, from.name)], entries[joinTable(to.schema, to.name)]
		if !child.ok || !parent.ok || child.Form != FormDirect || parent.Form != FormDirect || child.Name == parent.Name {
			continue
		}
		fkCol, refCol := from.byNum[fk.cols[0]], to.byNum[fk.refCols[0]]
		cc, pc := from.column(child.entry.Column), to.column(parent.entry.Column)
		if fkCol == nil || refCol == nil || cc == nil || pc == nil || cc.family != pc.family {
			continue
		}
		out = append(out, crossLink{child: child, parent: parent, fkColumn: fkCol.name, refColumn: refCol.name,
			parentTenantCo: pc.name})
	}
	return out
}

// crossParents counts the rows of a table with its own organisation column whose foreign key points at a row of
// another table, also with its own column, that names another organisation.
func (r *isoRun) crossParents(ctx context.Context, s *isoSession, canRead func(table, column string) bool) error {
	for _, l := range r.p.crossLinks() {
		if l.child.RLSSubject || l.parent.RLSSubject {
			continue
		}
		if !canRead(l.child.Name, l.fkColumn) || !canRead(l.parent.Name, l.refColumn) ||
			!canRead(l.parent.Name, l.parentTenantCo) {
			r.add(IsolationFinding{Code: IsoCheckSkipped, Severity: SeverityNoted, Table: l.child.Name, Column: l.fkColumn,
				Detail: "the link to " + l.parent.Name + " was not checked: the check login may not read its columns " +
					"(matura data grants --from-database adds them)"})
			continue
		}
		st := isoCrossStmt(l.child.chain[0], l.fkColumn, l.parent.chain[0], l.refColumn)
		n, err := s.count(ctx, st, "")
		var se *sessionError
		switch {
		case errors.As(err, &se):
			return err
		case err != nil:
			r.add(failedStatement(l.child.Name, IsoCrossTenantParent, err))
		case n > 0:
			r.add(IsolationFinding{Code: IsoCrossTenantParent, Severity: SeverityFails, Table: l.child.Name,
				Column: l.fkColumn, Count: n, AtLeast: n >= isolationCap, Detail: "rows whose " + l.fkColumn + " points at a row of " + l.parent.Name +
					" that names another organisation"})
		}
	}
	return nil
}

// function is the function check: what sessions see, from the login's side. With the settings of one organisation a
// session must see none of another's rows; with the organisation's settings left out it must see none at all. A table
// is shown to be protected when one session saw only its own rows while another organisation held rows.
func (r *isoRun) function(ctx context.Context, c *pgx.Conn, o Options, tables []PlanTable, sample []uuid.UUID) error {
	p := r.p
	type cell struct{ own, other, null int64 }
	seen := map[string][]cell{} // table: a cell per sampled organisation; own < 0: not counted
	for _, t := range tables {
		seen[t.Name] = make([]cell, len(sample))
		for i := range seen[t.Name] {
			seen[t.Name][i] = cell{own: -1}
		}
	}
	family := p.m.Tenant.Type
	bypassed := p.Who.Superuser || p.Who.BypassRLS
	for i, org := range sample {
		id := org.String()
		s := &isoSession{p: p, c: c, o: o, b: r.b, tenant: id}
		for _, t := range tables {
			if !t.RLSSubject {
				continue
			}
			own, err := s.count(ctx, isoOwnStmt(t.chain, family), id)
			var se *sessionError
			if errors.As(err, &se) {
				s.close(ctx)
				return err
			}
			if err != nil {
				r.add(failedStatement(t.Name, "the function check", err))
				continue
			}
			other, err := s.count(ctx, isoOtherStmt(t.chain, family), id)
			if errors.As(err, &se) {
				s.close(ctx)
				return err
			}
			if err != nil {
				r.add(failedStatement(t.Name, "the function check", err))
				continue
			}
			cl := cell{own: own, other: other}
			if t.Form == FormDirect {
				n, err := s.count(ctx, isoNullVisibleStmt(t.chain[0]), id)
				if errors.As(err, &se) {
					s.close(ctx)
					return err
				}
				if err == nil {
					cl.null = n
				}
			}
			seen[t.Name][i] = cl
		}
		s.close(ctx)
	}
	r.rep.Sampled = len(sample)

	// a session that sets none of the organisation's settings
	open := &isoSession{p: p, c: c, o: o, b: r.b, unset: true}
	defer open.close(ctx)
	for _, t := range tables {
		if !t.RLSSubject {
			continue
		}
		n, err := open.count(ctx, isoVisibleStmt(t.chain[0].schema, t.chain[0].table), "")
		var se *sessionError
		switch {
		case errors.As(err, &se):
			return err
		case err != nil:
			r.add(failedStatement(t.Name, "the check with the organisation unset", err))
		case n > 0:
			r.add(IsolationFinding{Code: IsoRLSOpen, Severity: SeverityFails, Table: t.Name, Count: n,
				AtLeast: n >= isolationCap, Detail: "a session that names no organisation sees rows of this table"})
		}
	}
	r.rep.OpenChecked = true

	state := map[string]string{}
	for _, t := range tables {
		cells := seen[t.Name]
		var maxOther, maxNull int64
		leaks := false
		withRows, ownOnly := 0, 0
		for _, cl := range cells {
			if cl.own < 0 {
				continue
			}
			if cl.other > 0 {
				leaks = true
				maxOther = max(maxOther, cl.other)
			}
			maxNull = max(maxNull, cl.null)
			if cl.own > 0 {
				withRows++
				if cl.other == 0 {
					ownOnly++
				}
			}
		}
		switch {
		case !t.RLSSubject:
			state[t.Name] = FunctionNotShown
			r.add(IsolationFinding{Code: IsoRLSUntested, Severity: SeverityUnproven, Table: t.Name,
				Detail: "row-level security does not apply to the check login on this table" + map[bool]string{true: " (it bypasses it)",
					false: ""}[bypassed] + ", so what a session sees says nothing about the policies"})
		case leaks:
			state[t.Name] = FunctionLeaks
			r.add(IsolationFinding{Code: IsoRLSLeak, Severity: SeverityFails, Table: t.Name, Count: maxOther,
				AtLeast: maxOther >= isolationCap, Detail: "a session set to one organisation sees rows of another"})
		case withRows >= 2 && ownOnly >= 1:
			state[t.Name] = FunctionShown
		default:
			state[t.Name] = FunctionNotShown
			r.add(IsolationFinding{Code: IsoRLSUntested, Severity: SeverityUnproven, Table: t.Name,
				Detail: "fewer than two of the sampled organisations hold rows here, so hiding could not be shown"})
		}
		if maxNull > 0 && !leaks {
			r.add(IsolationFinding{Code: IsoRLSNullVisible, Severity: SeverityNoted, Table: t.Name, Count: maxNull,
				AtLeast: maxNull >= isolationCap,
				Detail:  "a session set to an organisation sees rows that belong to none"})
		}
	}
	for i := range r.rep.Tables {
		if st, ok := state[r.rep.Tables[i].Table]; ok {
			r.rep.Tables[i].Function = st
		}
	}
	return nil
}

// finish sets the checks, the result and the sorted, capped findings.
func (r *isoRun) finish(rep *Report, hasRLS bool) {
	iso := r.rep
	// the database protects the service only as far as the check showed it, table by table: every table the map says
	// the database protects must be shown, not one of them
	iso.ShownTables = 0
	for _, t := range iso.Tables {
		if t.Protection == ProtectionRLS && t.Function == FunctionShown {
			iso.ShownTables++
		}
	}
	iso.Proven = iso.RLSTables > 0 && iso.ShownTables == iso.RLSTables
	for _, t := range iso.Tables {
		if t.Protection == ProtectionRLS && t.Function != FunctionShown && t.Function != FunctionLeaks &&
			t.Function != FunctionNotShown {
			// not run (it did not compile, or the budget ended): say so, so that the result cannot pass
			r.findings = append(r.findings, IsolationFinding{Code: IsoRLSUntested, Severity: SeverityUnproven,
				Table: t.Table, Detail: "the function check did not run on this table"})
		}
	}
	findings := r.findings
	slices.SortStableFunc(findings, func(a, b IsolationFinding) int {
		return strings.Compare(a.Code+"\x00"+a.Table+"\x00"+a.Column, b.Code+"\x00"+b.Table+"\x00"+b.Column)
	})
	findings = slices.CompactFunc(findings, func(a, b IsolationFinding) bool { return a == b })
	byCode := map[string][]IsolationFinding{}
	for _, f := range findings {
		byCode[f.Code] = append(byCode[f.Code], f)
	}
	fails, unproven := false, false
	var out []IsolationFinding
	for _, code := range IsolationCodes {
		list := byCode[code]
		res := CheckPass
		switch {
		case len(list) == 0 && !hasRLS && slices.Contains(rlsCodes, code):
			res = CheckSkipped
		case len(list) > 0:
			res = CheckNoted
			for _, f := range list {
				switch f.Severity {
				case SeverityFails:
					res = CheckFail
				case SeverityUnproven:
					if res != CheckFail {
						res = CheckUnproven
					}
				}
			}
		}
		fails = fails || res == CheckFail
		unproven = unproven || res == CheckUnproven
		iso.Checks = append(iso.Checks, IsolationCheck{Code: code, Result: res, Findings: len(list)})
		if len(list) > isolationNoteMax {
			rest := list[isolationNoteMax:]
			list = list[:isolationNoteMax]
			sev := list[0].Severity
			for _, f := range rest {
				if f.Severity == SeverityFails {
					sev = SeverityFails
				}
			}
			list = append(list, IsolationFinding{Code: code, Severity: sev,
				Detail: fmt.Sprintf("and %d more tables", len(rest))})
		}
		out = append(out, list...)
	}
	iso.Findings = out
	rep.Totals.Tables = len(iso.Tables)
	switch {
	case fails:
		rep.Result = ResultFindings
	case unproven || (hasRLS && !iso.Proven):
		rep.Result = ResultUnproven
	default:
		rep.Result = ResultPassed
	}
	rep.Runner.Proven = iso.Proven
	rep.FinishedAt = time.Now().UTC()
}
