// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/version"
)

// Counting an organisation's rows in an app's own database (ADR 0012 §5.3, package W6). This file is the only place in
// maturad, besides the drivers, that connects to a database outside Matura's own, and it connects only with a login an
// operator registered, read-only. The statements are written by internal/datamap, which opens nothing itself.

// DefaultDataTimeout bounds one count, so that a slow or silent database costs the loop's other work no more than this.
// It is the count's time budget (datamap.Options.Budget): a check that runs out says so and the next goes on from
// there; the connection gets budgetMargin more to finish the statement under way.
const DefaultDataTimeout = time.Minute

// budgetMargin is how much longer than its budget a run's context lives: the engine starts no statement after the
// budget and cuts each statement's time-out to what is left, so the margin is only for the end of the last one.
const budgetMargin = 15 * time.Second

// dataDialTimeout is how long a connection to an app's database may take to open.
const dataDialTimeout = 10 * time.Second

// connectData opens a connection with a registered login. It uses the extended protocol (the engine refuses the simple
// one), and every address the host resolves to is checked first: link-local and metadata addresses are refused, while
// private ones are not (a registered login is an operator's entry, ADR 0012 §7.1).
func connectData(ctx context.Context, l store.DataLoginAccess) (*pgx.Conn, error) {
	return connectDataAs(ctx, l, "matura check")
}

// connectDataAs is connectData with the application name the server shows for the session. Each call opens a
// connection of its own, straight to the address given: never one of a pool, so that a session-level advisory lock
// taken on it (a deletion's) is held by this session alone and ends with it (W5 review, finding 10).
func connectDataAs(ctx context.Context, l store.DataLoginAccess, name string) (*pgx.Conn, error) {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(l.Username, l.Password),
		Host: net.JoinHostPort(strings.Trim(l.Host, "[]"), strconv.Itoa(l.Port)), Path: "/" + l.Database,
		RawQuery: "sslmode=" + url.QueryEscape(l.SSLMode)}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, errors.New("the login's address cannot be used") // the parser's message may quote the password
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.ConnectTimeout = dataDialTimeout
	cfg.RuntimeParams["application_name"] = name
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, errors.New("the host has no address")
		}
		for _, ip := range ips {
			if err := store.CheckDataNetIP(ip.IP); err != nil {
				return nil, err
			}
		}
		d := net.Dialer{Timeout: dataDialTimeout}
		var last error
		for _, ip := range ips {
			c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
	return pgx.ConnectConfig(ctx, cfg)
}

// failedReport is the report of a count that could not be made: the map's hash and a code, never a server's own text.
func failedReport(j store.DataJob, code string) datamap.Report {
	now := time.Now().UTC()
	tenant := j.TenantID.String()
	if j.Kind == datamap.KindIsolation { // an isolation check belongs to the app, not to an organisation
		tenant = ""
	}
	return datamap.Report{Format: datamap.ReportFormat, Kind: j.Kind, Result: datamap.ResultFailed, App: j.AppSlug,
		Service: j.Service, TenantID: tenant,
		Map:       datamap.MapInfo{Hash: j.Map.Hash(), Version: 1, Tables: len(j.Map.Tables), By: j.Map.Delete.By},
		Runner:    datamap.RunnerInfo{By: "matura", Engine: version.Get().Version, Login: datamap.LoginCheck},
		StartedAt: now, FinishedAt: now, Tables: []datamap.TableReport{}, Findings: []datamap.Finding{},
		Error: &datamap.RunError{Code: code}}
}

// dataTimeout is how long one count may take.
func (p *Provisioner) dataTimeout() time.Duration {
	if p.DataTimeout > 0 {
		return p.DataTimeout
	}
	return DefaultDataTimeout
}

// nextData makes the next count that is due, and says whether there was one (ADR 0012 §5.3): an operator's queued plan
// or check, the check of a binding whose app said its data is gone, or the "before" count of an organisation being
// deleted. One count per turn, bounded in time, so that roles and passwords keep theirs.
func (p *Provisioner) nextData(ctx context.Context) (bool, error) {
	j, err := p.Store.NextDataJob(ctx, p.Keys)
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
	jctx, cancel := context.WithTimeout(ctx, p.dataTimeout()+budgetMargin)
	defer cancel()
	rep, detail := RunDataJobWithin(jctx, j, p.dataTimeout())
	if rep.Result == datamap.ResultFailed {
		p.Log.Warn("a data count failed", "app", j.AppSlug, "service", j.Service, "kind", j.Kind, "code", errCode(rep))
	}
	return true, p.Store.FinishDataRun(ctx, j, rep, detail)
}

func errCode(r datamap.Report) string {
	if r.Error == nil {
		return ""
	}
	return r.Error.Code
}

// RunDataJob makes one count with the registered login and returns its report, and what the server said for the
// operator's detail. It never returns an error: a count that could not be made is a report whose result is failed.
func RunDataJob(ctx context.Context, j store.DataJob) (datamap.Report, string) {
	return RunDataJobWithin(ctx, j, 0)
}

// RunDataJobWithin is RunDataJob with a time budget for the counts (zero: none beyond ctx).
func RunDataJobWithin(ctx context.Context, j store.DataJob, budget time.Duration) (datamap.Report, string) {
	rep, detail := runDataJob(ctx, j, budget)
	if j.Login.ID != uuid.Nil {
		rep.Runner.LoginID = j.Login.ID.String()
	}
	return rep, detail
}

func runDataJob(ctx context.Context, j store.DataJob, budget time.Duration) (datamap.Report, string) {
	if j.Problem != "" {
		return failedReport(j, j.Problem), ""
	}
	conn, err := connectData(ctx, j.Login)
	if err != nil {
		code := "unreachable"
		if loginRefused(err) {
			code = "login-refused"
		}
		return failedReport(j, code), err.Error()
	}
	defer conn.Close(context.WithoutCancel(ctx))
	plan, err := datamap.Compile(ctx, conn, j.Map, datamap.LoginCheck)
	if err != nil {
		return failedReport(j, "unreachable"), err.Error()
	}
	plan.App, plan.Service = j.AppSlug, j.Service
	// the login's powers are looked at again before every job: a role given more since its test is not used (M2)
	if plan.Who.Superuser || plan.Who.BypassRLS || len(loginPowers(ctx, conn, plan, store.DataLoginCheck)) > 0 {
		return failedReport(j, "login-refused-by-test"), "the check login can bypass row-level security, owns a " +
			"mapped table or can write: test it again"
	}
	// the proof that the login sees the rows is shown in each run, table by table (review H5): never a record of an
	// earlier one
	o := datamap.Options{Runner: "matura", Budget: budget, Before: j.Before, Sample: j.Sample, Resume: j.Resume}
	var rep datamap.Report
	switch j.Kind {
	case datamap.KindIsolation:
		rep, err = plan.Isolation(ctx, conn, j.Sample, o)
	case datamap.KindCheck:
		rep, err = plan.Check(ctx, conn, j.TenantID, o)
	default:
		rep, err = plan.Count(ctx, conn, j.TenantID, o)
	}
	detail := ""
	if err != nil {
		detail = err.Error()
		if rep.Result != datamap.ResultFailed {
			rep.Result = datamap.ResultFailed
			rep.Error = &datamap.RunError{Code: "unreachable"}
		}
	}
	return rep, detail
}

// DefaultIsolationTimeout bounds one isolation check: it reads the catalogue and counts per table and organisation.
const DefaultIsolationTimeout = 2 * time.Minute

// nextIsolation makes the next isolation check that is due (ADR 0012 §8, package V5): an operator's queued one, or the
// service whose period has passed or whose map changed. It says whether there was one. A service is never checked by
// two runs at once: the store gives the next run only to a service with none queued or running.
func (p *Provisioner) nextIsolation(ctx context.Context) (bool, error) {
	every := p.IsolationEvery
	if every == 0 {
		every = store.DefaultIsolationEvery
	}
	j, err := p.Store.NextIsolationJob(ctx, p.Keys, every)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	timeout := p.IsolationTimeout
	if timeout <= 0 {
		timeout = DefaultIsolationTimeout
	}
	jctx, cancel := context.WithTimeout(ctx, timeout+budgetMargin)
	defer cancel()
	rep, detail := RunDataJobWithin(jctx, j, timeout)
	if rep.Result == datamap.ResultFailed {
		p.Log.Warn("an isolation check failed", "app", j.AppSlug, "service", j.Service, "code", errCode(rep))
	} else if rep.Result == datamap.ResultFindings {
		p.Log.Warn("an app's database does not keep organisations apart", "app", j.AppSlug, "service", j.Service)
	}
	return true, p.Store.FinishDataRun(ctx, j, rep, detail)
}

// DataLoginTest is what the connection test of a registered login found, by codes: nothing a server said.
type DataLoginTest struct {
	OK bool `json:"ok"`
	// Connected is true when the login opened a connection and read the catalogue.
	Connected bool `json:"connected"`
	// Codes say what is wrong with the login: unreachable, login-refused, superuser, bypassrls, owns-table,
	// can-truncate, can-insert, can-create, can-write, plan, not-proven (a note: no organisation holds a row the login
	// can see yet).
	Codes []string `json:"codes"`
	// ProofNeeded is true when row-level security applies to the login on a mapped table, so that a zero count proves
	// nothing until the login has been seen to read a row; Proven is true when this test saw one.
	ProofNeeded bool              `json:"proof_needed"`
	Proven      bool              `json:"proven"`
	Sampled     int               `json:"organisations_sampled"`
	Findings    []datamap.Finding `json:"findings"`
	Tables      int               `json:"tables"`
	MapHash     string            `json:"map_hash"`
}

// DataLogins registers nothing: it tests logins an operator registered.
type DataLogins struct {
	Store *store.Store
	Keys  secrets.KeyManager
	// Timeout bounds the whole test; default one minute.
	Timeout time.Duration
}

// Test connects with a registered login and checks what ADR 0012 §4.6 and §5.2 ask: that the role is not a superuser,
// does not bypass row-level security, owns no mapped table and cannot truncate, insert or create; that the map fits
// the database; and that the login can be seen to read rows, by looking among at most 20 live organisations of the
// app. The result is recorded on the login.
func (d *DataLogins) Test(ctx context.Context, sc store.Scope, appSlug, service, purpose string) (store.DataLogin,
	DataLoginTest, error) {
	acc, app, m, err := d.Store.OpenDataLogin(ctx, sc, d.Keys, appSlug, service, purpose)
	if err != nil {
		return store.DataLogin{}, DataLoginTest{}, err
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = DefaultDataTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := d.run(tctx, sc, acc, app, m, purpose)
	status := "failing"
	if res.OK {
		status = "ok"
	}
	proven := ""
	if res.Proven && res.ProofNeeded {
		proven = res.MapHash
	}
	login, err := d.Store.RecordDataLoginTest(ctx, sc, acc.ID, status, res, proven)
	return login, res, err
}

func (d *DataLogins) run(ctx context.Context, sc store.Scope, acc store.DataLoginAccess, app store.App, m datamap.Map,
	purpose string) DataLoginTest {
	res := DataLoginTest{Codes: []string{}, Findings: []datamap.Finding{}, MapHash: m.Hash(), Tables: len(m.Tables)}
	conn, err := connectData(ctx, acc)
	if err != nil {
		code := "unreachable"
		if loginRefused(err) {
			code = "login-refused"
		}
		res.Codes = append(res.Codes, code)
		return res
	}
	defer conn.Close(context.WithoutCancel(ctx))
	who := datamap.LoginCheck
	switch purpose {
	case store.DataLoginDelete:
		who = datamap.LoginDelete
	case store.DataLoginExport:
		who = datamap.LoginExport
	}
	plan, err := datamap.Compile(ctx, conn, m, who)
	if err != nil {
		res.Codes = append(res.Codes, "unreachable")
		return res
	}
	plan.App, plan.Service = app.Slug, acc.Service
	res.Connected = true
	res.Findings = plan.Findings
	if plan.Who.Superuser {
		res.Codes = append(res.Codes, "superuser")
	}
	if plan.Who.BypassRLS {
		res.Codes = append(res.Codes, "bypassrls")
	}
	res.Codes = append(res.Codes, loginPowers(ctx, conn, plan, purpose)...)
	if !plan.CanCount() {
		res.Codes = append(res.Codes, "plan")
	}
	res.ProofNeeded = plan.RLSSubject()
	if plan.CanCount() {
		sample, err := d.Store.LiveOrganisations(ctx, sc, app.ID, 20)
		if err == nil {
			res.Sampled = len(sample)
			if res.ProofNeeded {
				ok, err := plan.Prove(ctx, conn, sample, datamap.Options{Runner: "matura"})
				if err == nil {
					res.Proven = ok
				}
				if !res.Proven {
					res.Codes = append(res.Codes, "not-proven")
				}
			} else {
				res.Proven = true
			}
		}
	}
	res.OK = len(res.Codes) == 0 || onlyNotes(res.Codes)
	return res
}

// onlyNotes is true when every code is one that does not make the login unusable: a login that has not been seen to
// read a row yet (no organisation holds one) is fine to hold; checks say unproven until it is.
func onlyNotes(codes []string) bool {
	for _, c := range codes {
		if c != "not-proven" {
			return false
		}
	}
	return true
}

// loginPowers are the codes of what the login can do that Matura will not hold: create in the mapped tables' schemas;
// own, truncate or insert into a mapped table, a table the map lists as shared, or one of Matura's contract tables; and
// for a login that is not for deleting, write to one of them at all.
func loginPowers(ctx context.Context, conn *pgx.Conn, plan *datamap.Plan, purpose string) []string {
	var tables, schemas []string
	for _, t := range plan.Tables {
		schema, name, _ := strings.Cut(t.Name, ".")
		tables = append(tables, pgx.Identifier{schema, name}.Sanitize())
		if !slices.Contains(schemas, schema) {
			schemas = append(schemas, schema)
		}
	}
	add := func(full string) {
		schema, name, _ := strings.Cut(full, ".")
		tables = append(tables, pgx.Identifier{schema, name}.Sanitize())
	}
	for _, s := range plan.Map().Shared {
		add(s.Name)
	}
	for _, c := range plan.Contract {
		add(c.Name)
	}
	var truncate, insert, write, owns, create bool
	// in a read-only transaction with a statement time-out, like the engine's own statements; a table that is gone
	// (to_regclass gives null) is the plan's finding, not a failure here (review L8)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return []string{"unreachable"}
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read only
	if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true)`,
		strconv.FormatInt(datamap.DefaultStatementTimeout.Milliseconds(), 10)); err != nil {
		return []string{"unreachable"}
	}
	err = tx.QueryRow(ctx, `SELECT
			coalesce(bool_or(has_table_privilege(current_user, r, 'TRUNCATE')), false),
			coalesce(bool_or(has_table_privilege(current_user, r, 'INSERT')), false),
			coalesce(bool_or(has_table_privilege(current_user, r, 'UPDATE')
				OR has_table_privilege(current_user, r, 'DELETE')), false),
			coalesce(bool_or(pg_has_role(current_user, (SELECT relowner FROM pg_class WHERE oid = r), 'MEMBER')), false)
		FROM unnest($1::text[]) t, to_regclass(t) r WHERE r IS NOT NULL`, tables).Scan(&truncate, &insert, &write, &owns)
	if err != nil {
		return []string{"unreachable"}
	}
	err = tx.QueryRow(ctx, `SELECT coalesce(bool_or(has_schema_privilege(current_user, s, 'CREATE')), false)
		FROM unnest($1::text[]) s WHERE EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = s)`, schemas).Scan(&create)
	if err != nil {
		return []string{"unreachable"}
	}
	var out []string
	for _, c := range []struct {
		on   bool
		code string
	}{{owns, "owns-table"}, {truncate, "can-truncate"}, {insert, "can-insert"}, {create, "can-create"},
		{write && purpose != store.DataLoginDelete, "can-write"}} {
		if c.on {
			out = append(out, c.code)
		}
	}
	return out
}

// loginRefused says whether the server refused the login (a wrong password or a role that may not log in), as against
// a server that could not be reached.
func loginRefused(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "28P01" || pg.Code == "28000")
}
