// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// rlsMap is agentMap with LangGraph's store tables protected by the database too, so that the prefix form is printed.
func rlsMap(t *testing.T) Map {
	t.Helper()
	m := mapOf(t, agentMap)
	for i := range m.Tables {
		switch m.Tables[i].Name {
		case "public.store", "public.store_vectors":
			m.Tables[i].Protection, m.Tables[i].Reason = ProtectionRLS, ""
		}
	}
	return m
}

// TestRLSStatementsProtectTheTables applies the printed statements to a database that has none (the app's own policies
// removed), twice, and shows that a session sees only its organisation's rows, that a session with no organisation
// sees nothing, that a write under another organisation is refused, and that the isolation check goes from findings
// to passed.
func TestRLSStatementsProtectTheTables(t *testing.T) {
	d, _, check := setupAgent(t)
	ctx := context.Background()
	runtime := d.role(t, "GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ROLE")
	m := rlsMap(t)
	m.RuntimeRole = runtime
	// the database as an app with no row-level security would have it
	d.exec(t, `
DROP POLICY tenant ON project; DROP POLICY tenant ON workflow; DROP POLICY tenant ON thread; DROP POLICY tenant ON run;
DROP POLICY tenant ON audit_log;
ALTER TABLE project NO FORCE ROW LEVEL SECURITY; ALTER TABLE project DISABLE ROW LEVEL SECURITY;
ALTER TABLE workflow NO FORCE ROW LEVEL SECURITY; ALTER TABLE workflow DISABLE ROW LEVEL SECURITY;
ALTER TABLE thread NO FORCE ROW LEVEL SECURITY; ALTER TABLE thread DISABLE ROW LEVEL SECURITY;
ALTER TABLE run NO FORCE ROW LEVEL SECURITY; ALTER TABLE run DISABLE ROW LEVEL SECURITY;
ALTER TABLE audit_log NO FORCE ROW LEVEL SECURITY; ALTER TABLE audit_log DISABLE ROW LEVEL SECURITY;`)

	iso := func() Report {
		conn := d.connect(t, check, "pw")
		rep, err := compile(t, conn, m, LoginCheck).Isolation(ctx, conn, []uuid.UUID{orgA, orgB}, Options{Runner: "matura"})
		if err != nil {
			t.Fatalf("isolation: %v", err)
		}
		return rep
	}
	before := iso()
	if before.Result != ResultFindings {
		t.Fatalf("before: result %s, want findings:\n%s", before.Result, jsonText(before.Isolation))
	}
	wantFinding(t, before, IsoRLSOff, "project", SeverityFails)

	text, err := RLS(m)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := RLS(rlsMap(t)) // without the random role's name
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "rls-statements.golden", plain)
	d.exec(t, text)
	d.exec(t, text) // again: the same result

	after := iso()
	if after.Result != ResultPassed {
		t.Fatalf("after: result %s, want passed:\n%s", after.Result, jsonText(after.Isolation))
	}
	var forced, policies int
	if err := d.super.QueryRow(ctx, `SELECT count(*) FILTER (WHERE c.relforcerowsecurity),
		(SELECT count(*) FROM pg_policy p WHERE p.polname = $1) FROM pg_class c WHERE c.relname = ANY($2)`,
		rlsPolicyName, []string{"project", "workflow", "thread", "run", "audit_log", "store", "store_vectors"}).
		Scan(&forced, &policies); err != nil {
		t.Fatal(err)
	}
	if forced != 7 || policies != 7 {
		t.Fatalf("forced %d and policies %d, want 7 and 7 (a second run must not add policies)", forced, policies)
	}

	// what the app's own login sees, per organisation
	rt := d.connect(t, runtime, "pw")
	seen := func(setting *string) map[string]int64 {
		tx, err := rt.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck // read only
		if setting != nil {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, *setting); err != nil {
				t.Fatal(err)
			}
		}
		out := map[string]int64{}
		for _, tb := range []string{"project", "workflow", "thread", "run", "audit_log", "store", "store_vectors"} {
			var n int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+tb).Scan(&n); err != nil {
				t.Fatalf("%s: %v", tb, err)
			}
			out[tb] = n
		}
		return out
	}
	a, b := orgA.String(), orgB.String()
	gotA := seen(&a)
	for tb, n := range map[string]int64{"project": 2, "workflow": 4, "thread": 8, "run": 8, "audit_log": 5, "store": 3,
		"store_vectors": 2} {
		if gotA[tb] != n {
			t.Errorf("organisation A sees %d rows of %s, want %d", gotA[tb], tb, n)
		}
	}
	if gotB := seen(&b); gotB["project"] != 3 || gotB["workflow"] != 6 || gotB["audit_log"] != 5 {
		t.Errorf("organisation B sees %v", gotB)
	}
	empty, other := "", "6b1f0e1a-0000-4000-8000-0000000000ff"
	for name, s := range map[string]*string{"no setting": nil, "empty setting": &empty, "another id": &other} {
		for tb, n := range seen(s) {
			if n != 0 {
				t.Errorf("%s: a session sees %d rows of %s, want 0", name, n, tb)
			}
		}
	}

	// a write under another organisation is refused, in a table with the column and in one reached by a parent
	tx, err := rt.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // the test ends here
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, a); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO project VALUES (gen_random_uuid(), '" + b + "', 'x')",
		"INSERT INTO audit_log (org_id, action) VALUES ('" + b + "', 'x')",
		"INSERT INTO store VALUES ('org:" + b + ".z', 'k', '{}')",
	} {
		if _, err := tx.Exec(ctx, "SAVEPOINT s"); err != nil {
			t.Fatal(err)
		}
		_, err := tx.Exec(ctx, q)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "42501" {
			t.Errorf("%s: %v, want a row-level security refusal (42501)", q, err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT s"); err != nil {
			t.Fatal(err)
		}
	}
	if tag, err := tx.Exec(ctx, "INSERT INTO project VALUES (gen_random_uuid(), '"+a+"', 'ok')"); err != nil ||
		tag.RowsAffected() != 1 {
		t.Errorf("a write under its own organisation: %v", err)
	}
}

func TestRLSRefusals(t *testing.T) {
	m := mapOf(t, agentMap)
	m.Session = nil
	if _, err := RLS(m); err == nil || !strings.Contains(err.Error(), "session") {
		t.Errorf("a map without the organisation's setting: %v", err)
	}
	m = mapOf(t, strings.Replace(agentMap, `"protection": "rls",`, `"protection": "app",`, 1))
	if _, err := RLS(m); err == nil || !strings.Contains(err.Error(), "nothing to print") {
		t.Errorf("a map with no protected table: %v", err)
	}
}
