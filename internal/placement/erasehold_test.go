// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/store"
)

// Tests added by the W11 review (docs/review/2026-12-03-w11-review.md).

// eraseRun is the one erase run of a person, with its report.
func (e *dataEnv) eraseRun(person [16]byte) store.DataRun {
	e.t.Helper()
	runs, err := e.st.UserDataErasures(ctx, person)
	if err != nil || len(runs) != 1 {
		e.t.Fatalf("erase runs: %v %+v", err, runs)
	}
	return runs[0]
}

// During a rolling upgrade an older replica's sweep of stale runs closes an erase run that was interrupted in a turn
// as failed, with an expiry. This build takes it back: it is never pruned, it is queued again, and it erases.
func TestEraseRunClosedByAnOlderReplicaIsTakenBack(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	a := e.tenant("orga")
	ana, bo := e.person("ana"), e.person("bo")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	e.work(a, ana, bo)
	e.approve()
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	// what the older sweep writes (NextDataJob before W11): failed, finished, with an expiry; here already past
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET state = 'failed', result = 'failed', finished_at = now(),
		expires_at = now() - interval '1 day' WHERE kind = 'erase'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.PruneDataRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if r := e.eraseRun(ana); r.State != "failed" {
		t.Fatalf("after pruning: %+v", r)
	}
	for e.round() > 0 {
	}
	r := e.eraseRun(ana)
	if r.State != "succeeded" || r.Result == nil || *r.Result != "erased" || !r.Final {
		t.Fatalf("the run an older replica closed: %+v", r)
	}
	if _, n := personRows(t, e.appDB, a, ana); n != 0 {
		t.Fatalf("%d rows of the erased person left", n)
	}
	var expires *time.Time
	if err := e.su.QueryRow(ctx, `SELECT expires_at FROM data_run WHERE id = $1`, r.ID).Scan(&expires); err != nil ||
		expires != nil {
		t.Fatalf("the record of an erasure has an expiry: %v %v", expires, err)
	}
}

// A stored map that this build's rules refuse (a shared table erased by deleting its rows, which an older build
// accepted) cannot pass at any turn: the run is held with a code of its own and a long back-off, said once, and nothing
// in the app's database is changed. It is not tried again every few minutes for ever.
func TestErasureByAMapThisBuildRefusesIsHeldClearly(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	a := e.tenant("orga")
	ana, bo := e.person("ana"), e.person("bo")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	e.work(a, ana, bo)
	if _, err := e.appDB.Exec(ctx, `CREATE TABLE person_card (id uuid PRIMARY KEY, name text);
		INSERT INTO person_card VALUES ('`+ana.String()+`', 'A Name')`); err != nil {
		t.Fatal(err)
	}
	// written past the rules of this build, as a manifest applied by an older one lies in the database
	if _, err := e.su.Exec(ctx, `UPDATE app SET manifest = jsonb_set(manifest, '{data,services,main,shared}',
		'[{"name": "public.person_card", "reason": "people", "person": {"column": "id", "erase": "delete"}}]'::jsonb,
		true) WHERE id = $1`, e.app.ID); err != nil {
		t.Fatal(err)
	}
	e.approve()
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	for e.round() > 0 {
	}
	r := e.eraseRun(ana)
	var rep datamap.Report
	if err := json.Unmarshal(r.Report, &rep); err != nil || r.State != "queued" || rep.Result != datamap.ResultFailed ||
		rep.Error == nil || rep.Error.Code != store.EraseMapInvalid {
		t.Fatalf("held run: %v %+v %s", err, r, r.Report)
	}
	if r.NextAttemptAt == nil || time.Until(*r.NextAttemptAt) < 50*time.Minute {
		t.Fatalf("the next turn of a run that cannot pass is due at %v", r.NextAttemptAt)
	}
	held, _, err := e.st.ListDataRuns(ctx, operator, store.DataRunQuery{Kind: "erase", Held: true}, store.Page{Limit: 10})
	if err != nil || len(held) != 1 || held[0].ID != r.ID {
		t.Fatalf("held list: %v %+v", err, held)
	}
	var cards int
	if err := e.appDB.QueryRow(ctx, `SELECT count(*) FROM person_card`).Scan(&cards); err != nil || cards != 1 {
		t.Fatalf("the shared row: %d %v", cards, err)
	}
	if _, n := personRows(t, e.appDB, a, ana); n != 4 {
		t.Fatalf("rows changed by a map this build refuses: %d left of 4", n)
	}
	var data []byte
	if err := e.su.QueryRow(ctx, `SELECT data FROM audit_event WHERE tenant_id IS NULL
		AND action = 'app.person_erasure_held'`).Scan(&data); err != nil ||
		!strings.Contains(string(data), store.EraseMapInvalid) || strings.Contains(string(data), ana.String()) {
		t.Fatalf("the installation's audit entry: %v %s", err, data)
	}
}

// An erase run nobody has taken for a day (no agent runs beside the app) shows in the operator's list of held runs.
func TestErasureNobodyTakesIsListedAsHeld(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.changeMap(func(m *datamap.Map) { m.Delete.By = datamap.ByAgent })
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	r := e.eraseRun(ana)
	if r.Runner != "agent" || r.State != "queued" {
		t.Fatalf("run: %+v", r)
	}
	list := func() int {
		held, _, err := e.st.ListDataRuns(ctx, operator, store.DataRunQuery{Kind: "erase", Held: true},
			store.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(held)
	}
	if list() != 0 {
		t.Fatal("a run queued just now is listed as held")
	}
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET created_at = now() - interval '25 hours' WHERE id = $1`,
		r.ID); err != nil {
		t.Fatal(err)
	}
	if list() != 1 {
		t.Fatal("a run nobody took for a day is not listed as held")
	}
}
