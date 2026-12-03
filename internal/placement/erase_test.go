// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// Erasing a person inside an app by the map (ADR 0012 §23, package W11): erasing the person in Matura queues one run
// per organisation they belonged to; the provisioner erases with the registered delete login, by the approved map
// only; the person's rows of each organisation go (or forget them), the same organisation's other people and every
// other organisation are untouched, and what is kept and logged names the person by pseudonym only.

// personRows is a checksum of the rows that name a person in an organisation: their notes, and notebooks they made.
func personRows(t *testing.T, c *pgx.Conn, tid, person uuid.UUID) (string, int) {
	t.Helper()
	var sum string
	var n int
	if err := c.QueryRow(ctx, `SELECT coalesce(md5(string_agg(r, ',' ORDER BY r)), ''), count(*) FROM (
			SELECT nb::text AS r FROM notebook nb WHERE nb.org_id = $1 AND nb.created_by = $2
			UNION ALL SELECT n::text FROM note n JOIN notebook nb ON nb.id = n.notebook_id
				WHERE nb.org_id = $1 AND n.author = $2) x`, tid, person).Scan(&sum, &n); err != nil {
		t.Fatal(err)
	}
	return sum, n
}

// erasable gives the notes app person columns, marks them in its map (notes are deleted, a notebook forgets who
// made it), lets Matura delete, and registers a delete login that may do both.
func (e *dataEnv) erasable() {
	e.t.Helper()
	if _, err := e.appDB.Exec(ctx, `ALTER TABLE note ADD COLUMN author uuid;
		ALTER TABLE notebook ADD COLUMN created_by uuid`); err != nil {
		e.t.Fatal(err)
	}
	e.changeMap(func(m *datamap.Map) {
		m.Delete.By, m.Delete.Batch = datamap.ByMatura, 100
		for i := range m.Tables {
			switch {
			case strings.HasSuffix(m.Tables[i].Name, ".note"):
				m.Tables[i].Person = &datamap.Person{Column: "author", Erase: datamap.EraseDelete}
			case strings.HasSuffix(m.Tables[i].Name, ".notebook"):
				m.Tables[i].Person = &datamap.Person{Column: "created_by", Erase: datamap.EraseClear,
					Clear: []string{"created_by"}}
			}
		}
	})
	e.deleteLogin()
	q := pgx.Identifier{"w7del" + e.sfx}.Sanitize()
	if _, err := e.appDB.Exec(ctx, `GRANT SELECT (author) ON note TO `+q+`;
		GRANT SELECT (created_by), UPDATE (created_by) ON notebook TO `+q); err != nil {
		e.t.Fatal(err)
	}
}

// work puts, for an organisation, two notebooks made by who, each with a note by who and one by other.
func (e *dataEnv) work(tid, who, other uuid.UUID) {
	e.t.Helper()
	for range 2 {
		nb := ids.New()
		if _, err := e.appDB.Exec(ctx, `INSERT INTO notebook (id, org_id, title, created_by) VALUES ($1, $2, 't', $3);
			`, nb, tid, who); err != nil {
			e.t.Fatal(err)
		}
		if _, err := e.appDB.Exec(ctx, `INSERT INTO note (id, notebook_id, body, author) VALUES ($1, $2, 'b', $3),
			($4, $2, 'b', $5)`, ids.New(), nb, who, ids.New(), other); err != nil {
			e.t.Fatal(err)
		}
	}
}

func TestMaturaErasesAPerson(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	a, b, c, d := e.tenant("orga"), e.tenant("orgb"), e.tenant("orgc"), e.tenant("orgd")
	ana, bo := e.person("ana"), e.person("bo")
	for _, tid := range []uuid.UUID{a, b, d} {
		if _, err := e.st.AddMember(ctx, operator, tid, ana, "member"); err != nil {
			t.Fatal(err)
		}
	}
	e.work(a, ana, bo)
	e.work(b, ana, bo)
	e.work(c, ana, bo) // ana never belonged to C: nothing of C is erased
	_, anaA := personRows(t, e.appDB, a, ana)
	boA, _ := personRows(t, e.appDB, a, bo)
	boB, _ := personRows(t, e.appDB, b, bo)
	anaC, _ := personRows(t, e.appDB, c, ana)
	if anaA != 4 {
		t.Fatalf("the seed: %d rows of ana in A", anaA)
	}

	// organisation D is being deleted: its deletion removes everything, the erasure has nothing to do there
	e.deleting(d)

	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	runs, err := e.st.UserDataErasures(ctx, ana)
	if err != nil || len(runs) != 2 {
		t.Fatalf("erase runs: %v %+v", err, runs)
	}
	for _, r := range runs {
		if r.Kind != "erase" || r.State != "queued" || r.Runner != "matura" || r.Person != store.Pseudonym(ana) ||
			(*r.TenantID != a && *r.TenantID != b) {
			t.Fatalf("run: %+v", r)
		}
		if raw, _ := json.Marshal(r); strings.Contains(string(raw), ana.String()) {
			t.Fatalf("the person's id in a run: %s", raw)
		}
	}

	// no approval: nothing erased, held, said once
	for e.round() > 0 {
	}
	if _, n := personRows(t, e.appDB, a, ana); n != 4 {
		t.Fatalf("erased by a map nobody approved: %d left", n)
	}
	held, _, err := e.st.ListDataRuns(ctx, operator, store.DataRunQuery{Kind: "erase", Held: true}, store.Page{Limit: 10})
	if err != nil || len(held) != 2 || held[0].Result == nil || *held[0].Result != "failed" {
		t.Fatalf("held: %v %+v", err, held)
	}
	if e.audits(a, "app.person_erasure_held") != 1 {
		t.Fatal("the hold was not said once")
	}

	// approved: erased in A and B
	e.approve()
	if _, err := e.su.Exec(ctx, `UPDATE data_run SET next_attempt_at = now() WHERE kind = 'erase'`); err != nil {
		t.Fatal(err)
	}
	for e.round() > 0 {
	}
	for _, tid := range []uuid.UUID{a, b} {
		if _, n := personRows(t, e.appDB, tid, ana); n != 0 {
			t.Fatalf("%d rows of the erased person left in %s", n, tid)
		}
	}
	var forgot int
	if err := e.appDB.QueryRow(ctx, `SELECT count(*) FROM notebook WHERE org_id = ANY ($1) AND created_by IS NULL`,
		[]uuid.UUID{a, b}).Scan(&forgot); err != nil || forgot != 4 {
		t.Fatalf("notebooks that forgot who made them: %d %v", forgot, err)
	}
	if s, _ := personRows(t, e.appDB, a, bo); s != boA {
		t.Fatal("another person's rows of A changed")
	}
	if s, _ := personRows(t, e.appDB, b, bo); s != boB {
		t.Fatal("another person's rows of B changed")
	}
	if s, _ := personRows(t, e.appDB, c, ana); s != anaC {
		t.Fatal("rows of an organisation the person never belonged to changed")
	}
	runs, _ = e.st.UserDataErasures(ctx, ana)
	for _, r := range runs {
		if r.State != "succeeded" || r.Result == nil || *r.Result != "erased" || !r.Final || r.Deleted != 4 {
			t.Fatalf("finished run: %+v", r)
		}
		var rep datamap.Report
		if err := json.Unmarshal(r.Report, &rep); err != nil || rep.Kind != datamap.KindErase || rep.Totals.Deleted != 2 ||
			rep.Totals.Cleared != 2 || rep.Runner.LoginID == "" {
			t.Fatalf("report: %v %s", err, r.Report)
		}
	}
	var data []byte
	if err := e.su.QueryRow(ctx, `SELECT data FROM audit_event WHERE tenant_id = $1 AND action = 'app.person_erased'`, a).
		Scan(&data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), store.Pseudonym(ana)) || strings.Contains(string(data), ana.String()) {
		t.Fatalf("audit entry: %s", data)
	}
	if e.round() != 0 {
		t.Fatal("work after the erasure")
	}
}

// A held erasure ends with an operator's word and a reason, audited in both logs; one that ended cannot be vouched.
func TestVouchForAHeldErasure(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.erasable()
	a := e.tenant("orga")
	ana := e.person("ana")
	if _, err := e.st.AddMember(ctx, operator, a, ana, "member"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DeleteUser(ctx, operator, ana); err != nil {
		t.Fatal(err)
	}
	e.round() // no approval: held
	runs, _ := e.st.UserDataErasures(ctx, ana)
	if len(runs) != 1 || runs[0].State != "queued" {
		t.Fatalf("runs: %+v", runs)
	}
	if _, err := e.st.VouchErasure(ctx, operator, runs[0].ID, "short"); err == nil {
		t.Fatal("a vouch without a reason")
	}
	out, err := e.st.VouchErasure(ctx, operator, runs[0].ID, "the app's database was restored without this person")
	if err != nil || out.State != "succeeded" || out.Result == nil || *out.Result != "vouched" || !out.Final {
		t.Fatalf("vouch: %v %+v", err, out)
	}
	var installation int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id IS NULL
		AND action = 'app.person_erasure_vouched'`).Scan(&installation); err != nil {
		t.Fatal(err)
	}
	if e.audits(a, "app.person_erasure_vouched") != 1 || installation != 1 {
		t.Fatal("the word was not audited in both logs")
	}
	if _, err := e.st.VouchErasure(ctx, operator, runs[0].ID, "the app's database was restored again"); err == nil {
		t.Fatal("an ended erasure vouched again")
	}
	for e.round() > 0 {
	}
}

// person makes a person of Matura.
func (e *dataEnv) person(name string) uuid.UUID {
	e.t.Helper()
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: name + "@" + e.sfx + ".test",
		EmailVerified: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return u.ID
}
