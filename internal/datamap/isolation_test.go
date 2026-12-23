// SPDX-License-Identifier: Apache-2.0

package datamap

// The isolation check against a real Postgres (ADR 0012 §8, package V4): an AgentCanvas-like schema where the
// separation is right and must pass, and a variant for each way it can be wrong, each of which must be caught.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// isoCase is a database made like AgentCanvas's, with a runtime role and a check login, to be changed by a test.
type isoCase struct {
	d       *testDB
	check   string // the check login
	runtime string // the app's runtime role, which the map names
	m       Map
}

func newIsoCase(t *testing.T) *isoCase {
	t.Helper()
	d, _, check := setupAgent(t)
	runtime := d.role(t, "GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ROLE")
	text := strings.Replace(agentMap, `"protection": "rls",`, `"protection": "rls", "runtime_role": "`+runtime+`",`, 1)
	return &isoCase{d: d, check: check, runtime: runtime, m: mapOf(t, text)}
}

// run is the isolation check as the check login, over organisations A and B.
func (c *isoCase) run(t *testing.T, sample ...uuid.UUID) Report {
	t.Helper()
	if sample == nil {
		sample = []uuid.UUID{orgA, orgB}
	}
	return c.runAs(t, c.m, c.check, sample)
}

func (c *isoCase) runAs(t *testing.T, m Map, role string, sample []uuid.UUID) Report {
	t.Helper()
	conn := c.d.connect(t, role, "pw")
	if role == "" {
		conn = c.d.connect(t, "", "")
	}
	p := compile(t, conn, m, LoginCheck)
	rep, err := p.Isolation(context.Background(), conn, sample, Options{Runner: "matura"})
	if err != nil {
		t.Fatalf("isolation: %v\n%s", err, jsonText(rep))
	}
	if rep.Kind != KindIsolation || rep.Isolation == nil {
		t.Fatalf("not an isolation report: %s", jsonText(rep))
	}
	return rep
}

// finding returns the findings of a code.
func isoFindings(r Report, code string) []IsolationFinding {
	var out []IsolationFinding
	for _, f := range r.Isolation.Findings {
		if f.Code == code {
			out = append(out, f)
		}
	}
	return out
}

func isoCheck(t *testing.T, r Report, code string) string {
	t.Helper()
	for _, c := range r.Isolation.Checks {
		if c.Code == code {
			return c.Result
		}
	}
	t.Fatalf("no result for code %s", code)
	return ""
}

// want says the run found this code with this result, on this table when one is named.
func wantFinding(t *testing.T, r Report, code, table string, sev Severity) {
	t.Helper()
	for _, f := range isoFindings(r, code) {
		if (table == "" || f.Table == table || f.Table == "public."+table) && f.Severity == sev {
			return
		}
	}
	t.Fatalf("no %s finding %s on %q:\n%s", sev, code, table, jsonText(r.Isolation))
}

func TestIsolationPassesWhereSeparationIsRight(t *testing.T) {
	c := newIsoCase(t)
	r := c.run(t)
	if r.Result != ResultPassed {
		t.Fatalf("result %s, want passed:\n%s", r.Result, jsonText(r.Isolation))
	}
	iso := r.Isolation
	if !iso.Proven || !iso.OpenChecked || iso.Sampled != 2 || iso.RLSTables != 5 || iso.AppTables != 3 {
		t.Fatalf("unexpected summary: %s", jsonText(iso))
	}
	for _, f := range iso.Findings {
		if f.Severity == SeverityFails || f.Severity == SeverityUnproven {
			t.Errorf("a passing run holds %s", jsonText(f))
		}
	}
	for _, code := range []string{IsoRLSOff, IsoRLSNotForced, IsoNoPolicy, IsoRuntimeSuperuser, IsoRuntimeBypassRLS,
		IsoRuntimeOwner, IsoRLSLeak, IsoRLSOpen, IsoUnmappedTable, IsoUnmappedTenantCol, IsoMapMismatch} {
		if got := isoCheck(t, r, code); got != CheckPass {
			t.Errorf("%s: %s, want pass", code, got)
		}
	}
	// each protected table was shown to hide the other organisation's rows, the app's own were not looked at
	state := map[string]string{}
	for _, tb := range iso.Tables {
		state[strings.TrimPrefix(tb.Table, "public.")] = tb.Function
	}
	for _, n := range []string{"project", "workflow", "thread", "run", "audit_log"} {
		if state[n] != FunctionShown {
			t.Errorf("%s: %s, want shown", n, state[n])
		}
	}
	for _, n := range []string{"checkpoints", "store", "store_vectors"} {
		if state[n] != FunctionApp {
			t.Errorf("%s: %s, want app", n, state[n])
		}
	}
	// what the login could not see is said, not counted as zero
	if len(iso.NotCounted) != 5 {
		t.Errorf("not counted: %v", iso.NotCounted)
	}
	// the organisation-free rows of the app's own tables are found where the login can see them
	wantFinding(t, r, IsoCheckSkipped, "checkpoints", SeverityNoted) // its parent is hidden by row-level security
	wantFinding(t, r, IsoOrphanRows, "store", SeverityNoted)
	wantFinding(t, r, IsoNullableTenant, "audit_log", SeverityNoted)
	// no content, no personal data, no organisation id in what is stored
	b, _ := json.Marshal(r)
	for _, s := range []string{"secret body", "example.test", orgA.String(), orgB.String(), "org ORG"} {
		if strings.Contains(string(b), s) {
			t.Errorf("the report holds %q", s)
		}
	}
	// and the connection's session was left as it was
	conn := c.d.connect(t, c.check, "pw")
	if _, err := compile(t, conn, c.m, LoginCheck).Isolation(context.Background(), conn, []uuid.UUID{orgA, orgB},
		Options{Runner: "matura"}); err != nil {
		t.Fatal(err)
	}
	var v *string
	if err := conn.QueryRow(context.Background(), `SELECT nullif(current_setting('matura.tenant_id', true), '')`).
		Scan(&v); err != nil || v != nil {
		t.Fatalf("a setting was left on the connection: %v %v", v, err)
	}
	if conn.PgConn().TxStatus() != 'I' {
		t.Fatalf("the connection is still in a transaction")
	}
}

func TestIsolationCatchesLeaks(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, c *isoCase)
		code   string
		table  string
		sev    Severity
	}{
		{"a table the map lacks, with an organisation column", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `CREATE TABLE invoice (id uuid PRIMARY KEY, org_id text NOT NULL, total int)`)
		}, IsoUnmappedTenantCol, "invoice", SeverityFails},
		{"a table the map lacks, without one", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `CREATE TABLE scratch (id uuid PRIMARY KEY, note text)`)
		}, IsoUnmappedTable, "scratch", SeverityFails},
		{"row-level security not forced", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `ALTER TABLE thread NO FORCE ROW LEVEL SECURITY`)
		}, IsoRLSNotForced, "thread", SeverityFails},
		{"row-level security off", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `ALTER TABLE run DISABLE ROW LEVEL SECURITY`)
		}, IsoRLSOff, "run", SeverityFails},
		{"a table with the security on and no policy", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `DROP POLICY tenant ON audit_log`)
		}, IsoNoPolicy, "audit_log", SeverityFails},
		{"a runtime role that owns a table", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `ALTER TABLE project OWNER TO `+c.runtime)
		}, IsoRuntimeOwner, "project", SeverityFails},
		{"a runtime role that belongs to the role that owns a table", func(t *testing.T, c *isoCase) {
			boss := c.d.role(t, "")
			c.d.exec(t, `ALTER TABLE project OWNER TO `+boss+`; GRANT `+boss+` TO `+c.runtime)
		}, IsoRuntimeOwner, "project", SeverityFails},
		{"a runtime role with BYPASSRLS", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `ALTER ROLE `+c.runtime+` BYPASSRLS`)
		}, IsoRuntimeBypassRLS, "", SeverityFails},
		{"a runtime role that is a member of one with BYPASSRLS", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `CREATE ROLE dm_bypass_`+strings.TrimPrefix(c.runtime, "dm_role_")+` BYPASSRLS; GRANT dm_bypass_`+
				strings.TrimPrefix(c.runtime, "dm_role_")+` TO `+c.runtime)
			t.Cleanup(func() {
				conn, err := pgx.Connect(context.Background(), c.d.admin)
				if err == nil {
					_, _ = conn.Exec(context.Background(), `DROP ROLE IF EXISTS dm_bypass_`+strings.TrimPrefix(c.runtime, "dm_role_"))
					conn.Close(context.Background())
				}
			})
		}, IsoRuntimeBypassRLS, "", SeverityFails},
		{"a runtime role that is a superuser", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `ALTER ROLE `+c.runtime+` SUPERUSER`)
		}, IsoRuntimeSuperuser, "", SeverityFails},
		{"a runtime role the server does not have", func(t *testing.T, c *isoCase) {
			text := strings.Replace(agentMap, `"protection": "rls",`, `"protection": "rls", "runtime_role": "nobody_here",`, 1)
			c.m = mapOf(t, text)
		}, IsoRuntimeMissing, "", SeverityFails},
		{"a policy that ignores the setting", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `DROP POLICY tenant ON project; CREATE POLICY tenant ON project USING (true)`)
		}, IsoRLSLeak, "project", SeverityFails},
		{"a policy that ignores the setting, seen with none set", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `DROP POLICY tenant ON project; CREATE POLICY tenant ON project USING (true)`)
		}, IsoRLSOpen, "project", SeverityFails},
		{"a child whose policy ignores its parent", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `DROP POLICY tenant ON workflow; CREATE POLICY tenant ON workflow USING (true)`)
		}, IsoRLSLeak, "workflow", SeverityFails},
		{"a policy that shows rows with no organisation to everyone", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `DROP POLICY tenant ON audit_log; CREATE POLICY tenant ON audit_log USING
				(org_id IS NULL OR org_id = current_setting('matura.tenant_id', true))`)
		}, IsoRLSNullVisible, "audit_log", SeverityNoted},
		{"an unmapped table that holds rows of both", func(t *testing.T, c *isoCase) {
			c.d.exec(t, `CREATE TABLE tenant_notes (id serial PRIMARY KEY, tenant_id text NOT NULL, body text)`)
		}, IsoUnmappedTenantCol, "tenant_notes", SeverityFails},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newIsoCase(t)
			tc.change(t, c)
			r := c.run(t)
			wantFinding(t, r, tc.code, tc.table, tc.sev)
			if tc.sev == SeverityFails && r.Result != ResultFindings {
				t.Fatalf("result %s, want findings", r.Result)
			}
			if tc.sev == SeverityNoted && r.Result == ResultFailed {
				t.Fatalf("result %s", r.Result)
			}
			if got := isoCheck(t, r, tc.code); got == CheckPass || got == CheckSkipped {
				t.Fatalf("the check for %s says %s", tc.code, got)
			}
		})
	}
}

func TestMapNamesATableThatIsNotThere(t *testing.T) {
	c := newIsoCase(t)
	text := strings.Replace(agentMap, `"tables": [`, `"tables": [{"name": "ghost", "column": "org_id"},`, 1)
	c.m = mapOf(t, text)
	conn := c.d.connect(t, c.check, "pw")
	p := compile(t, conn, c.m, LoginCheck)
	r, err := p.Isolation(context.Background(), conn, []uuid.UUID{orgA, orgB}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	wantFinding(t, r, IsoMapMismatch, "public.ghost", SeverityFails)
	if r.Result != ResultFindings {
		t.Fatalf("result %s", r.Result)
	}
	// the tables that did compile were still looked at; the run as a whole is not shown
	if r.Isolation.ShownTables != 5 || r.Isolation.Proven {
		t.Fatalf("the others were not checked: %s", jsonText(r.Isolation))
	}
}

func TestIsolationUnprovenWhenNothingCanBeShown(t *testing.T) {
	t.Run("one organisation only", func(t *testing.T) {
		c := newIsoCase(t)
		r := c.run(t, orgA)
		if r.Result != ResultUnproven || r.Isolation.Proven {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
		wantFinding(t, r, IsoRLSUntested, "project", SeverityUnproven)
	})
	t.Run("no organisation", func(t *testing.T) {
		c := newIsoCase(t)
		r := c.runAs(t, c.m, c.check, []uuid.UUID{})
		if r.Result != ResultUnproven {
			t.Fatalf("result %s", r.Result)
		}
	})
	t.Run("organisations that hold nothing", func(t *testing.T) {
		c := newIsoCase(t)
		r := c.run(t, uuid.New(), uuid.New())
		if r.Result != ResultUnproven {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
	})
	t.Run("the runtime role is not named", func(t *testing.T) {
		c := newIsoCase(t)
		c.m = mapOf(t, agentMap)
		r := c.run(t)
		if r.Result != ResultUnproven {
			t.Fatalf("result %s", r.Result)
		}
		wantFinding(t, r, IsoRuntimeUnnamed, "", SeverityUnproven)
	})
	t.Run("a check login that bypasses row-level security", func(t *testing.T) {
		c := newIsoCase(t)
		// the superuser as the check login: what it sees says nothing about the policies, and it must not pass
		r := c.runAs(t, c.m, "", []uuid.UUID{orgA, orgB})
		if r.Result == ResultPassed || r.Isolation.Proven {
			t.Fatalf("result %s, shown %v", r.Result, r.Isolation.Proven)
		}
		wantFinding(t, r, IsoRLSUntested, "project", SeverityUnproven)
	})
}

func TestIsolationWithNoTableProtectedByTheDatabase(t *testing.T) {
	c := newIsoCase(t)
	text := strings.ReplaceAll(strings.Replace(agentMap, `"protection": "rls",`, `"protection": "app",`, 1), `"protection": "app",
     "reason"`, `"reason"`)
	c.m = mapOf(t, text)
	r := c.run(t)
	if r.Isolation.RLSTables != 0 || r.Isolation.AppTables != 8 {
		t.Fatalf("%s", jsonText(r.Isolation))
	}
	// the structure still passes, and the checks that only the database's protection needs are skipped
	if r.Result != ResultPassed {
		t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
	}
	for _, code := range []string{IsoRLSLeak, IsoRLSOpen, IsoRuntimeOwner} {
		if got := isoCheck(t, r, code); got != CheckSkipped {
			t.Errorf("%s: %s, want skipped", code, got)
		}
	}
}

// qualityDB is a database without row-level security whose rows can be looked at whole: the counts of null
// organisations, unknown organisations, children under another organisation's parent, and rows without a parent.
func TestIsolationQualityCounts(t *testing.T) {
	d := newTestDB(t)
	d.exec(t, `
CREATE TABLE acct (id uuid PRIMARY KEY, org_id uuid, name text);
CREATE INDEX ON acct (org_id);
CREATE TABLE entry (id uuid PRIMARY KEY, org_id uuid NOT NULL, acct_id uuid NOT NULL REFERENCES acct(id), amount int);
CREATE INDEX ON entry (org_id);
CREATE TABLE note (id uuid PRIMARY KEY, acct_id uuid, body text);
CREATE INDEX ON note (acct_id);
CREATE TABLE memo (prefix text NOT NULL, key text NOT NULL, PRIMARY KEY (prefix, key));
`)
	contract, err := os.ReadFile("../../docs/contract/sql/postgres.sql")
	if err != nil {
		t.Fatal(err)
	}
	d.exec(t, string(contract))
	a1, a2, aNull := uuid.New(), uuid.New(), uuid.New()
	d.exec(t, strings.NewReplacer("A_ID", orgA.String(), "B_ID", orgB.String(), "ACCT1", a1.String(),
		"ACCT2", a2.String(), "ACCTN", aNull.String(), "GONE", uuid.NewString()).Replace(`
INSERT INTO matura_tenant VALUES ('A_ID', 'a', 'A', 'company', 'active', NULL, 'shared', 1, now()),
	('B_ID', 'b', 'B', 'company', 'active', NULL, 'shared', 1, now());
INSERT INTO acct VALUES ('ACCT1', 'A_ID', 'x'), ('ACCT2', 'B_ID', 'y'), ('ACCTN', NULL, 'z'), (gen_random_uuid(), 'GONE', 'w');
INSERT INTO entry VALUES (gen_random_uuid(), 'A_ID', 'ACCT1', 1), (gen_random_uuid(), 'A_ID', 'ACCT2', 2),
	(gen_random_uuid(), 'B_ID', 'ACCT2', 3);
INSERT INTO note VALUES (gen_random_uuid(), 'ACCT1', 'n'), (gen_random_uuid(), gen_random_uuid(), 'lost');
INSERT INTO memo VALUES ('org:A_ID', 'k'), ('org:A_ID.a', 'k'), ('elsewhere', 'k');
`))
	m := mapOf(t, `{"protection": "app", "tables": [
		{"name": "acct", "column": "org_id"},
		{"name": "entry", "column": "org_id"},
		{"name": "note", "column": "acct_id", "parent": "acct", "link": "soft"},
		{"name": "memo", "column": "prefix", "starts_with": {"before": "org:", "separator": "."}}]}`)
	owner := compile(t, d.super, m, LoginOwner)
	grants, err := owner.Grants(PurposeCheck, "ROLE")
	if err != nil {
		t.Fatal(err)
	}
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(grants, `"ROLE"`, role))
	conn := d.connect(t, role, "pw")
	r, err := compile(t, conn, m, LoginCheck).Isolation(context.Background(), conn, []uuid.UUID{orgA, orgB}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	count := func(code, table string) int64 {
		for _, f := range isoFindings(r, code) {
			if f.Table == "public."+table {
				return f.Count
			}
		}
		return 0
	}
	// entry is the only child with a foreign key to another table that names its own organisation: one row
	// (organisation A's entry under B's account); the entry's account is read by the grants' link columns
	for code, want := range map[string]map[string]int64{
		IsoNullTenant:        {"acct": 1},
		IsoUnknownTenant:     {"acct": 1},
		IsoCrossTenantParent: {"entry": 1},
		IsoOrphanRows:        {"note": 1, "memo": 1},
	} {
		for table, n := range want {
			if got := count(code, table); got != n {
				t.Errorf("%s on %s: %d, want %d\n%s", code, table, got, n, jsonText(r.Isolation))
			}
		}
	}
	if r.Result != ResultFindings { // the child under another organisation's parent
		t.Fatalf("result %s", r.Result)
	}
	if !strings.Contains(jsonText(r), `"cross-tenant-parent"`) {
		t.Fatal("no cross-tenant finding")
	}
	// the count does not tell which row
	if strings.Contains(jsonText(r), a1.String()) || strings.Contains(jsonText(r), "lost") {
		t.Fatalf("a row's content is in the report")
	}
}

// TestIsolationNeverWrites runs the check with a login that may write, and shows that no statement it makes
// changes anything: the transactions are read-only.
func TestIsolationNeverWrites(t *testing.T) {
	c := newIsoCase(t)
	conn := c.d.connect(t, "", "")
	before := rowTotal(t, conn)
	p := compile(t, conn, c.m, LoginCheck)
	if _, err := p.Isolation(context.Background(), conn, []uuid.UUID{orgA, orgB}, Options{}); err != nil {
		t.Fatal(err)
	}
	if rowTotal(t, conn) != before {
		t.Fatal("the check changed rows")
	}
	var n int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE state = 'idle in transaction'
		AND pid = pg_backend_pid()`).Scan(&n); err != nil || n != 0 {
		t.Fatal("a transaction was left open")
	}
}

func rowTotal(t *testing.T, c *pgx.Conn) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM project) + (SELECT count(*) FROM audit_log) +
		(SELECT count(*) FROM store) + (SELECT count(*) FROM checkpoints)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIsolationRefusesTheSimpleProtocol(t *testing.T) {
	c := newIsoCase(t)
	conn := c.d.connect(t, c.check, "pw")
	p := compile(t, conn, c.m, LoginCheck)
	cfg := conn.Config().Copy()
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	simple, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer simple.Close(context.Background())
	r, err := p.Isolation(context.Background(), simple, []uuid.UUID{orgA}, Options{})
	if err == nil || r.Result != ResultFailed {
		t.Fatalf("the simple protocol was accepted: %v %s", err, r.Result)
	}
}

// Review H2: one table shown is not the service shown. When only some of the tables the database is to protect hold
// rows of two organisations, the run is unproven and says which tables were not shown; it never passes.
func TestIsolationNeedsEveryProtectedTableShown(t *testing.T) {
	c := newIsoCase(t)
	// B's runs go: run is now a table where only one organisation holds rows
	c.d.exec(t, `DELETE FROM run WHERE thread_id IN (SELECT th.id FROM thread th JOIN workflow w ON w.id = th.workflow_id
	JOIN project p ON p.id = w.project_id WHERE p.org_id = '`+orgB.String()+`')`)
	r := c.run(t)
	if r.Result != ResultUnproven || r.Isolation.Proven || r.Isolation.ShownTables != 4 {
		t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
	}
	wantFinding(t, r, IsoRLSUntested, "run", SeverityUnproven)
	if got := isoCheck(t, r, IsoRLSUntested); got != CheckUnproven {
		t.Fatalf("rls-untested: %s", got)
	}
}

// Review H3: the check shows what the check login sees; the app's own login must see no more. A policy that lets the
// runtime role read every row, scoped TO that role, fails the run although everything the check login sees is right;
// a restrictive policy that holds only the check login, or a condition that looks at the role, makes it unproven.
func TestIsolationComparesTheRuntimeRolesPolicies(t *testing.T) {
	t.Run("a permissive policy for the runtime role only", func(t *testing.T) {
		c := newIsoCase(t)
		c.d.exec(t, `CREATE POLICY app_all ON project TO "`+c.runtime+`" USING (true)`)
		r := c.run(t)
		if r.Result != ResultFindings {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
		wantFinding(t, r, IsoRolePolicies, "project", SeverityFails)
	})
	t.Run("the strict policy for the check login only, an old open one for the app", func(t *testing.T) {
		c := newIsoCase(t)
		c.d.exec(t, `DROP POLICY tenant ON audit_log;
CREATE POLICY strict ON audit_log TO "`+c.check+`" USING (org_id = current_setting('matura.tenant_id', true));
CREATE POLICY open ON audit_log TO "`+c.runtime+`" USING (true)`)
		r := c.run(t)
		if r.Result != ResultFindings {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
		wantFinding(t, r, IsoRolePolicies, "audit_log", SeverityFails)
	})
	t.Run("a restrictive policy that holds the check login only", func(t *testing.T) {
		c := newIsoCase(t)
		c.d.exec(t, `CREATE POLICY narrow ON project AS RESTRICTIVE TO "`+c.check+`" USING (true)`)
		r := c.run(t)
		if r.Result != ResultUnproven {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
		wantFinding(t, r, IsoRoleUnproven, "project", SeverityUnproven)
	})
	t.Run("a condition that looks at the role", func(t *testing.T) {
		c := newIsoCase(t)
		c.d.exec(t, `DROP POLICY tenant ON audit_log;
CREATE POLICY tenant ON audit_log USING (org_id = current_setting('matura.tenant_id', true) OR current_user = 'nobody')`)
		r := c.run(t)
		if r.Result != ResultUnproven {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
		wantFinding(t, r, IsoRoleUnproven, "audit_log", SeverityUnproven)
	})
	t.Run("policies for PUBLIC apply to both", func(t *testing.T) {
		c := newIsoCase(t)
		if r := c.run(t); r.Result != ResultPassed || len(isoFindings(r, IsoRolePolicies)) != 0 {
			t.Fatalf("result %s:\n%s", r.Result, jsonText(r.Isolation))
		}
	})
}

// Review M6: the quality counts stop at the cap, and a check whose time budget ends says so per table and is
// unproven, not failed, so that a large database is not scanned again every hour.
func TestIsolationBudget(t *testing.T) {
	c := newIsoCase(t)
	conn := c.d.connect(t, c.check, "pw")
	p := compile(t, conn, c.m, LoginCheck)
	rep, err := p.Isolation(context.Background(), conn, []uuid.UUID{orgA, orgB}, Options{Budget: time.Nanosecond})
	if err != nil {
		t.Fatalf("isolation: %v", err)
	}
	if rep.Result != ResultUnproven || len(isoFindings(rep, IsoBudget)) == 0 {
		t.Fatalf("result %s:\n%s", rep.Result, jsonText(rep.Isolation))
	}
	for _, st := range []stmt{isoNullStmt(link{schema: "s", table: "t", column: "c"}),
		isoUnknownStmt(link{schema: "s", table: "t", column: "c"}, "s"),
		isoOrphanSoftStmt(link{schema: "s", table: "t", column: "c", parentColumn: "id"}, link{schema: "s", table: "p"}),
		isoOrphanPrefixStmt(link{schema: "s", table: "t", column: "c"}),
		isoCrossStmt(link{schema: "s", table: "t", column: "c"}, "f", link{schema: "s", table: "p", column: "c"}, "id")} {
		if !strings.Contains(st.SQL, "LIMIT 1000") {
			t.Errorf("a quality count without the cap: %s", st.SQL)
		}
	}
}
