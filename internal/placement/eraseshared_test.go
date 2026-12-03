// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// The person's row of an app's shared table of people (ADR 0012 §23.7, W11 review finding 7): an organisation's
// deletion removes its own rows and never the shared ones, so when no organisation of the erased person is left to
// erase (each is being deleted, or deleted), a run of the shared rows only clears their row there.

// sharedPeople gives the notes app a table of people shared by its organisations (the app's own id of a person, and
// Matura's in matura_id), marks it in the map (name and address are cleared, the row stays), and lets the delete login
// clear those columns.
func (e *dataEnv) sharedPeople() {
	e.t.Helper()
	if _, err := e.appDB.Exec(ctx, `CREATE TABLE app_person (id uuid PRIMARY KEY, matura_id uuid UNIQUE, name text,
		address text)`); err != nil {
		e.t.Fatal(err)
	}
	e.changeMap(func(m *datamap.Map) {
		m.People = &datamap.People{Type: "uuid", Table: "public.app_person", Column: "id", MaturaID: "matura_id"}
		m.Shared = append(m.Shared, datamap.Shared{Name: "public.app_person", Reason: "the app's people",
			Person: &datamap.Person{Column: "id", Erase: datamap.EraseClear, Clear: []string{"name", "address"}}})
	})
	q := pgx.Identifier{"w7del" + e.sfx}.Sanitize()
	if _, err := e.appDB.Exec(ctx, `GRANT SELECT (id, matura_id, name, address), UPDATE (name, address) ON app_person
		TO `+q); err != nil {
		e.t.Fatal(err)
	}
}

// appPerson puts a person's row into the app's table of people and returns the app's id of them.
func (e *dataEnv) appPerson(person uuid.UUID, name string) uuid.UUID {
	e.t.Helper()
	id := ids.New()
	if _, err := e.appDB.Exec(ctx, `INSERT INTO app_person VALUES ($1, $2, $3, $3 || ' Road 1')`, id, person,
		name); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// personRow is the person's row of the app's table of people: name, address, and whether it still names them.
func (e *dataEnv) personRow(appID uuid.UUID) (name, address *string, matura *uuid.UUID) {
	e.t.Helper()
	if err := e.appDB.QueryRow(ctx, `SELECT name, address, matura_id FROM app_person WHERE id = $1`, appID).
		Scan(&name, &address, &matura); err != nil {
		e.t.Fatal(err)
	}
	return name, address, matura
}

func (e *dataEnv) installationAudits(action string) []string {
	e.t.Helper()
	rows, err := e.su.Query(ctx, `SELECT data::text FROM audit_event WHERE tenant_id IS NULL AND action = $1`, action)
	if err != nil {
		e.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// A person whose every organisation is being deleted: no organisation's run is made, and a run of the shared rows
// clears their row of the app's table of people, by the approved map and the registered login. Another person's row
// stays; the person's row stays too, emptied; a second erasure is refused and adds nothing; a person who never used
// the app gets no run.
func TestErasureInOnlyDeletingOrganisationsClearsTheSharedRow(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.sharedPeople()
	a, b := e.tenant("orga"), e.tenant("orgb")
	ana, bo, cy := e.person("ana"), e.person("bo"), e.person("cy")
	for _, m := range []struct{ tenant, person uuid.UUID }{{a, ana}, {b, ana}, {a, bo}} {
		if _, err := e.st.AddMember(ctx, operator, m.tenant, m.person, "member"); err != nil {
			t.Fatal(err)
		}
	}
	anaApp, boApp := e.appPerson(ana, "Ana"), e.appPerson(bo, "Bo")
	e.work(a, anaApp, boApp)
	e.approve()
	e.deleting(a)
	e.deleting(b)

	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	r := e.eraseRun(ana)
	if r.TenantID != nil || r.Kind != "erase" || r.State != "queued" || r.Runner != "matura" ||
		r.Person != store.Pseudonym(ana) {
		t.Fatalf("run of the shared rows: %+v", r)
	}
	if raw, _ := json.Marshal(r); strings.Contains(string(raw), ana.String()) {
		t.Fatalf("the person's id in the run: %s", raw)
	}
	// a person who never belonged to an organisation that uses the app has no rows there: no run
	if err := e.st.DeleteUser(ctx, operator, cy); err != nil {
		t.Fatal(err)
	}
	if runs, err := e.st.UserDataErasures(ctx, cy); err != nil || len(runs) != 0 {
		t.Fatalf("runs of a person the app never had: %v %+v", err, runs)
	}

	for e.round() > 0 {
	}
	r = e.eraseRun(ana)
	if r.State != "succeeded" || r.Result == nil || *r.Result != "erased" || !r.Final || r.Deleted != 1 {
		t.Fatalf("the run: %+v %s", r, e.fullReport(r))
	}
	rep := e.report(r)
	if rep.TenantID != "" || rep.Totals.Cleared != 1 || len(rep.Tables) != 1 || rep.Tables[0].Table != "public.app_person" {
		t.Fatalf("report: %s", e.fullReport(r))
	}
	if name, address, matura := e.personRow(anaApp); name != nil || address != nil || matura == nil || *matura != ana {
		t.Fatalf("the person's row: %v %v %v", name, address, matura)
	}
	if name, address, matura := e.personRow(boApp); name == nil || *name != "Bo" || address == nil || matura == nil ||
		*matura != bo {
		t.Fatal("another person's row changed")
	}
	done := e.installationAudits("app.person_erased")
	if len(done) != 1 || !strings.Contains(done[0], store.Pseudonym(ana)) || strings.Contains(done[0], ana.String()) ||
		!strings.Contains(done[0], `"scope": "shared"`) {
		t.Fatalf("the installation's audit entry: %v", done)
	}
	for _, tid := range []uuid.UUID{a, b} {
		if e.audits(tid, "app.person_erased") != 0 || e.audits(tid, "app.person_erasure_requested") != 0 {
			t.Fatal("a run of the shared rows in an organisation's log")
		}
	}

	// erasing again is refused and adds nothing
	if err := e.st.DeleteUser(ctx, operator, ana); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a second erasure: %v", err)
	}
	if runs, _ := e.st.UserDataErasures(ctx, ana); len(runs) != 1 {
		t.Fatalf("runs after a second erasure: %+v", runs)
	}
	if e.round() != 0 {
		t.Fatal("work after the erasure")
	}
}

// Without a person mark on a shared entry (a map that marks only organisations' tables), a person in only deleting
// organisations gets no run: the organisations' deletions remove everything the map marks.
func TestErasureWithoutASharedMarkInDeletingOrganisationsQueuesNothing(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	e.approve()
	e.deleting(a)
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	if runs, err := e.st.UserDataErasures(ctx, ana); err != nil || len(runs) != 0 {
		t.Fatalf("runs: %v %+v", err, runs)
	}
}

// Without a registered delete login, the run of the shared rows is held where operators see it, said once in the
// installation's log, and nothing in the app's database changes.
func TestSharedErasureWithoutALoginIsHeld(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.sharedPeople()
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	anaApp := e.appPerson(ana, "Ana")
	e.approve()
	if _, err := e.su.Exec(ctx, `DELETE FROM app_data_login WHERE app_id = $1 AND purpose = 'delete'`,
		e.app.ID); err != nil {
		t.Fatal(err)
	}
	e.deleting(a)
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	for e.round() > 0 {
	}
	r := e.eraseRun(ana)
	rep := e.report(r)
	if r.State != "queued" || r.TenantID != nil || rep.Result != datamap.ResultFailed || rep.Error == nil ||
		rep.Error.Code != "no-delete-login" {
		t.Fatalf("held run: %+v %s", r, e.fullReport(r))
	}
	held, _, err := e.st.ListDataRuns(ctx, operator, store.DataRunQuery{Kind: "erase", Held: true}, store.Page{Limit: 10})
	if err != nil || len(held) != 1 || held[0].ID != r.ID {
		t.Fatalf("held list: %v %+v", err, held)
	}
	if said := e.installationAudits("app.person_erasure_held"); len(said) != 1 ||
		strings.Contains(said[0], ana.String()) {
		t.Fatalf("the hold: %v", said)
	}
	if e.audits(a, "app.person_erasure_held") != 0 {
		t.Fatal("a run of the shared rows held in an organisation's log")
	}
	if name, _, _ := e.personRow(anaApp); name == nil || *name != "Ana" {
		t.Fatal("the row changed without a login")
	}
}

// The person's only organisation starts being deleted after the erasure was queued: its run ends superseded, and a
// run of the shared rows takes over the person's row of the table of people.
func TestSupersededErasureHandsTheSharedRowOn(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.sharedPeople()
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	anaApp := e.appPerson(ana, "Ana")
	e.approve()
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	if r := e.eraseRun(ana); r.TenantID == nil || *r.TenantID != a {
		t.Fatalf("the organisation's run: %+v", r)
	}
	e.deleting(a)
	for e.round() > 0 {
	}
	runs, err := e.st.UserDataErasures(ctx, ana)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs: %v %+v", err, runs)
	}
	if runs[0].Result == nil || *runs[0].Result != store.ResultSuperseded || runs[1].TenantID != nil ||
		runs[1].Result == nil || *runs[1].Result != "erased" {
		t.Fatalf("runs: %+v %+v", runs[0], runs[1])
	}
	if name, address, _ := e.personRow(anaApp); name != nil || address != nil {
		t.Fatal("the shared row was not cleared")
	}
}

// When no binding of the app's service on the server holds Matura's storage any more (every one deleted, and their
// logins dropped with them), the run of the shared rows ends nothing_to_erase instead of failing for ever.
func TestSharedErasureWithNoStorageLeftEndsNothingToErase(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.sharedPeople()
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	e.approve()
	in, err := e.st.CreateServiceInstance(ctx, operator, e.keys, store.NewDBServer{Kind: "postgres",
		Name: "gone" + e.sfx, Host: "127.0.0.1", Port: 9, AdminUser: "nobody", AdminPassword: "unused-password",
		SSLMode: "disable"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.su.Exec(ctx, `UPDATE service_instance SET status = 'disabled' WHERE id = $1`, in.ID); err != nil {
		t.Fatal(err)
	}
	e.deleting(a)
	// the app's shared database on that server, Matura-managed, whose bindings are all deleted
	if _, err := e.su.Exec(ctx, `UPDATE binding SET manager = 'platform', instance_id = $2, state = 'deleted'
		WHERE app_id = $1`, e.app.ID, in.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	for e.round() > 0 {
	}
	r := e.eraseRun(ana)
	if r.State != "succeeded" || r.Result == nil || *r.Result != store.ResultNothingToErase || !r.Final {
		t.Fatalf("run: %+v %s", r, e.fullReport(r))
	}
	if said := e.installationAudits("app.person_erasure_nothing_to_erase"); len(said) != 1 {
		t.Fatalf("audit: %v", said)
	}
}

// With delete.by: agent, the run of the shared rows is listed to the app's agent as shared, with no organisation, and
// is not ended superseded although every binding of the person is being deleted. Its report names no organisation;
// one that names an organisation is refused.
func TestSharedErasureByTheAgent(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	e.sharedPeople()
	e.changeMap(func(m *datamap.Map) { m.Delete.By = datamap.ByAgent })
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	e.approve()
	e.deleting(a)
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	app, err := e.st.GetApp(ctx, e.app.Slug)
	if err != nil {
		t.Fatal(err)
	}
	due, err := e.st.AgentErasures(ctx, app, 10)
	if err != nil || len(due) != 1 || !due[0].Shared || due[0].TenantID != uuid.Nil || due[0].PersonID != ana {
		t.Fatalf("listed: %v %+v", err, due)
	}
	hash := app.Manifest.Data.Services["main"].Hash()
	rep := datamap.Report{Format: datamap.ReportFormat, Kind: datamap.KindErase, Result: datamap.ResultErased,
		TenantID: a.String(), Map: datamap.MapInfo{Hash: hash, Version: 1, By: datamap.ByAgent},
		Tables: []datamap.TableReport{}, Findings: []datamap.Finding{}}
	var inv *store.InvalidError
	if _, err := e.st.AgentErasureReport(ctx, app, due[0].RunID, rep); !errors.As(err, &inv) {
		t.Fatalf("a report that names an organisation: %v", err)
	}
	rep.TenantID = ""
	out, err := e.st.AgentErasureReport(ctx, app, due[0].RunID, rep)
	if err != nil || out.State != "succeeded" || out.Result == nil || *out.Result != "erased" || out.TenantID != nil {
		t.Fatalf("the agent's report: %v %+v", err, out)
	}
}
