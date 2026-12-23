// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
)

// The isolation check on a schedule (ADR 0012 §8, package V5): maturad checks every app service that has a data map and
// a check login, once a period, never two runs of one service at once, again when the map changes, and writes what it
// found to the metrics, the readiness control and the installation's audit log.

// isoEnv is a dataEnv whose map says the database protects the app's tables, with row-level security forced on both,
// a runtime role that only reads and writes, and two organisations that hold rows.
func newIsoEnv(t *testing.T) *dataEnv {
	t.Helper()
	e := newDataEnv(t, true, "ok")
	rt := "b6rt" + e.sfx
	for _, s := range []string{
		`ALTER TABLE note ENABLE ROW LEVEL SECURITY`, `ALTER TABLE note FORCE ROW LEVEL SECURITY`,
		`CREATE POLICY own ON note USING (EXISTS (SELECT 1 FROM notebook n WHERE n.id = note.notebook_id))`,
		`CREATE ROLE ` + rt + ` LOGIN NOSUPERUSER NOBYPASSRLS`,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ` + rt,
	} {
		if _, err := e.appDB.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	t.Cleanup(func() {
		_, _ = e.appDB.Exec(ctx, `DROP OWNED BY `+rt)
		c, err := pgx.Connect(ctx, os.Getenv("MATURA_TEST_DATABASE_URL"))
		if err == nil {
			_, _ = c.Exec(ctx, `DROP ROLE IF EXISTS `+rt)
			c.Close(ctx)
		}
	})
	e.setProtection("rls", rt)
	e.registerReal()
	e.prov.IsolationEvery = 24 * time.Hour
	a, b := e.tenant("orga"), e.tenant("orgb")
	e.rows(a, 2)
	e.rows(b, 2)
	return e
}

// setProtection changes the map of the app as its manifest would: a new hash, so that the approval and the proof of
// the login do not carry over.
func (e *dataEnv) setProtection(protection, runtimeRole string) {
	e.t.Helper()
	m := e.app.Manifest
	m.Data = dataMap()
	m.Data.Services["main"].Protection = protection
	m.Data.Services["main"].RuntimeRole = runtimeRole
	m.Data.Services["main"].Session = map[string]string{"matura.tenant_id": "{tenant_id}"}
	app, _, err := e.st.ApplyApp(ctx, operator, m)
	if err != nil {
		e.t.Fatal(err)
	}
	e.app = app
}

// changeMap applies the manifest with its map changed by f.
func (e *dataEnv) changeMap(f func(*datamap.Map)) {
	e.t.Helper()
	raw, err := json.Marshal(e.app.Manifest.Data)
	if err != nil {
		e.t.Fatal(err)
	}
	m := e.app.Manifest
	m.Data = &datamap.Data{}
	if err := json.Unmarshal(raw, m.Data); err != nil {
		e.t.Fatal(err)
	}
	f(m.Data.Services["main"])
	app, _, err := e.st.ApplyApp(ctx, operator, m)
	if err != nil {
		e.t.Fatal(err)
	}
	e.app = app
}

func (e *dataEnv) isolationRuns() []store.DataRun {
	e.t.Helper()
	out, _, err := e.st.ListDataRuns(ctx, operator, store.DataRunQuery{App: e.app.Slug, Kind: datamap.KindIsolation},
		store.Page{Limit: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *dataEnv) isolationReport(r store.DataRun) datamap.Report {
	e.t.Helper()
	return e.report(r)
}

// ageRuns makes every finished isolation run of the app older, as time passing would.
func (e *dataEnv) ageRuns(by string) {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET finished_at = finished_at - $1::interval,
		started_at = started_at - $1::interval WHERE kind = 'isolation'`, by); err != nil {
		e.t.Fatal(err)
	}
}

func (e *dataEnv) isolationAudits() int {
	e.t.Helper()
	var n int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id IS NULL
		AND action = 'app.isolation_checked' AND target LIKE $1`, "apps/"+e.app.Slug+"/%").Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestIsolationRunsOnSchedule(t *testing.T) {
	e := newIsoEnv(t)
	if e.round() == 0 {
		t.Fatal("no isolation check was made")
	}
	runs := e.isolationRuns()
	if len(runs) != 1 || runs[0].TenantID != nil || runs[0].BindingID != nil || runs[0].Runner != "matura" {
		t.Fatalf("runs: %+v", runs)
	}
	rep := e.isolationReport(runs[0])
	if runs[0].Result == nil || *runs[0].Result != datamap.ResultPassed || rep.Isolation == nil || !rep.Isolation.Proven ||
		rep.Isolation.Sampled != 2 || rep.TenantID != "" {
		t.Fatalf("the check of a right database: %s\n%+v", string(mustJSON(t, rep.Isolation)), runs[0])
	}
	if e.isolationAudits() != 1 {
		t.Fatalf("the audit log holds %d entries of the check", e.isolationAudits())
	}
	// the report holds no row's content and no organisation's id
	full := string(mustJSON(t, rep))
	for _, s := range []string{"secret title", "secret body"} {
		if strings.Contains(full, s) {
			t.Fatalf("the report holds %q", s)
		}
	}

	// not again before the period has passed
	if e.round() != 0 || len(e.isolationRuns()) != 1 {
		t.Fatal("a second check came at once")
	}
	e.ageRuns("12 hours")
	if e.round() != 0 || len(e.isolationRuns()) != 1 {
		t.Fatal("a check came before its period")
	}
	// after it (with the jitter's 10 per cent beyond)
	e.ageRuns("16 hours")
	if e.round() == 0 || len(e.isolationRuns()) != 2 {
		t.Fatal("no check after the period")
	}

	// the map changes: it is checked again at once, with the new map
	e.changeMap(func(m *datamap.Map) { m.Session["app.mode"] = "strict" })
	if e.round() == 0 || len(e.isolationRuns()) != 3 {
		t.Fatalf("no check after the map changed: %d runs", len(e.isolationRuns()))
	}
	if h := e.app.Manifest.Data.Services["main"].Hash(); e.isolationRuns()[0].MapHash == nil || *e.isolationRuns()[0].MapHash != h {
		t.Fatal("the new check did not use the new map")
	}
}

func TestIsolationCheckFindsALeakAndSaysSo(t *testing.T) {
	e := newIsoEnv(t)
	if _, err := e.appDB.Exec(ctx, `DROP POLICY own ON notebook; CREATE POLICY own ON notebook USING (true)`); err != nil {
		t.Fatal(err)
	}
	e.round()
	runs := e.isolationRuns()
	if len(runs) != 1 || *runs[0].Result != datamap.ResultFindings {
		t.Fatalf("runs: %+v", runs)
	}
	rep := e.isolationReport(runs[0])
	var leak bool
	for _, f := range rep.Isolation.Findings {
		leak = leak || (f.Code == datamap.IsoRLSLeak && f.Table == "public.notebook")
	}
	if !leak {
		t.Fatalf("no leak finding: %s", mustJSON(t, rep.Isolation.Findings))
	}
	// the metrics, the readiness facts and the audit log say it
	bl, err := e.st.Backlog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(bl.Isolation) != 1 || bl.Isolation[0].Result != "findings" || bl.Isolation[0].App != e.app.Slug {
		t.Fatalf("backlog: %+v", bl.Isolation)
	}
	if e.isolationAudits() != 1 {
		t.Fatal("the leak is not in the audit log")
	}
	ev, err := e.st.ListAudit(ctx, operator, store.AuditQuery{Installation: true, Action: "app.isolation_checked"})
	if err != nil || len(ev) == 0 {
		t.Fatalf("audit: %v %v", ev, err)
	}
	if !strings.Contains(string(ev[0].Data), `"failed"`) || !strings.Contains(string(ev[0].Data), "rls-leak") {
		t.Fatalf("the audit entry: %s", ev[0].Data)
	}
	// the evidence an operator reads: not database-enforced
	got, err := e.st.AppIsolation(ctx, operator, e.app.Slug)
	if err != nil || len(got.Services) != 1 || got.Services[0].DatabaseEnforced || got.Services[0].Latest == nil ||
		!got.Services[0].Current {
		t.Fatalf("%+v %v", got, err)
	}
	// putting it right and checking again passes, and is database-enforced
	if _, err := e.appDB.Exec(ctx, `DROP POLICY own ON notebook; CREATE POLICY own ON notebook
		USING (org_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main"); err != nil {
		t.Fatal(err)
	}
	e.round()
	got, _ = e.st.AppIsolation(ctx, operator, e.app.Slug)
	if !got.Services[0].DatabaseEnforced || got.Services[0].LastPassedAt == nil {
		t.Fatalf("after the fix: %+v", got.Services[0])
	}
}

func TestIsolationNeverOverlapsAndQueuesOnce(t *testing.T) {
	e := newIsoEnv(t)
	a, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main")
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main")
	if err != nil || b.ID != a.ID {
		t.Fatalf("a second queued run: %v %+v %+v", err, a, b)
	}
	// a run that is taken and not finished keeps the service from being taken again
	j, err := e.st.NextIsolationJob(ctx, e.keys, time.Hour)
	if err != nil || j.RunID != a.ID || j.Kind != datamap.KindIsolation || len(j.Sample) != 2 {
		t.Fatalf("job: %+v %v", j, err)
	}
	if _, err := e.st.NextIsolationJob(ctx, e.keys, time.Hour); err == nil {
		t.Fatal("the service was given out twice")
	}
	c, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main")
	if err != nil || c.ID != a.ID {
		t.Fatalf("a run was queued beside a running one: %v %+v", err, c)
	}
	// without a login or without a map there is nothing to queue
	if _, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "elsewhere"); err == nil {
		t.Fatal("a service with no map was queued")
	}
	if err := e.st.RemoveDataLogin(ctx, operator, e.app.Slug, "main", store.DataLoginCheck); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main"); err == nil {
		t.Fatal("queued without a login")
	}
}

func TestIsolationScheduleIsOffWhenAskedAndJittered(t *testing.T) {
	e := newIsoEnv(t)
	e.prov.IsolationEvery = -1
	if e.round() != 0 || len(e.isolationRuns()) != 0 {
		t.Fatal("a scheduled check ran with the schedule off")
	}
	// an operator's queued run still runs
	if _, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main"); err != nil {
		t.Fatal(err)
	}
	if e.round() == 0 || len(e.isolationRuns()) != 1 {
		t.Fatal("the queued run did not run")
	}
}

func TestIsolationCheckThatCannotBeMade(t *testing.T) {
	e := newIsoEnv(t)
	e.register("127.0.0.1", 1) // nothing listens
	e.markTested()             // it went away after the login's test
	e.round()
	runs := e.isolationRuns()
	if len(runs) != 1 || runs[0].State != "failed" || *runs[0].Result != datamap.ResultFailed {
		t.Fatalf("runs: %+v", runs)
	}
	rep := e.isolationReport(runs[0])
	if rep.Error == nil || rep.Error.Code != "unreachable" || rep.TenantID != "" {
		t.Fatalf("report: %+v", rep)
	}
	bl, _ := e.st.Backlog(ctx)
	if len(bl.Isolation) != 1 || bl.Isolation[0].Result != "failed" {
		t.Fatalf("%+v", bl.Isolation)
	}
	// a check that could not be made is tried again within the hour, not after a day
	e.ageRuns("61 minutes")
	if e.round() == 0 || len(e.isolationRuns()) != 2 {
		t.Fatal("a failed check was not tried again")
	}
}

func TestPruneKeepsTheLatestIsolationRun(t *testing.T) {
	e := newIsoEnv(t)
	e.round()
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET expires_at = now() - interval '1 day' WHERE kind = 'isolation'`); err != nil {
		t.Fatal(err)
	}
	if n, err := e.st.PruneDataRuns(ctx); err != nil || n != 0 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	e.ageRuns("1 hour")
	if _, err := e.st.QueueIsolationRun(ctx, operator, e.app.Slug, "main"); err != nil {
		t.Fatal(err)
	}
	e.round()
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET expires_at = now() - interval '1 day' WHERE kind = 'isolation'`); err != nil {
		t.Fatal(err)
	}
	if n, err := e.st.PruneDataRuns(ctx); err != nil || n != 1 || len(e.isolationRuns()) != 1 {
		t.Fatalf("pruned %d, %d left: %v", n, len(e.isolationRuns()), err)
	}
}
