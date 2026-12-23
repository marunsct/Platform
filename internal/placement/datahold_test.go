// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// The review of the data lifecycle (docs/review/2026-12-02-data-lifecycle-review.md): a hold that cannot be lifted
// without a person's recorded decision (H4), a verdict that needs the login to be shown to see each table's rows in the
// run that gives it (H5), jobs that use only tested logins (M2), a claim that cannot be repeated into a scan of the
// app's database at every turn (M8), and a time budget (M6).

// heldWith asserts that the binding is held, and that its error says this.
func (e *dataEnv) heldWith(tid uuid.UUID, text string) store.Binding {
	e.t.Helper()
	b := e.binding(tid)
	if b.State != "retiring" || b.Error == nil || !strings.Contains(*b.Error, text) {
		e.t.Fatalf("not held with %q: %+v %v", text, b, b.Error)
	}
	return b
}

// Removing the check login while an organisation's deletion depends on it needs a person and a reason, both recorded;
// a claim made after it does not finish the binding unchecked, and the binding is held until an operator overrides.
func TestRemovingTheLoginDoesNotLiftTheHold(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.rows(e.tenant("orgb"), 1)
	e.deleting(a)

	// a token, or a person without a reason, cannot remove it
	var inUse *store.LoginInUseError
	if err := e.st.RemoveDataLogin(ctx, operator, e.app.Slug, "main", store.DataLoginCheck); !errors.As(err, &inUse) ||
		inUse.Deletions != 1 {
		t.Fatalf("removed without a person: %v", err)
	}
	if err := e.st.RemoveDataLoginWith(ctx, operator, e.app.Slug, "main", store.DataLoginCheck,
		store.DataLoginRemoval{Person: true, Reason: "short"}); !errors.As(err, &inUse) {
		t.Fatalf("removed without a reason: %v", err)
	}
	if err := e.st.RemoveDataLoginWith(ctx, operator, e.app.Slug, "main", store.DataLoginCheck,
		store.DataLoginRemoval{Person: true, Reason: "the database moved to another server"}); err != nil {
		t.Fatal(err)
	}
	if e.audits(a, "binding.data_check_removed") != 1 {
		t.Fatal("the organisation's log does not say the check was removed")
	}
	// the app claims; nothing can be counted, and the binding is held, not finished
	if got := e.claim(a); got.State != "retiring" {
		t.Fatalf("a claim after the login was removed: %+v", got)
	}
	e.round()
	e.heldWith(a, "check login registered when the deletion began was removed")
	rep := e.report(e.runs(a, "check")[0])
	if rep.Error == nil || rep.Error.Code != "no-login" {
		t.Fatalf("report: %+v", rep)
	}
	// the operator's word needs an override with a reason, recorded as held and not checked
	_, _, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main", store.DataVouch{})
	var held *store.DataHeldError
	if !errors.As(err, &held) || held.Result != store.ResultNoCheck {
		t.Fatalf("a vouch without an override: %v", err)
	}
	b, _, err := e.st.VouchBindingDataDeleted(ctx, operator, a, e.app.Slug, "main",
		store.DataVouch{OverrideHold: true, Reason: "the app's database was restored empty"})
	if err != nil || b.State != "deleted" {
		t.Fatalf("override: %v %+v", err, b)
	}
	v := e.runs(a, "vouch")
	if len(v) != 1 || !strings.Contains(strings.ReplaceAll(string(e.fullReport(v[0])), " ", ""), `"held":true`) {
		t.Fatalf("vouch: %+v", v)
	}
}

// A binding that was claimed and held, whose login is removed afterwards (by a person, with a reason), is taken by the
// next turn and held with the new reason: never left with the old text, never finished.
func TestClaimedBindingWhoseLoginGoesIsHeldAgain(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.deleting(a)
	e.claim(a)
	e.round()
	e.heldWith(a, "data held (rows)")
	if err := e.st.RemoveDataLoginWith(ctx, operator, e.app.Slug, "main", store.DataLoginCheck,
		store.DataLoginRemoval{Person: true, Reason: "replacing the check login"}); err != nil {
		t.Fatal(err)
	}
	e.due()
	if e.round() < 1 {
		t.Fatal("the held binding was not taken again")
	}
	e.heldWith(a, "was removed")
}

// Dropping the map from the manifest during a deletion is written to the organisation's log, and the claim is held.
func TestDroppingTheMapDoesNotLiftTheHold(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.deleting(a)
	m := e.app.Manifest
	m.Data = nil
	app, _, err := e.st.ApplyApp(ctx, operator, m)
	if err != nil {
		t.Fatal(err)
	}
	e.app = app
	if e.audits(a, "binding.data_map_changed") != 1 {
		t.Fatal("the organisation's log does not say the map changed")
	}
	if got := e.claim(a); got.State != "retiring" {
		t.Fatalf("a claim after the map was dropped: %+v", got)
	}
	e.round()
	e.heldWith(a, "data map was removed")
}

// Reshaping the map so that the organisation's rows are no longer counted (a keep rule that keeps every row, the child
// table moved to shared) gives a zero that a person has not approved: the binding stays held until the new map is
// approved.
func TestReshapedMapNeedsApproval(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.rows(e.tenant("orgb"), 1)
	e.deleting(a)
	if _, err := e.appDB.Exec(ctx, `GRANT SELECT (title) ON notebook TO `+pgx.Identifier{e.role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	e.changeMap(func(m *datamap.Map) {
		m.Tables = []datamap.Table{{Name: "notebook", Column: "org_id",
			Keep: &datamap.Keep{Column: "title", In: []string{"secret title"}}}}
		m.Shared = append(m.Shared, datamap.Shared{Name: "note", Reason: "said to be shared"})
	})
	e.claim(a)
	e.round()
	e.heldWith(a, "no operator has approved")
	if r := e.runs(a, "check")[0]; r.Result == nil || *r.Result != datamap.ResultUnapproved {
		t.Fatalf("check: %+v", r)
	}
	// a person approves the new map: that is the recorded decision, and the deletion ends
	e.approve()
	e.due()
	e.round()
	if b := e.binding(a); b.State != "deleted" {
		t.Fatalf("after the approval: %+v", b)
	}
}

// A job uses only a login whose test passed: an untested one, one the test refused, and one given more power after
// its test are never opened for counting.
func TestJobsUseOnlyTestedLogins(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.register(e.host, e.port) // never tested
	e.approve()
	a := e.tenant("orga")
	e.deleting(a)
	e.claim(a)
	e.round()
	e.heldWith(a, "has not been tested")
	if rep := e.report(e.runs(a, "check")[0]); rep.Error == nil || rep.Error.Code != "login-not-tested" {
		t.Fatalf("report: %+v", rep)
	}
	// tested and refused: it can write
	if _, err := e.appDB.Exec(ctx, `GRANT UPDATE ON note TO `+pgx.Identifier{e.role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	tester := &placement.DataLogins{Store: e.st, Keys: e.keys, Timeout: 20 * time.Second}
	if l, _, err := tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck); err != nil || l.Status != "failing" {
		t.Fatalf("test: %v %+v", err, l)
	}
	e.due()
	e.round()
	e.heldWith(a, "failed its test")
	// tested and passed, and given more power afterwards: the job looks again and refuses it
	if _, err := e.appDB.Exec(ctx, `REVOKE UPDATE ON note FROM `+pgx.Identifier{e.role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if l, _, err := tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginCheck); err != nil || l.Status != "ok" {
		t.Fatalf("test: %v %+v", err, l)
	}
	if _, err := e.appDB.Exec(ctx, `ALTER ROLE `+pgx.Identifier{e.role}.Sanitize()+` BYPASSRLS`); err != nil {
		t.Fatal(err)
	}
	e.due()
	e.round()
	e.heldWith(a, "failed its test")
	// no isolation check is scheduled with a login that was never tested
	f := newDataEnv(t, true, "")
	f.register(f.host, f.port)
	f.prov.IsolationEvery = 24 * time.Hour
	f.round()
	if n := len(f.isolationRuns()); n != 0 {
		t.Fatalf("isolation runs with an untested login: %d", n)
	}
}

// An app that calls :deleted again and again does not reset the back-off: the check runs when it is due, not at each
// call.
func TestRepeatedClaimsKeepTheBackoff(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(a, 1)
	e.deleting(a)
	e.claim(a)
	e.round()
	e.heldWith(a, "data held (rows)")
	var attempts int
	var next time.Time
	read := func() {
		t.Helper()
		if err := e.su.QueryRow(ctx, `SELECT attempts, next_attempt_at FROM binding WHERE tenant_id = $1`, a).
			Scan(&attempts, &next); err != nil {
			t.Fatal(err)
		}
	}
	read()
	wantAttempts, wantNext := attempts, next
	for range 5 {
		e.claim(a)
	}
	read()
	if attempts != wantAttempts || !next.Equal(wantNext) || e.round() != 0 {
		t.Fatalf("repeated claims changed the back-off: %d %s, was %d %s", attempts, next, wantAttempts, wantNext)
	}
	if n := len(e.runs(a, "check")); n != 1 {
		t.Fatalf("checks: %d", n)
	}
}

// Review H5: one table seen proves only that table. A table whose policy hides every row from the check login (a
// policy for the app's role only) counts zero for ever; its zero is never believed, while the app's rows stay there.
func TestEachTableIsShownInTheRun(t *testing.T) {
	e := newDataEnv(t, true, "rls")
	rt := "b6only" + e.sfx
	for _, s := range []string{
		`CREATE ROLE ` + rt + ` NOLOGIN`,
		`CREATE TABLE attachment (id uuid PRIMARY KEY, org_id uuid NOT NULL)`,
		`CREATE INDEX ON attachment (org_id)`,
		`ALTER TABLE attachment ENABLE ROW LEVEL SECURITY`, `ALTER TABLE attachment FORCE ROW LEVEL SECURITY`,
		`CREATE POLICY only_app ON attachment TO ` + rt + ` USING (true)`,
		`GRANT SELECT (id, org_id) ON attachment TO ` + pgx.Identifier{e.role}.Sanitize(),
	} {
		if _, err := e.appDB.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	t.Cleanup(func() { _, _ = e.appDB.Exec(ctx, `DROP TABLE attachment; DROP ROLE `+rt) })
	e.changeMap(func(m *datamap.Map) {
		m.Tables = append(m.Tables, datamap.Table{Name: "attachment", Column: "org_id"})
	})
	a, b := e.tenant("orga"), e.tenant("orgb")
	e.rows(b, 1)
	if _, err := e.appDB.Exec(ctx, `INSERT INTO attachment VALUES (gen_random_uuid(), $1), (gen_random_uuid(), $2)`,
		a, b); err != nil {
		t.Fatal(err)
	}
	// the login's test sees B's notebook: the login works, which says nothing about attachment
	e.registerReal()
	e.approve()
	e.deleting(a)
	e.claim(a) // the app deleted its notebooks, and left its attachment
	e.round()
	e.heldWith(a, "sees the rows of 1 tables")
	rep := e.report(e.runs(a, "check")[0])
	if rep.Result != datamap.ResultUnproven || len(rep.Runner.Unproven) != 1 || rep.Runner.Unproven[0] != "public.attachment" {
		t.Fatalf("report: %+v", rep.Runner)
	}
}

// Review M6: a check that runs out of its time budget is unproven, says the database is too large for the budget, and
// waits an hour or more before the next try, not a minute.
func TestCheckOutOfBudgetWaitsLonger(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.registerReal()
	e.approve()
	a := e.tenant("orga")
	e.rows(a, 1)
	e.deleting(a)
	e.claim(a)
	e.prov.DataTimeout = time.Nanosecond
	e.round()
	e.heldWith(a, "too large to count within the check's time budget")
	var next time.Time
	if err := e.su.QueryRow(ctx, `SELECT next_attempt_at FROM binding WHERE tenant_id = $1`, a).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if time.Until(next) < 50*time.Minute {
		t.Fatalf("the next check is due in %s", time.Until(next))
	}
	rep := e.report(e.runs(a, "check")[0])
	if rep.Error == nil || rep.Error.Code != "budget" {
		t.Fatalf("report: %+v", rep)
	}
}
