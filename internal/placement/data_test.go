// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The read-only half of the deletion lifecycle (ADR 0012, W6): an app that keeps its organisations' rows in its own
// database says it deleted one's data; Matura counts with a login an operator registered and holds the deletion while
// rows remain. Nothing here deletes a row of the app's database.

// dataEnv is a control plane, a provisioner, an app that declared a data map, and the app's own database with a check
// login on it (the test server is both).
type dataEnv struct {
	t      *testing.T
	st     *store.Store
	su     *pgx.Conn // superuser on the control plane
	app    store.App
	appDB  *pgx.Conn // superuser on the app's own database
	keys   secrets.KeyManager
	prov   *placement.Provisioner
	owner  uuid.UUID
	sfx    string
	role   string
	pw     string
	host   string
	port   int
	dbName string
}

const notesDDL = `
CREATE TABLE notebook (id uuid PRIMARY KEY, org_id uuid NOT NULL, title text);
CREATE INDEX ON notebook (org_id);
CREATE TABLE note (id uuid PRIMARY KEY, notebook_id uuid NOT NULL REFERENCES notebook(id), body text);
CREATE INDEX ON note (notebook_id);
CREATE TABLE settings (key text PRIMARY KEY, value text);
`

func dataMap() *datamap.Data {
	return &datamap.Data{Version: 1, Services: map[string]*datamap.Map{"main": {
		Tables: []datamap.Table{{Name: "notebook", Column: "org_id"},
			{Name: "note", Column: "notebook_id", Parent: "notebook"}},
		Shared: []datamap.Shared{{Name: "settings", Reason: "the app's own settings"}},
	}}}
}

// newDataEnv makes the world. withMap false gives an app with no data map; rls forces a policy on notebook that reads
// the setting the map names (or, with wrongSetting, one the map does not set, so that the login sees nothing).
func newDataEnv(t *testing.T, withMap bool, rls string) *dataEnv {
	t.Helper()
	sfx := strings.ReplaceAll(ids.New().String(), "-", "")[:10]
	e := &dataEnv{t: t, sfx: sfx, role: "b6chk" + sfx, pw: "pw" + sfx}
	// the role is dropped after the databases that mention it (cleanups run last in, first out)
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, os.Getenv("MATURA_TEST_DATABASE_URL"))
		if err == nil {
			_, _ = c.Exec(ctx, `DROP ROLE IF EXISTS `+pgx.Identifier{e.role}.Sanitize())
			c.Close(ctx)
		}
	})
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if e.su, err = pgx.Connect(ctx, urls.Super); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.su.Close(ctx) })
	if e.keys, err = secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32))); err != nil {
		t.Fatal(err)
	}
	e.st = store.New(pool)
	e.prov = &placement.Provisioner{Store: e.st, Keys: e.keys, DataTimeout: 10 * time.Second,
		IsolationEvery: -1} // the scheduled isolation check has tests of its own (isolation_test.go)

	m := store.Manifest{Slug: "dt" + sfx, Name: "Data", ClientID: "dt" + sfx,
		Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:9000/cb"}, PublicClient: true},
		Roles: []store.RoleDef{{Name: "user", Permissions: []string{"thing.read"}}}, DefaultRole: "user",
		Tenancy: store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}}}
	if withMap {
		m.Data = dataMap()
		if rls == "wrong" {
			m.Data.Services["main"].Session = map[string]string{"matura.other": "{tenant_id}"}
		} else if rls != "" {
			m.Data.Services["main"].Session = map[string]string{"matura.tenant_id": "{tenant_id}"}
		}
	}
	if e.app, _, err = e.st.ApplyApp(ctx, operator, m); err != nil {
		t.Fatal(err)
	}
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "o@" + sfx + ".test", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	e.owner = u.ID

	// the app's own database
	appURLs := testdb.NewURLs(t, false)
	if e.appDB, err = pgx.Connect(ctx, appURLs.Super); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.appDB.Close(ctx) })
	su, _ := url.Parse(appURLs.Super)
	e.host, e.dbName = su.Hostname(), strings.TrimPrefix(su.Path, "/")
	e.port, _ = strconv.Atoi(su.Port())
	if _, err := e.appDB.Exec(ctx, notesDDL); err != nil {
		t.Fatal(err)
	}
	if rls != "" {
		if _, err := e.appDB.Exec(ctx, `ALTER TABLE notebook ENABLE ROW LEVEL SECURITY;
			ALTER TABLE notebook FORCE ROW LEVEL SECURITY;
			CREATE POLICY own ON notebook USING (org_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)`); err != nil {
			t.Fatal(err)
		}
	}
	e.grant(`SELECT (id, org_id) ON notebook`, `SELECT (id, notebook_id) ON note`)
	return e
}

// grant creates the check login and gives it these privileges (and the schema, and the database).
func (e *dataEnv) grant(privs ...string) {
	e.t.Helper()
	q := pgx.Identifier{e.role}.Sanitize()
	stmts := []string{
		`CREATE ROLE ` + q + ` LOGIN PASSWORD '` + e.pw + `' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS`,
		`GRANT CONNECT ON DATABASE ` + pgx.Identifier{e.dbName}.Sanitize() + ` TO ` + q,
		`GRANT USAGE ON SCHEMA public TO ` + q,
	}
	for _, p := range privs {
		stmts = append(stmts, `GRANT `+p+` TO `+q)
	}
	for _, s := range stmts {
		if _, err := e.appDB.Exec(ctx, s); err != nil {
			e.t.Fatalf("%s: %v", s, err)
		}
	}
}

// register registers the check login with the app's database (or another address), as an operator.
func (e *dataEnv) register(host string, port int) store.DataLogin {
	e.t.Helper()
	l, err := e.st.PutDataLogin(ctx, operator, e.keys, e.app.Slug, "main", store.DataLoginCheck, e.owner,
		store.NewDataLogin{Host: host, Port: port, Database: e.dbName, Username: e.role, Password: e.pw, SSLMode: "disable"})
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

// registerReal registers the check login with the app's database and tests it, as an operator does: a job uses only a
// login whose test passed (review M2).
func (e *dataEnv) registerReal() store.DataLogin {
	e.t.Helper()
	e.register(e.host, e.port)
	tester := &placement.DataLogins{Store: e.st, Keys: e.keys, Timeout: 20 * time.Second}
	l, res, err := tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || l.Status != "ok" {
		e.t.Fatalf("the login test: %v %+v", err, res)
	}
	return l
}

// markTested records the login as tested and passed, as if its database went away only after its test.
func (e *dataEnv) markTested() {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE app_data_login SET status = 'ok' WHERE app_id = $1`, e.app.ID); err != nil {
		e.t.Fatal(err)
	}
}

// approve approves the map of main as it is now, as an operator does on the app's page: a check against a map nobody
// approved does not finish a deletion (review H4).
func (e *dataEnv) approve() {
	e.t.Helper()
	app, err := e.st.GetApp(ctx, e.app.Slug)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.ApproveDataMap(ctx, operator, e.app.Slug, "main", app.Manifest.Data.Services["main"].Hash(),
		e.owner); err != nil {
		e.t.Fatal(err)
	}
}

// tenant creates an organisation that uses the app; its binding is ready at once (the storage is the app's shared
// tables).
func (e *dataEnv) tenant(slug string) uuid.UUID {
	e.t.Helper()
	tn, err := e.st.CreateTenant(ctx, operator, store.NewTenant{Slug: slug + e.sfx, Name: slug}, e.owner)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.EnableApp(ctx, operator, tn.ID, e.app.Slug); err != nil {
		e.t.Fatal(err)
	}
	return tn.ID
}

// rows puts notebooks (with a note each) into the app's database for an organisation.
func (e *dataEnv) rows(tid uuid.UUID, n int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		nb := ids.New()
		if _, err := e.appDB.Exec(ctx, `INSERT INTO notebook (id, org_id, title) VALUES ($1, $2, 'secret title')`,
			nb, tid); err != nil {
			e.t.Fatal(err)
		}
		if _, err := e.appDB.Exec(ctx, `INSERT INTO note (id, notebook_id, body) VALUES ($1, $2, 'secret body')`,
			ids.New(), nb); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *dataEnv) wipe(tid uuid.UUID) {
	e.t.Helper()
	if _, err := e.appDB.Exec(ctx, `DELETE FROM note WHERE notebook_id IN (SELECT id FROM notebook WHERE org_id = $1)`,
		tid); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.appDB.Exec(ctx, `DELETE FROM notebook WHERE org_id = $1`, tid); err != nil {
		e.t.Fatal(err)
	}
}

// deleting makes the organisation deleting: the grace period is over and its bindings retire.
func (e *dataEnv) deleting(tid uuid.UUID) {
	e.t.Helper()
	if _, err := e.st.ChangeTenantStatus(ctx, operator, tid, store.TenantAction{Do: "delete", Grace: time.Nanosecond}); err != nil {
		e.t.Fatal(err)
	}
	if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		e.t.Fatalf("purge: %d %v", n, err)
	}
}

func (e *dataEnv) claim(tid uuid.UUID) store.Binding {
	e.t.Helper()
	b, err := e.st.BindingDataDeleted(ctx, e.app, tid, "main")
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *dataEnv) binding(tid uuid.UUID) store.Binding {
	e.t.Helper()
	b, err := e.st.AppBinding(ctx, e.app, tid, "main")
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// round runs the provisioner once and says how many things it handled.
func (e *dataEnv) round() int {
	e.t.Helper()
	n, err := e.prov.Round(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// due makes every claimed binding's next check due now, as after its back-off.
func (e *dataEnv) due() {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE binding SET next_attempt_at = now() WHERE state = 'retiring'`); err != nil {
		e.t.Fatal(err)
	}
}

func (e *dataEnv) runs(tid uuid.UUID, kind string) []store.DataRun {
	e.t.Helper()
	out, _, err := e.st.ListDataRuns(ctx, operator, store.DataRunQuery{TenantID: tid, Kind: kind}, store.Page{Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *dataEnv) report(run store.DataRun) datamap.Report {
	e.t.Helper()
	full, err := e.st.GetDataRun(ctx, operator, run.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	var r datamap.Report
	if err := json.Unmarshal(full.Report, &r); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *dataEnv) events(tid uuid.UUID, typ string) int {
	e.t.Helper()
	var n int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE tenant_id = $1 AND type = $2`, tid, typ).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *dataEnv) audits(tid uuid.UUID, action string) int {
	e.t.Helper()
	var n int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = $2`, tid, action).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// An app claims it deleted an organisation's data while rows remain: the binding stays retiring, held, with a plain
// reason and one event; counts are of this organisation only; when the rows are gone the next check releases it.
func TestClaimWithRowsRemainingIsHeldThenReleased(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	a, b := e.tenant("orga"), e.tenant("orgb")
	e.rows(a, 3)
	e.rows(b, 7) // another organisation's rows: never counted, never touched
	e.deleting(a)

	got := e.claim(a)
	if got.State != "retiring" || e.round() < 1 {
		t.Fatalf("after the claim: %s", got.State)
	}
	held := e.binding(a)
	if held.State != "retiring" || held.Error == nil || !strings.HasPrefix(*held.Error, "data held (rows): ") ||
		held.WaitingFor != store.WaitApp || !strings.Contains(held.Waiting, "Matura's count disagrees") {
		t.Fatalf("not held: %+v", held)
	}
	runs := e.runs(a, "check")
	if len(runs) != 1 || runs[0].Result == nil || *runs[0].Result != "rows_remain" {
		t.Fatalf("check runs: %+v", runs)
	}
	rep := e.report(runs[0])
	// 3 notebooks and 3 notes: the organisation's own rows, and none of the 14 of the other
	if rep.Totals.Counted != 6 || rep.Totals.Remaining != 6 || rep.Map.By != "app" {
		t.Fatalf("totals: %+v", rep.Totals)
	}
	if strings.Contains(string(mustJSON(t, rep)), "secret") {
		t.Fatal("a report holds row content")
	}
	if e.events(a, "matura.binding.data_held") != 1 || e.audits(a, "binding.data_held") != 1 ||
		e.audits(a, "binding.data_claimed") != 1 {
		t.Fatal("the hold, or the claim, was not told once")
	}

	// the hold is on the metrics: how many, and how long since the app's claim
	if bl, err := e.st.Backlog(ctx); err != nil || bl.DataHeld != 1 || bl.OldestDataHeldAge < 0 || bl.OldestDataHeldAge > 60 {
		t.Fatalf("backlog: %+v %v", bl, err)
	}

	// the check is repeated with a back-off, not at every round; the app is not told again
	if e.round() != 0 {
		t.Fatal("a check ran before it was due")
	}
	e.due()
	if e.round() < 1 || e.events(a, "matura.binding.data_held") != 1 {
		t.Fatal("a repeated check told the app again, or did not run")
	}
	var attempts int
	var next time.Time
	if err := e.su.QueryRow(ctx, `SELECT attempts, next_attempt_at FROM binding WHERE tenant_id = $1`, a).Scan(&attempts, &next); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || time.Until(next) < time.Minute || time.Until(next) > 3*time.Minute {
		t.Fatalf("back-off: attempt %d, next in %s", attempts, time.Until(next))
	}

	// the app finishes later: the hold ends by itself, once an operator approved the map Matura counts by
	e.wipe(a)
	e.approve()
	e.due()
	if e.round() < 1 {
		t.Fatal("the check did not run")
	}
	done := e.binding(a)
	if done.State != "deleted" || done.Error != nil {
		t.Fatalf("not released: %+v", done)
	}
	if bl, err := e.st.Backlog(ctx); err != nil || bl.DataHeld != 0 || bl.OldestDataHeldAge != 0 {
		t.Fatalf("backlog after the release: %+v %v", bl, err)
	}
	if e.events(a, "matura.binding.deleted") != 1 || e.audits(a, "binding.data_checked") != 3 {
		t.Fatal("events or audit entries of the release")
	}
	var final int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM data_run WHERE tenant_id = $1 AND final AND result = 'verified'`, a).
		Scan(&final); err != nil || final != 1 {
		t.Fatalf("final runs: %d %v", final, err)
	}
	var left int
	if err := e.appDB.QueryRow(ctx, `SELECT count(*) FROM notebook WHERE org_id = $1`, b).Scan(&left); err != nil || left != 7 {
		t.Fatalf("another organisation's rows: %d %v", left, err)
	}
	// nothing writes to the app's database: the login cannot (it holds SELECT on key columns only)
	if _, err := e.appDB.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// With no data map, or a map and no registered login, a claim finishes the binding at once and nothing is counted:
// exactly as before.
func TestNoMapOrNoLoginBehavesAsToday(t *testing.T) {
	for _, c := range []struct {
		name    string
		withMap bool
		login   bool
	}{{"no map", false, false}, {"map, no login", true, false}} {
		t.Run(c.name, func(t *testing.T) {
			e := newDataEnv(t, c.withMap, "")
			a := e.tenant("orga")
			e.rows(a, 2) // rows remain, and nobody looks
			e.deleting(a)
			if got := e.claim(a); got.State != "deleted" {
				t.Fatalf("the claim: %s", got.State)
			}
			if e.round() != 0 || len(e.runs(a, "")) != 0 {
				t.Fatal("Matura counted without a login")
			}
		})
	}
}

// A map with a login whose database cannot be reached holds the deletion and tries again; when the database answers
// and nothing is left, it is released.
func TestUnreachableDatabaseHoldsAndRetries(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.register("127.0.0.1", 1) // nothing listens there
	e.markTested()             // the database went away after the login's test
	e.approve()
	a := e.tenant("orga")
	e.rows(e.tenant("orgb"), 1) // another organisation, whose rows show the login reads the live database
	e.deleting(a)
	e.claim(a)
	e.round()
	held := e.binding(a)
	if held.State != "retiring" || held.Error == nil || !strings.HasPrefix(*held.Error, "data held (check): ") ||
		held.WaitingFor != store.WaitOperator {
		t.Fatalf("not held: %+v", held)
	}
	if strings.Contains(*held.Error, "127.0.0.1") {
		t.Fatalf("the hold names the server: %q", *held.Error)
	}
	rep := e.report(e.runs(a, "check")[0])
	if rep.Result != "failed" || rep.Error == nil || rep.Error.Code != "unreachable" {
		t.Fatalf("report: %+v", rep)
	}
	// the operator sees what the server said, the organisation does not
	full, err := e.st.GetDataRun(ctx, operator, e.runs(a, "check")[0].ID)
	if err != nil || len(full.OperatorDetail) == 0 {
		t.Fatalf("operator detail: %v %s", err, full.OperatorDetail)
	}
	tr, err := e.st.TenantDataRun(ctx, store.Scope{TenantID: a, UserID: e.owner}, a, e.app.Slug, full.ID)
	if err != nil || len(tr.OperatorDetail) != 0 || len(tr.Actor) != 0 {
		t.Fatalf("the organisation's view: %v %+v", err, tr)
	}

	e.registerReal() // the operator fixes the address
	e.due()
	if e.round() < 1 {
		t.Fatal("the check did not run")
	}
	if b := e.binding(a); b.State != "deleted" {
		t.Fatalf("not released: %+v", b)
	}
}

// A claim called again is not a second claim; a run that a restarted maturad finds half done is closed as interrupted
// and the check is made again; no state is kept in memory.
func TestClaimsAndChecksSurviveRestarts(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	a := e.tenant("orga")
	e.rows(a, 1)
	e.deleting(a)
	e.claim(a)
	e.claim(a) // a retry: no second claim
	if n := len(e.runs(a, "claim")); n != 1 {
		t.Fatalf("claims recorded: %d", n)
	}
	// maturad stopped in the middle of a check: its run is running, with nobody to finish it
	if _, err := e.su.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, runner,
			actor, started_at, heartbeat_at, attempts)
		SELECT gen_random_uuid(), tenant_id, app_id, service, id, 'check', 'running', 'matura', '{}',
			now() - interval '1 hour', now() - interval '1 hour', 1 FROM binding WHERE tenant_id = $1`, a); err != nil {
		t.Fatal(err)
	}
	// a new process: new store, new provisioner, same database
	e.prov = &placement.Provisioner{Store: e.st, Keys: e.keys, DataTimeout: 10 * time.Second,
		IsolationEvery: -1} // the scheduled isolation check has tests of its own (isolation_test.go)
	e.round()
	runs := e.runs(a, "check")
	states := map[string]int{}
	for _, r := range runs {
		states[r.State+"/"+*r.Result]++
	}
	if states["failed/failed"] != 1 || states["succeeded/rows_remain"] != 1 || len(runs) != 2 {
		t.Fatalf("runs after the restart: %v", states)
	}
	if b := e.binding(a); b.State != "retiring" || b.Error == nil {
		t.Fatalf("binding: %+v", b)
	}
	// repeated rounds do nothing until the back-off ends
	for range 2 {
		if e.round() != 0 {
			t.Fatal("a check ran before it was due")
		}
	}
}

// Counting a database where row-level security hides every row proves nothing: the login has never been seen to read
// a row, so the check is unproven and the binding held; an operator's vouch is refused unless it overrides the hold,
// and the override is recorded with what was counted.
func TestUnprovenCheckHoldsAndVouchOverrides(t *testing.T) {
	e := newDataEnv(t, true, "wrong") // the map sets a setting the policy does not read
	e.registerReal()
	a := e.tenant("orga")
	e.rows(a, 2) // the rows are there, and the login cannot see them
	e.deleting(a)

	// no check yet: the vouch queues one and changes nothing
	_, queued, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main", store.DataVouch{})
	if err != nil || queued == nil || queued.Kind != "check" {
		t.Fatalf("first vouch: %v %+v", err, queued)
	}
	if e.binding(a).State != "retiring" {
		t.Fatal("the vouch changed the binding")
	}
	// the "before" count and the queued check
	for e.round() > 0 {
	}
	check := e.runs(a, "check")[0]
	if check.Result == nil || *check.Result != "unproven" {
		t.Fatalf("check: %+v", check)
	}
	// the app never claimed: the check decides nothing
	if b := e.binding(a); b.State != "retiring" || b.Error != nil {
		t.Fatalf("an unclaimed binding was held: %+v", b)
	}

	_, _, err = e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main", store.DataVouch{})
	var held *store.DataHeldError
	if !errors.As(err, &held) || held.Result != "unproven" || held.RunID != check.ID {
		t.Fatalf("a vouch against an unproven check: %v", err)
	}
	if _, _, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main",
		store.DataVouch{OverrideHold: true, Reason: "short"}); err == nil || !strings.Contains(err.Error(), "10 to 500") {
		t.Fatalf("an override without a reason: %v", err)
	}
	b, queued, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main",
		store.DataVouch{OverrideHold: true, Reason: "the app was shut down and its database restored empty"})
	if err != nil || queued != nil || b.State != "deleted" {
		t.Fatalf("override: %v %+v %+v", err, queued, b)
	}
	vouch := e.runs(a, "vouch")
	if len(vouch) != 1 || !vouch[0].Final || vouch[0].Runner != "operator" {
		t.Fatalf("vouch run: %+v", vouch)
	}
	var data []byte
	if err := e.su.QueryRow(ctx, `SELECT data FROM audit_event WHERE tenant_id = $1 AND action = 'binding.data_deleted_confirmed'`, a).
		Scan(&data); err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	_ = json.Unmarshal(data, &d)
	if d["held"] != true || d["run_id"] != check.ID.String() || d["reason"] == nil {
		t.Fatalf("audit entry: %s", data)
	}
	// the organisation's list says an operator confirmed it
	bs, err := e.st.ListTenantBindings(ctx, operator, a)
	if err != nil || bs[0].DataCheck == nil || !bs[0].DataCheck.Overridden || bs[0].DataCheck.Kind != "vouch" {
		t.Fatalf("data check: %v %+v", err, bs[0].DataCheck)
	}
}

// A vouch against a fresh verified check finishes the binding as the app's claim would; without a login it is the
// operator's word, as it always was.
func TestVouchWithAVerifiedCheckAndWithoutALogin(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(e.tenant("orgb"), 1) // another organisation, whose rows show the login reads the live database
	e.deleting(a)
	if _, err := e.st.QueueDataRun(ctx, operator, a, e.app.Slug, "main", "check"); err != nil {
		t.Fatal(err)
	}
	for e.round() > 0 {
	}
	b, queued, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main", store.DataVouch{})
	if err != nil || queued != nil || b.State != "deleted" {
		t.Fatalf("vouch: %v %+v", err, b)
	}
	if n := len(e.runs(a, "vouch")); n != 0 {
		t.Fatalf("a vouch run beside a verified check: %d", n)
	}

	// no login: the operator's word, recorded as vouched and not checked
	e2 := newDataEnv(t, true, "")
	c := e2.tenant("orgc")
	e2.deleting(c)
	b, queued, err = e2.st.VouchBindingDataDeleted(ctx, operator, c, e2.app.Slug, "main", store.DataVouch{})
	if err != nil || queued != nil || b.State != "deleted" {
		t.Fatalf("vouch without a login: %v %+v", err, b)
	}
	v := e2.runs(c, "vouch")
	if len(v) != 1 || !v[0].Final || !strings.Contains(strings.ReplaceAll(string(e2.fullReport(v[0])), " ", ""), `"checked":false`) {
		t.Fatalf("vouch run: %+v", v)
	}
}

func (e *dataEnv) fullReport(r store.DataRun) []byte {
	e.t.Helper()
	full, err := e.st.GetDataRun(ctx, operator, r.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return full.Report
}

// The count before the deletion: once for an organisation that is pending deletion, with the login that will check
// it, and never again for the same wait.
func TestBeforeCountOnceWhilePendingDeletion(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	a := e.tenant("orga")
	e.rows(a, 2)
	if _, err := e.st.ChangeTenantStatus(ctx, operator, a, store.TenantAction{Do: "delete", Grace: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if e.round() != 1 || e.round() != 0 {
		t.Fatal("the before count ran not exactly once")
	}
	plans := e.runs(a, "plan")
	if len(plans) != 1 || *plans[0].Result != "counted" || plans[0].Counted != 4 {
		t.Fatalf("plans: %+v", plans)
	}
	// it did not hold or change anything
	if b := e.binding(a); b.State != "ready" || b.Error != nil {
		t.Fatalf("binding: %+v", b)
	}
}

// Another organisation's rows are never counted, whatever the order of rows, and an organisation that never held a row
// verifies with zero.
func TestCountsOnlyTheOrganisationsOwnRows(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	a, b, c := e.tenant("orga"), e.tenant("orgb"), e.tenant("orgc")
	for i := 0; i < 3; i++ { // interleaved
		e.rows(a, 1)
		e.rows(b, 2)
	}
	for _, id := range []uuid.UUID{a, b, c} {
		if _, err := e.st.QueueDataRun(ctx, operator, id, e.app.Slug, "main", "plan"); err != nil {
			t.Fatal(err)
		}
	}
	for e.round() > 0 {
	}
	want := map[uuid.UUID]int64{a: 6, b: 12, c: 0}
	for id, n := range want {
		plans := e.runs(id, "plan")
		if len(plans) != 1 || plans[0].Counted != n {
			t.Errorf("organisation %s counted %+v, want %d", id, plans, n)
		}
	}
}

// The registration test: a login that only reads key columns is accepted and, where nothing is hidden by row-level
// security, needs no proof; a login that can write, or that is refused, or that is a superuser, is not.
func TestLoginTest(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.tenant("orga")
	tester := &placement.DataLogins{Store: e.st, Keys: e.keys, Timeout: 20 * time.Second}

	login, res, err := tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || !res.OK || login.Status != "ok" || len(res.Codes) != 0 || res.ProofNeeded {
		t.Fatalf("a good login: %v %+v %+v", err, res, login)
	}
	if res.Tables != 2 || res.MapHash != e.app.Manifest.Data.Services["main"].Hash() {
		t.Fatalf("result: %+v", res)
	}
	// the password is not in anything shown
	if strings.Contains(string(mustJSON(t, login)), e.pw) {
		t.Fatal("the login shows its password")
	}

	// it can write: refused
	if _, err := e.appDB.Exec(ctx, `GRANT INSERT ON note TO `+pgx.Identifier{e.role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	_, res, err = tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || res.OK || !contains(res.Codes, "can-insert") {
		t.Fatalf("a login that can insert: %v %+v", err, res)
	}
	if _, err := e.appDB.Exec(ctx, `REVOKE INSERT ON note FROM `+pgx.Identifier{e.role}.Sanitize()); err != nil {
		t.Fatal(err)
	}

	// it can write to a table the map only lists as shared, or to one of Matura's contract tables: refused too
	contract, err := os.ReadFile("../../docs/contract/sql/postgres.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.appDB.Exec(ctx, string(contract)); err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{e.role}.Sanitize()
	if _, err := e.appDB.Exec(ctx, `GRANT SELECT ON ALL TABLES IN SCHEMA public TO `+role); err != nil {
		t.Fatal(err)
	}
	if _, res, err = tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck); err != nil || !res.OK {
		t.Fatalf("a login that reads every table: %v %+v", err, res)
	}
	for _, g := range []struct{ priv, table, code string }{
		{"UPDATE", "settings", "can-write"}, {"DELETE", "matura_user", "can-write"},
		{"INSERT", "matura_membership", "can-insert"}, {"TRUNCATE", "settings", "can-truncate"}} {
		if _, err := e.appDB.Exec(ctx, `GRANT `+g.priv+` ON `+g.table+` TO `+role); err != nil {
			t.Fatal(err)
		}
		_, res, err = tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
		if err != nil || res.OK || !contains(res.Codes, g.code) {
			t.Errorf("a login with %s on %s: %v %+v", g.priv, g.table, err, res)
		}
		if _, err := e.appDB.Exec(ctx, `REVOKE `+g.priv+` ON `+g.table+` FROM `+role); err != nil {
			t.Fatal(err)
		}
	}

	// a wrong password
	if _, err := e.st.PutDataLogin(ctx, operator, e.keys, e.app.Slug, "main", store.DataLoginCheck, e.owner,
		store.NewDataLogin{Host: e.host, Port: e.port, Database: e.dbName, Username: e.role, Password: "wrong",
			SSLMode: "disable"}); err != nil {
		t.Fatal(err)
	}
	login, res, err = tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || res.OK || login.Status != "failing" || !contains(res.Codes, "login-refused") {
		t.Fatalf("a refused login: %v %+v", err, res)
	}

	// a superuser: refused, whoever the map's owner is
	admin, _ := url.Parse(os.Getenv("MATURA_TEST_DATABASE_URL"))
	pw, _ := admin.User.Password()
	if _, err := e.st.PutDataLogin(ctx, operator, e.keys, e.app.Slug, "main", store.DataLoginCheck, e.owner,
		store.NewDataLogin{Host: e.host, Port: e.port, Database: e.dbName, Username: admin.User.Username(), Password: pw,
			SSLMode: "disable"}); err != nil {
		t.Fatal(err)
	}
	_, res, err = tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || res.OK || !contains(res.Codes, "superuser") || !contains(res.Codes, "owns-table") {
		t.Fatalf("a superuser: %v %+v", err, res)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Under row-level security the test looks for a row among the app's live organisations: with one that holds rows the
// login is proven for this map and a later zero count is believed; with none it is accepted but unproven.
func TestLoginTestProvesWithRowLevelSecurity(t *testing.T) {
	e := newDataEnv(t, true, "rls")
	e.registerReal()
	tester := &placement.DataLogins{Store: e.st, Keys: e.keys, Timeout: 20 * time.Second}
	a := e.tenant("orga")

	login, res, err := tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || !res.OK || !res.ProofNeeded || res.Proven || !contains(res.Codes, "not-proven") ||
		login.ProvenAt != nil {
		t.Fatalf("no row to see: %v %+v", err, res)
	}
	e.rows(a, 1)
	login, res, err = tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck)
	if err != nil || !res.OK || !res.Proven || login.ProvenAt == nil || login.ProvenHash == nil ||
		*login.ProvenHash != res.MapHash {
		t.Fatalf("a row to see: %v %+v %+v", err, res, login)
	}
	// the organisation is deleted and the app really deleted its rows: the login's test is not what Matura believes
	// (review H5): the zero counts once this run shows the login sees the table's rows, here another organisation's
	e.approve()
	e.deleting(a)
	e.wipe(a)
	e.claim(a)
	e.round()
	if b := e.binding(a); b.State != "retiring" || b.Error == nil || !strings.Contains(*b.Error, "sees the rows of 1 tables") {
		t.Fatalf("a zero under row-level security with nothing seen in this run: %+v", b)
	}
	e.rows(e.tenant("orgb"), 1)
	e.due()
	e.round()
	if b := e.binding(a); b.State != "deleted" {
		t.Fatalf("a zero shown in this run was not believed: %+v", b)
	}
	checks := e.runs(a, "check")
	if rep := e.report(checks[0]); rep.Tables[len(rep.Tables)-1].Proof != datamap.ProofOther || !rep.Runner.Proven {
		t.Fatalf("report: %+v", rep)
	}
}

// A check on a database that never answers is cut off at the data timeout and costs one turn of the loop: the round
// returns, the run says unreachable, and the binding is held.
func TestSilentDatabaseIsCutOff(t *testing.T) {
	e := newDataEnv(t, true, "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() { // accepts and says nothing
		for {
			if _, err := ln.Accept(); err != nil {
				return
			}
		}
	}()
	e.register("127.0.0.1", ln.Addr().(*net.TCPAddr).Port)
	a := e.tenant("orga")
	e.deleting(a)
	e.claim(a)
	e.prov.DataTimeout = 500 * time.Millisecond
	start := time.Now()
	e.round()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the round took %s", d)
	}
	if b := e.binding(a); b.State != "retiring" || b.Error == nil || !strings.HasPrefix(*b.Error, "data held (check)") {
		t.Fatalf("binding: %+v", b)
	}
}
