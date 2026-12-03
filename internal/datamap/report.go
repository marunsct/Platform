// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ReportFormat names the report's shape (ADR 0012 §6.1).
const ReportFormat = "matura.data.report/v1"

// Kinds of run.
const (
	KindPlan      = "plan"
	KindCheck     = "check"
	KindDelete    = "delete"
	KindClaim     = "claim"
	KindVouch     = "vouch"
	KindIsolation = "isolation"
	KindErase     = "erase" // erasing one person (W11)
)

// Results of a run.
const (
	ResultCounted    = "counted"     // plan: counts only
	ResultVerified   = "verified"    // check: nothing of the organisation's is left
	ResultRowsRemain = "rows_remain" // check: rows are left beyond what keep leaves
	ResultIncomplete = "incomplete"  // check: the map does not cover the database
	ResultUnproven   = "unproven"    // check: zero, where this run could not show that the login sees the rows
	// ResultUnapproved is a check that counted nothing left, against a map no person approved: Matura does not finish a
	// deletion by a map nobody reviewed (the store sets it; ADR 0012 §18).
	ResultUnapproved = "unapproved"
	ResultDeleted    = "deleted" // delete (W5): every row is gone but the kept ones, counted and proven
	ResultRunning    = "running" // delete (W5): the time budget ended between two batches
	ResultFailed     = "failed"  // the run could not finish

	// ResultErased is an erasure (W11) after which no marked table holds the person's rows of the organisation, or a
	// value to clear, beyond what keep leaves, counted and proven.
	ResultErased = "erased"
)

// Report is one run's result, safe for the organisation to read: names from the map, counts, times and codes, and
// never a row value, a column's content, a host name or a database's error text.
type Report struct {
	Format     string           `json:"format"`
	Kind       string           `json:"kind"`
	Result     string           `json:"result"`
	App        string           `json:"app,omitempty"`
	Service    string           `json:"service,omitempty"`
	TenantID   string           `json:"tenant_id,omitempty"`
	Map        MapInfo          `json:"map"`
	Runner     RunnerInfo       `json:"runner"`
	StartedAt  time.Time        `json:"started_at"`
	FinishedAt time.Time        `json:"finished_at"`
	DurationMS int64            `json:"duration_ms"`
	Totals     Totals           `json:"totals"`
	Tables     []TableReport    `json:"tables"`
	Shared     []TableReport    `json:"shared,omitempty"`
	Contract   []ContractReport `json:"contract,omitempty"`
	Files      []FileReport     `json:"files,omitempty"`
	Findings   []Finding        `json:"findings"`
	// Isolation is the part of an isolation run's report (kind isolation).
	Isolation *IsolationReport `json:"isolation,omitempty"`
	Error     *RunError        `json:"error"`
	// DryRun is a deletion that counted in the order it would delete, and wrote nothing (W5).
	DryRun bool `json:"dry_run,omitempty"`
}

// MapInfo names the map a run used.
type MapInfo struct {
	Hash    string `json:"hash"`
	Version int    `json:"version"`
	Tables  int    `json:"tables"`
	By      string `json:"by"`
}

// RunnerInfo says who ran and with what login.
type RunnerInfo struct {
	By     string `json:"by"` // matura, agent, app, operator, cli
	Engine string `json:"engine"`
	Login  Login  `json:"login"`
	// RLSSubject is true when row-level security applies to the login on at least one mapped table, so that a zero
	// count there proves nothing until the login is shown to see rows of that table.
	RLSSubject bool `json:"rls_subject"`
	// Proven is true when this run showed, for every mapped table where row-level security applies to the login, that
	// the login sees rows of that table (TableReport.Proof), and that it reads the app's live data at all (SawLive).
	Proven bool `json:"proven"`
	// SawRows is true when this run counted a row in a table where row-level security applies to the login: what a
	// caller records as the login's last proof (app_data_login.proven_at, W6). It is shown, never relied on.
	SawRows bool `json:"saw_rows"`
	// SawLive is true when this run (or the organisation's count before the deletion, with the same login and map)
	// saw a row of a live organisation in some mapped table: the login reads the app's live database, not an empty
	// copy or one with other organisations.
	SawLive bool `json:"saw_live"`
	// Unproven lists the tables where row-level security applies to the login and nothing showed that it sees their
	// rows: a zero there proves nothing.
	Unproven []string `json:"unproven_tables,omitempty"`
	// LoginID is the registered login the run used (the provisioner sets it), so that a later run can tell whether
	// an earlier count was made with the same login.
	LoginID string `json:"login_id,omitempty"`
}

// Totals add up every table.
type Totals struct {
	Tables    int   `json:"tables"`
	Counted   int64 `json:"counted"`
	Deleted   int64 `json:"deleted"`
	Kept      int64 `json:"kept"`
	Remaining int64 `json:"remaining"`
	// Cleared are the rows whose person.clear columns an erasure set to null (W11).
	Cleared int64 `json:"cleared,omitempty"`
}

// TableReport is one table's counts. Remaining is Counted minus Kept, until something is deleted.
type TableReport struct {
	Table     string `json:"table"`
	Order     int    `json:"order"`
	Counted   int64  `json:"counted"`
	Deleted   int64  `json:"deleted"`
	Kept      int64  `json:"kept"`
	Remaining int64  `json:"remaining"`
	Batches   int    `json:"batches"`
	MS        int64  `json:"ms"`
	// Proof says, for a table where row-level security applies to the login, what showed that the login sees its
	// rows: "rows" (this run counted the organisation's rows), "before" (the count before the deletion did, with the
	// same login, map and policies), "other" (this run saw another live organisation's rows), or "none".
	Proof string `json:"proof,omitempty"`
	// Policies is a fingerprint of the table's row-level security policies when the count was made, so that a later
	// run can tell whether they changed.
	Policies string `json:"policies,omitempty"`
	// Carried is true when the count was taken over from an earlier run of the same binding that ran out of its time
	// budget, with the same login and map, and found nothing left in this table.
	Carried bool `json:"carried,omitempty"`
	// NotCounted is true when the run's time budget ended before this table was counted.
	NotCounted bool `json:"not_counted,omitempty"`
	// Erase is what an erasure does to the person's rows of the table (W11): delete or clear. Counted, Remaining are
	// then the person's rows (erase: delete) or those still holding a value to clear (erase: clear), and Cleared the
	// rows cleared.
	Erase   string `json:"erase,omitempty"`
	Cleared int64  `json:"cleared,omitempty"`
}

// ContractReport is one of Matura's contract tables.
type ContractReport struct {
	Table     string `json:"table"`
	Counted   int64  `json:"counted"`
	Deleted   int64  `json:"deleted"`
	Kept      int64  `json:"kept"`
	Remaining int64  `json:"remaining"`
}

// FileReport is one files root (the agent, W8).
type FileReport struct {
	Root  string `json:"root"`
	Found int    `json:"found"`
	// Deleted are the entries removed; Skipped those a rule refused (a name outside the name rule, a symbolic link, an
	// entry of the wrong kind), which nothing removes; Failed those the disk refused, which stop the deletion.
	Deleted int `json:"deleted"`
	Skipped int `json:"skipped,omitempty"`
	Failed  int `json:"failed"`
}

// RunError says why a run failed, by code: the SQLSTATE, the table and the constraint, never Postgres's message
// (which can hold row values).
type RunError struct {
	// lock-timeout, count-guard, busy, unreachable, login-refused, sqlstate, plan, budget (the run's time budget ended
	// before every table was counted); for a deletion also: confirmation (no confirmation that this organisation is
	// being deleted), login (a check login cannot delete), cross-reference (a cascade guard found another row pointing
	// at the organisation's), interrupted (the caller cancelled), progress (saving progress failed), rows-remain and
	// unproven (the count after the deletion)
	Code       string `json:"code"`
	SQLState   string `json:"sqlstate,omitempty"`
	Table      string `json:"table,omitempty"`
	Constraint string `json:"constraint,omitempty"`
}

// runError turns an error into codes, dropping every text Postgres wrote.
func runError(err error, table string) *RunError {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		e := &RunError{Code: "sqlstate", SQLState: pg.Code, Table: table, Constraint: pg.ConstraintName}
		switch pg.Code {
		case "55P03":
			e.Code = "lock-timeout"
		case "28P01", "28000":
			e.Code = "login-refused"
		}
		return e
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &RunError{Code: "sqlstate", SQLState: "57014", Table: table}
	}
	// the connection broke, or the server went away: nothing Postgres said
	return &RunError{Code: "unreachable", Table: table}
}

// add sums a table into the totals.
func (t *Totals) add(r TableReport) {
	t.Counted += r.Counted
	t.Deleted += r.Deleted
	t.Kept += r.Kept
	t.Remaining += r.Remaining
	t.Cleared += r.Cleared
}
