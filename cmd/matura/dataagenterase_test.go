// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/datamap"
)

// TestAgentErasesAPerson: the agent runs the erase runs maturad lists (ADR 0012 §23), with the map maturad holds and
// its own login: the person's rows of that organisation go, the same person's rows of another organisation and other
// people's rows stay, the report goes back to maturad, and the person's id is in no line of the log.
func TestAgentErasesAPerson(t *testing.T) {
	w := newAgentWorld(t)
	ctx := context.Background()
	person, other := uuid.New(), uuid.New()
	login, err := url.Parse(w.deleteURL)
	if err != nil {
		t.Fatal(err)
	}
	// tasks name their author by Matura's user id; the map marks it
	if _, err := w.app.Exec(ctx, `ALTER TABLE task ADD COLUMN author uuid;
		WITH n AS (SELECT id, row_number() OVER (PARTITION BY project_id ORDER BY id) AS i FROM task)
		UPDATE task SET author = CASE WHEN n.i <= 2 THEN '`+person.String()+`'::uuid ELSE '`+other.String()+`'::uuid END
		FROM n WHERE n.id = task.id;
		GRANT SELECT (author) ON task TO `+login.User.Username()); err != nil {
		t.Fatal(err)
	}
	for i := range w.fake.mp.Tables {
		if strings.HasSuffix(w.fake.mp.Tables[i].Name, ".task") {
			w.fake.mp.Tables[i].Person = &datamap.Person{Column: "author", Erase: datamap.EraseDelete}
		}
	}
	w.fake.retiring, w.fake.state = nil, "ready" // no deletion under way: only the erasure
	run := uuid.New()
	w.fake.erasures = []map[string]any{{"run_id": run, "tenant_id": w.orgA, "service": "main", "person_id": person}}
	count := func(org, who uuid.UUID) (n int) {
		_ = w.app.QueryRow(ctx, `SELECT count(*) FROM task JOIN project p ON p.id = task.project_id
			WHERE p.org_id = $1 AND task.author = $2`, org, who).Scan(&n)
		return n
	}
	aOther, bPerson, bOther := count(w.orgA, other), count(w.orgB, person), count(w.orgB, other)
	if count(w.orgA, person) != 8 || aOther != 4 || bPerson != 4 || bOther != 2 {
		t.Fatalf("the seed: %d %d %d %d", count(w.orgA, person), aOther, bPerson, bOther)
	}
	code, out, errs := w.agent("--once")
	if code != 0 {
		t.Fatalf("agent: %d\n%s\n%s", code, out, errs)
	}
	if count(w.orgA, person) != 0 || count(w.orgA, other) != aOther || count(w.orgB, person) != bPerson ||
		count(w.orgB, other) != bOther {
		t.Fatalf("A: person %d, other %d (was %d); B: person %d (was %d), other %d (was %d)", count(w.orgA, person),
			count(w.orgA, other), aOther, count(w.orgB, person), bPerson, count(w.orgB, other), bOther)
	}
	if len(w.fake.reports) != 1 || w.fake.reports[0]["result"] != "erased" || w.fake.reports[0]["kind"] != "erase" {
		t.Fatalf("reports: %v", w.fake.reports)
	}
	if strings.Contains(out+errs, person.String()) {
		t.Fatalf("the person's id was printed:\n%s\n%s", out, errs)
	}
	// nothing is due any more: a second pass does nothing
	if code, out, errs := w.agent("--once"); code != 0 || len(w.fake.reports) != 1 {
		t.Fatalf("again: %d %d\n%s\n%s", code, len(w.fake.reports), out, errs)
	}
}

// A stored map that this build's rules refuse (a shared table erased by deleting, which an older maturad accepted) is
// not tried in silence at every pass: the agent changes nothing and tells maturad, which holds the run for operators.
func TestAgentReportsAMapItCannotRun(t *testing.T) {
	w := newAgentWorld(t)
	ctx := context.Background()
	person := uuid.New()
	if _, err := w.app.Exec(ctx, `CREATE TABLE person_card (id uuid PRIMARY KEY, name text);
		INSERT INTO person_card VALUES ('`+person.String()+`', 'A Name')`); err != nil {
		t.Fatal(err)
	}
	w.fake.mp.Shared = append(w.fake.mp.Shared, datamap.Shared{Name: "public.person_card", Reason: "people",
		Person: &datamap.Person{Column: "id", Erase: datamap.EraseDelete}})
	w.fake.retiring, w.fake.state = nil, "ready"
	run := uuid.New()
	w.fake.erasures = []map[string]any{{"run_id": run, "tenant_id": w.orgA, "service": "main", "person_id": person}}
	code, out, errs := w.agent("--once")
	if code == 0 {
		t.Fatalf("the agent called a pass with a map it cannot run a success:\n%s\n%s", out, errs)
	}
	var left int
	if err := w.app.QueryRow(ctx, `SELECT count(*) FROM person_card`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("the shared row: %d %v", left, err)
	}
	if len(w.fake.reports) != 1 || w.fake.reports[0]["result"] != "failed" {
		t.Fatalf("reports: %v", w.fake.reports)
	}
	if e, _ := w.fake.reports[0]["error"].(map[string]any); e["code"] != "map-invalid" {
		t.Fatalf("the report's code: %v", w.fake.reports[0]["error"])
	}
	if strings.Contains(out+errs, person.String()) || !strings.Contains(out+errs, "map-invalid") {
		t.Fatalf("the log:\n%s\n%s", out, errs)
	}
}

// TestAgentErasesTheSharedRowsOnly: a run of the shared rows only (ADR 0012 §23.7: no organisation of the person is
// left to erase) clears the person's row of the shared table of people and nothing else: not their rows of any
// organisation, not another person's row. The report names no organisation.
func TestAgentErasesTheSharedRowsOnly(t *testing.T) {
	w := newAgentWorld(t)
	ctx := context.Background()
	person, other := uuid.New(), uuid.New()
	login, err := url.Parse(w.deleteURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.app.Exec(ctx, `ALTER TABLE task ADD COLUMN author uuid;
		UPDATE task SET author = '`+person.String()+`'::uuid;
		CREATE TABLE person_card (id uuid PRIMARY KEY, name text);
		INSERT INTO person_card VALUES ('`+person.String()+`', 'A Name'), ('`+other.String()+`', 'B Name');
		GRANT SELECT (author) ON task TO `+login.User.Username()+`;
		GRANT SELECT (id, name), UPDATE (name) ON person_card TO `+login.User.Username()); err != nil {
		t.Fatal(err)
	}
	for i := range w.fake.mp.Tables {
		if strings.HasSuffix(w.fake.mp.Tables[i].Name, ".task") {
			w.fake.mp.Tables[i].Person = &datamap.Person{Column: "author", Erase: datamap.EraseDelete}
		}
	}
	w.fake.mp.Shared = append(w.fake.mp.Shared, datamap.Shared{Name: "public.person_card", Reason: "people",
		Person: &datamap.Person{Column: "id", Erase: datamap.EraseClear, Clear: []string{"name"}}})
	w.fake.retiring, w.fake.state = nil, "ready"
	var tasks int
	if err := w.app.QueryRow(ctx, `SELECT count(*) FROM task`).Scan(&tasks); err != nil || tasks == 0 {
		t.Fatalf("the seed: %d %v", tasks, err)
	}
	run := uuid.New()
	w.fake.erasures = []map[string]any{{"run_id": run, "tenant_id": uuid.Nil, "shared": true, "service": "main",
		"person_id": person}}
	code, out, errs := w.agent("--once")
	if code != 0 {
		t.Fatalf("agent: %d\n%s\n%s", code, out, errs)
	}
	var mine, others, left int
	if err := w.app.QueryRow(ctx, `SELECT count(*) FILTER (WHERE id = $1 AND name IS NULL),
		count(*) FILTER (WHERE id = $2 AND name = 'B Name'), (SELECT count(*) FROM task WHERE author = $1)
		FROM person_card`, person, other).Scan(&mine, &others, &left); err != nil || mine != 1 || others != 1 ||
		left != tasks {
		t.Fatalf("cleared %d, other %d, tasks %d of %d: %v", mine, others, left, tasks, err)
	}
	if len(w.fake.reports) != 1 || w.fake.reports[0]["result"] != "erased" || w.fake.reports[0]["tenant_id"] != nil {
		t.Fatalf("reports: %v", w.fake.reports)
	}
	if strings.Contains(out+errs, person.String()) {
		t.Fatalf("the person's id was printed:\n%s\n%s", out, errs)
	}
}
