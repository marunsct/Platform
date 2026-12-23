// SPDX-License-Identifier: Apache-2.0

package datamap

// Tests against a real Postgres. Set MATURA_TEST_DATABASE_URL to a superuser connection (scripts/test-postgres.sh);
// without it they are skipped. Each test makes a database and roles of its own and removes them.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type testDB struct {
	admin string // superuser URL of the server
	name  string
	super *pgx.Conn // superuser, connected to the test database
}

func randomName(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func newTestDB(t *testing.T) *testDB {
	t.Helper()
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set; run: eval \"$(scripts/test-postgres.sh)\"")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the test server: %v", err)
	}
	defer c.Close(ctx)
	d := &testDB{admin: admin, name: randomName("datamap_")}
	if _, err := c.Exec(ctx, "CREATE DATABASE "+d.name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+d.name+" WITH (FORCE)")
	})
	d.super = d.connect(t, "", "")
	return d
}

// url is a connection to the test database as a role (the superuser when role is empty).
func (d *testDB) url(role, password string) string {
	u, err := url.Parse(d.admin)
	if err != nil {
		panic(err)
	}
	if role != "" {
		u.User = url.UserPassword(role, password)
	}
	u.Path = "/" + d.name
	return u.String()
}

func (d *testDB) connect(t *testing.T, role, password string) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(context.Background(), d.url(role, password))
	if err != nil {
		t.Fatalf("connect as %q: %v", role, err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

// exec runs SQL text as the superuser (several statements at once: no parameters, so the simple protocol).
func (d *testDB) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := d.super.Exec(context.Background(), sql); err != nil {
		t.Fatalf("exec: %v\n%s", err, sql)
	}
}

// role makes a login role that exists for the test only, and returns its name; setup is SQL run after it exists,
// with ROLE standing for its quoted name.
func (d *testDB) role(t *testing.T, setup string) string {
	t.Helper()
	name := randomName("dm_role_")
	d.exec(t, "CREATE ROLE "+name+" LOGIN PASSWORD 'pw' NOSUPERUSER NOBYPASSRLS NOINHERIT")
	t.Cleanup(func() {
		ctx := context.Background()
		if c, err := pgx.Connect(ctx, d.url("", "")); err == nil {
			_, _ = c.Exec(ctx, "DROP OWNED BY "+name)
			c.Close(ctx)
		}
		if c, err := pgx.Connect(ctx, d.admin); err == nil {
			_, _ = c.Exec(ctx, "DROP ROLE IF EXISTS "+name)
			c.Close(ctx)
		}
	})
	if setup != "" {
		d.exec(t, strings.ReplaceAll(setup, "ROLE", name))
	}
	return name
}

// grantRole runs the statements Plan.Grants or Grants printed, for a role that already exists.
func (d *testDB) grantRole(t *testing.T, grants string) {
	t.Helper()
	var keep []string
	for _, l := range strings.Split(grants, "\n") {
		if strings.HasPrefix(l, "CREATE ROLE") || strings.HasPrefix(l, "--") || l == "" {
			continue
		}
		keep = append(keep, l)
	}
	d.exec(t, strings.Join(keep, "\n"))
}

// mapOf normalises a map written as JSON, for the service main in the shared mode.
func mapOf(t *testing.T, s string) Map {
	t.Helper()
	d := decode(t, `{"version": 1, "services": {"main": `+s+`}}`)
	if err := d.Normalize(mainShared); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	return *d.Services["main"]
}

func compile(t *testing.T, c *pgx.Conn, m Map, who Login) *Plan {
	t.Helper()
	p, err := Compile(context.Background(), c, m, who)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return p
}

func findings(p *Plan, code string) []Finding {
	var out []Finding
	for _, f := range p.Findings {
		if f.Code == code {
			out = append(out, f)
		}
	}
	return out
}

func counts(r Report) map[string]int64 {
	out := map[string]int64{}
	for _, t := range r.Tables {
		out[strings.TrimPrefix(t.Table, "public.")] = t.Counted
	}
	return out
}

func jsonText(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

var (
	orgA = uuid.MustParse("6b1f0e1a-0000-4000-8000-00000000000a")
	orgB = uuid.MustParse("6b1f0e1a-0000-4000-8000-00000000000b")
)

// agentSchema is a schema modelled on AgentCanvas (ADR 0012 §3.9): tables with the organisation's column, tables
// reached through parents, LangGraph's tables reached by a soft link and by a prefix, an audit log with kept rows,
// row-level security forced on the app's tables, and Matura's contract tables.
const agentSchema = `
CREATE TABLE organization (id text PRIMARY KEY, name text NOT NULL);
CREATE TABLE app_user (id uuid PRIMARY KEY, email text NOT NULL);
CREATE TABLE alembic_version (version_num text PRIMARY KEY);
CREATE TABLE project (id uuid PRIMARY KEY, org_id text NOT NULL REFERENCES organization(id), name text);
CREATE INDEX project_org ON project (org_id);
CREATE TABLE workflow (id uuid PRIMARY KEY, project_id uuid NOT NULL REFERENCES project(id), body text);
CREATE INDEX workflow_project ON workflow (project_id);
CREATE TABLE thread (id text PRIMARY KEY, workflow_id uuid NOT NULL REFERENCES workflow(id), title text);
CREATE INDEX thread_workflow ON thread (workflow_id);
CREATE TABLE run (id uuid PRIMARY KEY, thread_id text NOT NULL REFERENCES thread(id), output text);
CREATE INDEX run_thread ON run (thread_id);
CREATE TABLE checkpoints (thread_id text NOT NULL, checkpoint_ns text NOT NULL DEFAULT '', checkpoint_id text NOT NULL,
	checkpoint bytea, PRIMARY KEY (thread_id, checkpoint_ns, checkpoint_id));
CREATE TABLE store (prefix text NOT NULL, key text NOT NULL, value jsonb, PRIMARY KEY (prefix, key));
CREATE TABLE store_vectors (prefix text NOT NULL, key text NOT NULL, embedding text,
	PRIMARY KEY (prefix, key), FOREIGN KEY (prefix, key) REFERENCES store (prefix, key) ON DELETE CASCADE);
CREATE TABLE audit_log (id bigserial PRIMARY KEY, org_id text, action text, detail text);
CREATE INDEX audit_org ON audit_log (org_id);

ALTER TABLE project ENABLE ROW LEVEL SECURITY; ALTER TABLE project FORCE ROW LEVEL SECURITY;
ALTER TABLE workflow ENABLE ROW LEVEL SECURITY; ALTER TABLE workflow FORCE ROW LEVEL SECURITY;
ALTER TABLE thread ENABLE ROW LEVEL SECURITY; ALTER TABLE thread FORCE ROW LEVEL SECURITY;
ALTER TABLE run ENABLE ROW LEVEL SECURITY; ALTER TABLE run FORCE ROW LEVEL SECURITY;
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY; ALTER TABLE audit_log FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON project USING (org_id = current_setting('matura.tenant_id', true)
	AND current_setting('agentcanvas.all_tenants', true) = 'off');
CREATE POLICY tenant ON workflow USING (EXISTS (SELECT 1 FROM project p WHERE p.id = workflow.project_id));
CREATE POLICY tenant ON thread USING (EXISTS (SELECT 1 FROM workflow w WHERE w.id = thread.workflow_id));
CREATE POLICY tenant ON run USING (EXISTS (SELECT 1 FROM thread th WHERE th.id = run.thread_id));
CREATE POLICY tenant ON audit_log USING (org_id = current_setting('matura.tenant_id', true));
`

// agentMap is the map of agentSchema, as the ADR's draft writes AgentCanvas's.
const agentMap = `{
  "tenant": {"type": "text"},
  "session": {"matura.tenant_id": "{tenant_id}", "agentcanvas.all_tenants": "off"},
  "protection": "rls",
  "tables": [
    {"name": "project", "column": "org_id"},
    {"name": "workflow", "column": "project_id", "parent": "project"},
    {"name": "thread", "column": "workflow_id", "parent": "workflow"},
    {"name": "run", "column": "thread_id", "parent": "thread"},
    {"name": "audit_log", "column": "org_id", "keep": {"column": "action", "in": ["delete_organization"]}},
    {"name": "checkpoints", "column": "thread_id", "parent": "thread", "link": "soft", "protection": "app",
     "reason": "LangGraph's own table", "secret": ["checkpoint"]},
    {"name": "store", "column": "prefix", "starts_with": {"before": "org:", "separator": "."}, "protection": "app",
     "reason": "LangGraph's own table"},
    {"name": "store_vectors", "column": "prefix", "starts_with": {"before": "org:", "separator": "."},
     "protection": "app", "reason": "as store"}
  ],
  "shared": [
    {"name": "organization", "column": "id", "reason": "tombstone"},
    {"name": "app_user", "reason": "people"},
    {"name": "alembic_version", "reason": "schema version"}
  ]
}`

// seedOrg writes an organisation's rows: projects, two workflows each, two threads each, a run and three checkpoints
// per thread, memories under its prefix and some that only look like it, and audit entries.
func seedOrg(t *testing.T, d *testDB, org uuid.UUID, projects int) {
	t.Helper()
	id := org.String()
	d.exec(t, strings.ReplaceAll(`
INSERT INTO organization VALUES ('ORG', 'org ORG');
INSERT INTO project SELECT gen_random_uuid(), 'ORG', 'p' || g FROM generate_series(1, `+strconv.Itoa(projects)+`) g;
INSERT INTO workflow SELECT gen_random_uuid(), p.id, 'secret body' FROM project p, generate_series(1, 2) WHERE p.org_id = 'ORG';
INSERT INTO thread SELECT gen_random_uuid()::text, w.id, 't' FROM workflow w JOIN project p ON p.id = w.project_id,
	generate_series(1, 2) WHERE p.org_id = 'ORG';
INSERT INTO run SELECT gen_random_uuid(), th.id, 'out' FROM thread th JOIN workflow w ON w.id = th.workflow_id
	JOIN project p ON p.id = w.project_id WHERE p.org_id = 'ORG';
INSERT INTO checkpoints SELECT th.id, '', 'c' || g, '\x00' FROM thread th JOIN workflow w ON w.id = th.workflow_id
	JOIN project p ON p.id = w.project_id, generate_series(1, 3) g WHERE p.org_id = 'ORG';
INSERT INTO store VALUES ('org:ORG', 'k1', '{}'), ('org:ORG.a', 'k1', '{}'), ('org:ORG.a', 'k2', '{}'),
	('org:ORGx', 'k1', '{}'), ('org:ORG:x', 'k1', '{}'), ('orgXORG.a', 'k1', '{}');
INSERT INTO store_vectors VALUES ('org:ORG.a', 'k1', 'v'), ('org:ORG.a', 'k2', 'v'), ('org:ORGx', 'k1', 'v');
INSERT INTO audit_log (org_id, action, detail) VALUES ('ORG', 'create', 'd'), ('ORG', 'update', 'd'),
	('ORG', 'update', 'd'), ('ORG', 'delete_organization', 'd'), ('ORG', NULL, 'd');
`, "ORG", id))
}

// setupAgent makes the AgentCanvas-like database with organisations A (2 projects) and B (3), rows belonging to no
// organisation, Matura's contract tables, and a check login made from the statements Plan.Grants prints.
func setupAgent(t *testing.T) (*testDB, Map, string) {
	t.Helper()
	d := newTestDB(t)
	d.exec(t, agentSchema)
	contract, err := os.ReadFile("../../docs/contract/sql/postgres.sql")
	if err != nil {
		t.Fatal(err)
	}
	d.exec(t, string(contract))
	seedOrg(t, d, orgA, 2)
	seedOrg(t, d, orgB, 3)
	d.exec(t, strings.NewReplacer("A_ID", orgA.String(), "B_ID", orgB.String()).Replace(`
INSERT INTO checkpoints VALUES ('nobody', '', 'c1', NULL);
INSERT INTO audit_log (org_id, action) VALUES (NULL, 'boot');
INSERT INTO matura_tenant VALUES ('A_ID', 'a', 'A', 'company', 'deleting', NULL, 'shared', 1, now()),
	('B_ID', 'b', 'B', 'company', 'active', NULL, 'shared', 1, now());
INSERT INTO matura_workspace VALUES (gen_random_uuid(), 'A_ID', 'w', 'active', true, 1, now()),
	(gen_random_uuid(), 'B_ID', 'w', 'active', true, 1, now());
INSERT INTO matura_user VALUES ('00000000-0000-4000-8000-000000000001', 'only-a@example.test', true, NULL, NULL, NULL,
	'human', 'active', 1, now()),
	('00000000-0000-4000-8000-000000000002', 'both@example.test', true, NULL, NULL, NULL, 'human', 'active', 1, now());
INSERT INTO matura_membership VALUES ('A_ID', '00000000-0000-4000-8000-000000000001', 'owner', 'active', now(), 1, now()),
	('A_ID', '00000000-0000-4000-8000-000000000002', 'member', 'active', now(), 1, now()),
	('B_ID', '00000000-0000-4000-8000-000000000002', 'owner', 'active', now(), 1, now());
INSERT INTO matura_role_grant VALUES (gen_random_uuid(), 'A_ID', NULL, 'user', '00000000-0000-4000-8000-000000000001',
	'admin', 'active', 1, now());
`))
	m := mapOf(t, agentMap)
	owner := compile(t, d.super, m, LoginOwner)
	if !owner.CanCount() {
		t.Fatalf("the map does not compile as the owner: %s", jsonText(owner.Findings))
	}
	grants, err := owner.Grants(PurposeCheck, "ROLE")
	if err != nil {
		t.Fatal(err)
	}
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(grants, `"ROLE"`, role))
	return d, m, role
}

// wantA are organisation A's rows in setupAgent's database.
var wantA = map[string]int64{"project": 2, "workflow": 4, "thread": 8, "run": 8, "checkpoints": 24, "store": 3,
	"store_vectors": 2, "audit_log": 5}

func TestCountAgentCanvasLike(t *testing.T) {
	d, m, role := setupAgent(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginCheck)
	if !p.CanCount() {
		t.Fatalf("the check login cannot count: %s", jsonText(p.Findings))
	}
	if len(findings(p, FindUnmappedTable)) != 0 || len(findings(p, FindNoPrivilege)) != 0 {
		t.Fatalf("findings: %s", jsonText(p.Findings))
	}
	// LangGraph's tables have no index on their column that leads, except the primary keys
	if !p.RLSSubject() {
		t.Fatal("the check login should be subject to row-level security")
	}
	// the order: children first; the soft-linked checkpoints before their parent thread; store_vectors before store
	pos := map[string]int{}
	for _, pt := range p.Tables {
		pos[pt.Name] = pt.Order
	}
	for _, e := range [][2]string{{"run", "thread"}, {"checkpoints", "thread"}, {"thread", "workflow"},
		{"workflow", "project"}, {"store_vectors", "store"}} {
		if pos["public."+e[0]] > pos["public."+e[1]] {
			t.Errorf("%s comes after %s: %v", e[0], e[1], pos)
		}
	}

	r, err := p.Check(ctx, c, orgA, Options{Runner: "cli"})
	if err != nil {
		t.Fatalf("check: %v %s", err, jsonText(r))
	}
	got := counts(r)
	for table, n := range wantA {
		if got[table] != n {
			t.Errorf("%s: counted %d, want %d", table, got[table], n)
		}
	}
	if r.Result != ResultRowsRemain || !r.Runner.Proven || !r.Runner.RLSSubject {
		t.Fatalf("result %s, runner %+v", r.Result, r.Runner)
	}
	if r.Totals.Kept != 1+1+1 { // the kept audit entry, the organisation's tombstone, the matura_tenant row
		t.Errorf("kept %d: %s", r.Totals.Kept, jsonText(r))
	}
	wantContract := map[string]int64{"public.matura_tenant": 1, "public.matura_workspace": 1,
		"public.matura_membership": 2, "public.matura_role_grant": 1, "public.matura_user": 1}
	for _, ct := range r.Contract {
		if ct.Counted != wantContract[ct.Table] {
			t.Errorf("%s: counted %d, want %d", ct.Table, ct.Counted, wantContract[ct.Table])
		}
	}
	if len(r.Contract) != 5 {
		t.Errorf("contract tables: %s", jsonText(r.Contract))
	}

	// organisation B is counted apart, from the same connection
	rb, err := p.Count(ctx, c, orgB, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := counts(rb); got["project"] != 3 || got["workflow"] != 6 || got["checkpoints"] != 36 || got["store"] != 3 {
		t.Fatalf("B: %v", got)
	}
	// an organisation with no rows
	rc, err := p.Count(ctx, c, uuid.New(), Options{})
	if err != nil || rc.Totals.Counted != 0 {
		t.Fatalf("an empty organisation: %v %s", err, jsonText(rc.Totals))
	}

	// the app deletes A's rows (as its owner would); the kept audit entry and the tombstone stay
	d.exec(t, strings.ReplaceAll(`
DELETE FROM run WHERE thread_id IN (SELECT th.id FROM thread th JOIN workflow w ON w.id = th.workflow_id
	JOIN project p ON p.id = w.project_id WHERE p.org_id = 'ORG');
DELETE FROM checkpoints WHERE thread_id IN (SELECT th.id FROM thread th JOIN workflow w ON w.id = th.workflow_id
	JOIN project p ON p.id = w.project_id WHERE p.org_id = 'ORG');
DELETE FROM thread WHERE workflow_id IN (SELECT w.id FROM workflow w JOIN project p ON p.id = w.project_id
	WHERE p.org_id = 'ORG');
DELETE FROM workflow WHERE project_id IN (SELECT id FROM project WHERE org_id = 'ORG');
DELETE FROM project WHERE org_id = 'ORG';
DELETE FROM store WHERE prefix = 'org:ORG' OR prefix LIKE 'org:ORG.%';
DELETE FROM audit_log WHERE org_id = 'ORG' AND action IS DISTINCT FROM 'delete_organization';
DELETE FROM matura_role_grant WHERE tenant_id = 'ORG';
DELETE FROM matura_membership WHERE tenant_id = 'ORG';
DELETE FROM matura_workspace WHERE tenant_id = 'ORG';
`, "ORG", orgA.String()))
	r, err = p.Check(ctx, c, orgA, Options{Runner: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	// review H5: the kept audit entry proves the login for audit_log only; every other table under row-level security
	// that counts zero is unproven until this run sees a row there
	if r.Result != ResultUnproven || r.Runner.Proven || len(r.Runner.Unproven) != 4 {
		t.Fatalf("after the app's deletion, without proof: %s", jsonText(r))
	}
	// with another live organisation to look at, each table is shown in this run
	r, err = p.Check(ctx, c, orgA, Options{Runner: "cli", Sample: []uuid.UUID{orgA, orgB}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != ResultVerified || !r.Runner.Proven || r.Totals.Remaining != 0 || len(r.Runner.Unproven) != 0 {
		t.Fatalf("after the app's deletion: %s", jsonText(r))
	}
	for _, tr := range r.Tables {
		want := map[string]string{"public.audit_log": ProofRows, "public.project": ProofOther, "public.workflow": ProofOther,
			"public.thread": ProofOther, "public.run": ProofOther}[tr.Table]
		if tr.Proof != want {
			t.Errorf("%s: proof %q, want %q", tr.Table, tr.Proof, want)
		}
	}
	// B is untouched
	rb2, _ := p.Count(ctx, c, orgB, Options{})
	if jsonText(counts(rb2)) != jsonText(counts(rb)) {
		t.Fatalf("B changed: %v %v", counts(rb), counts(rb2))
	}
}

func TestCheckLoginReadsKeyColumnsOnly(t *testing.T) {
	d, m, role := setupAgent(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	for _, q := range []string{
		"SELECT name FROM project", "SELECT body FROM workflow", "SELECT * FROM thread", "SELECT checkpoint FROM checkpoints",
		"SELECT value FROM store", "SELECT detail FROM audit_log", "SELECT email FROM app_user",
		"SELECT email FROM matura_user", "SELECT count(name) FROM project",
	} {
		_, err := c.Exec(ctx, q, pgx.QueryExecModeExec)
		if err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: want permission denied, got %v", q, err)
		}
	}
	// what it can do: count, with nothing else to read
	p := compile(t, c, m, LoginCheck)
	if _, err := p.Count(ctx, c, orgA, Options{}); err != nil {
		t.Fatal(err)
	}
	// it cannot write
	if _, err := c.Exec(ctx, "DELETE FROM project", pgx.QueryExecModeExec); err == nil {
		t.Fatal("the check login could delete")
	}
}

func TestUnprovenUnderForcedRLS(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, `CREATE TABLE item (id uuid PRIMARY KEY, org_id uuid NOT NULL, content text);
CREATE INDEX item_org ON item (org_id);
ALTER TABLE item ENABLE ROW LEVEL SECURITY; ALTER TABLE item FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON item USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid);`)
	d.exec(t, "INSERT INTO item VALUES (gen_random_uuid(), '"+orgA.String()+"', 'x'), (gen_random_uuid(), '"+
		orgB.String()+"', 'y')")
	right := mapOf(t, `{"session": {"app.tenant": "{tenant_id}"}, "protection": "rls",
		"tables": [{"name": "item", "column": "org_id"}]}`)
	wrong := mapOf(t, `{"session": {"app.tenant_id": "{tenant_id}"}, "protection": "rls",
		"tables": [{"name": "item", "column": "org_id"}]}`)
	g, _ := Grants(right, PurposeCheck, "ROLE")
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(g, `"ROLE"`, role))
	c := d.connect(t, role, "pw")

	// with settings that do not satisfy the policy, A's row is invisible: zero, which proves nothing
	pw := compile(t, c, wrong, LoginCheck)
	r, err := pw.Check(ctx, c, orgA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Totals.Counted != 0 || r.Result != ResultUnproven || r.Runner.Proven {
		t.Fatalf("wrong settings: %s", jsonText(r))
	}
	if ok, err := pw.Prove(ctx, c, []uuid.UUID{orgA, orgB}, Options{}); err != nil || ok {
		t.Fatalf("prove with wrong settings: %v %v", ok, err)
	}
	// with the right ones the login sees A's row, and only A's
	pr := compile(t, c, right, LoginCheck)
	if r, _ = pr.Check(ctx, c, orgA, Options{}); r.Totals.Counted != 1 || r.Result != ResultRowsRemain ||
		!r.Runner.SawRows {
		t.Fatalf("right settings: %s", jsonText(r))
	}
	if ok, err := pr.Prove(ctx, c, []uuid.UUID{uuid.New(), orgB}, Options{}); err != nil || !ok {
		t.Fatalf("prove: %v %v", ok, err)
	}
	// the count before the deletion, with the same login and map, saw A's row
	before, _ := pr.Count(ctx, c, orgA, Options{})
	beforeTables := map[string]TableReport{}
	for _, tr := range before.Tables {
		beforeTables[tr.Table] = tr
	}
	// A's rows gone: zero is unproven until this run shows the login sees the table's rows
	d.exec(t, "DELETE FROM item WHERE org_id = '"+orgA.String()+"'")
	if r, _ = pr.Check(ctx, c, orgA, Options{}); r.Result != ResultUnproven {
		t.Fatalf("zero, not proven: %s", r.Result)
	}
	if r, _ = pr.Check(ctx, c, orgA, Options{Proven: true}); r.Result != ResultVerified || r.Runner.SawRows ||
		!r.Runner.Proven {
		t.Fatalf("zero, the caller's word: %s", r.Result)
	}
	if r, _ = pr.Check(ctx, c, orgA, Options{Sample: []uuid.UUID{orgB}}); r.Result != ResultVerified ||
		r.Tables[0].Proof != ProofOther {
		t.Fatalf("zero, B's row seen in this run: %s", jsonText(r))
	}
	if r, _ = pr.Check(ctx, c, orgA, Options{Before: beforeTables}); r.Result != ResultVerified ||
		r.Tables[0].Proof != ProofBefore {
		t.Fatalf("zero, A's row seen before: %s", jsonText(r))
	}
	// a policy changed since the count before: that count proves nothing about the login now
	d.exec(t, `DROP POLICY tenant ON item; CREATE POLICY tenant ON item USING (false)`)
	pc := compile(t, c, right, LoginCheck)
	if r, _ = pc.Check(ctx, c, orgA, Options{Before: beforeTables, Sample: []uuid.UUID{orgB}}); r.Result != ResultUnproven ||
		r.Tables[0].Proof != ProofNone {
		t.Fatalf("a changed policy: %s", jsonText(r))
	}
	d.exec(t, `DROP POLICY tenant ON item;
CREATE POLICY tenant ON item USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid)`)
	// a login not subject to row-level security needs no proof per table, but must see the app's live data: an empty
	// copy of the database, or one that holds other organisations, proves nothing (review H5)
	po := compile(t, d.super, right, LoginOwner)
	if r, _ = po.Check(ctx, d.super, orgA, Options{}); r.Result != ResultUnproven || r.Runner.RLSSubject ||
		r.Runner.SawLive {
		t.Fatalf("superuser, no live organisation looked at: %s", jsonText(r.Runner))
	}
	if r, _ = po.Check(ctx, d.super, orgA, Options{Sample: []uuid.UUID{uuid.New()}}); r.Result != ResultUnproven {
		t.Fatalf("superuser, an organisation the database does not hold: %s", jsonText(r.Runner))
	}
	if r, _ = po.Check(ctx, d.super, orgA, Options{Sample: []uuid.UUID{orgB}}); r.Result != ResultVerified ||
		!r.Runner.SawLive {
		t.Fatalf("superuser: %s", jsonText(r.Runner))
	}
	// and nothing stays set on the connection after a run
	var v string
	if err := c.QueryRow(ctx, "SELECT coalesce(current_setting('app.tenant', true), '')").Scan(&v); err != nil || v != "" {
		t.Fatalf("a setting stayed: %q %v", v, err)
	}
}

func TestPolicyReadingAnotherTablesColumn(t *testing.T) {
	// Postgres checks the counting login's privileges on what a policy's sub-select reads in other tables: the plan
	// must say so before counting, not fail half-way with permission denied
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, `CREATE TABLE parent (id uuid PRIMARY KEY, org_id uuid NOT NULL, state text);
CREATE TABLE child (id uuid PRIMARY KEY, parent_id uuid NOT NULL REFERENCES parent(id));
ALTER TABLE child ENABLE ROW LEVEL SECURITY; ALTER TABLE child FORCE ROW LEVEL SECURITY;
CREATE POLICY live ON child USING (EXISTS (SELECT 1 FROM parent p WHERE p.id = child.parent_id AND p.state = 'live'));`)
	m := mapOf(t, `{"tables": [{"name": "parent", "column": "org_id"},
		{"name": "child", "column": "parent_id", "parent": "parent"}]}`)
	g, _ := Grants(m, PurposeCheck, "ROLE")
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(g, `"ROLE"`, role))
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginCheck)
	f := findings(p, FindNoPrivilege)
	if len(f) != 1 || f[0].Table != "public.parent" || f[0].Column != "state" || p.CanCount() {
		t.Fatalf("findings: %s", jsonText(p.Findings))
	}
	// the grants read from the database include the column, with the reason
	owner := compile(t, d.super, m, LoginOwner)
	full, _ := owner.Grants(PurposeCheck, role)
	if !strings.Contains(full, `-- public.parent.state: read by the policy live of public.child`) ||
		!strings.Contains(full, `GRANT SELECT ("id", "org_id", "state") ON TABLE "public"."parent"`) {
		t.Fatalf("grants:\n%s", full)
	}
	d.grantRole(t, full)
	p = compile(t, c, m, LoginCheck)
	if !p.CanCount() {
		t.Fatalf("after the grants: %s", jsonText(p.Findings))
	}
	if _, err := p.Count(ctx, c, orgA, Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestChains(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	var sql strings.Builder
	sql.WriteString("CREATE TABLE d0 (id uuid PRIMARY KEY, org uuid NOT NULL);\n")
	for i := 1; i <= 8; i++ {
		sql.WriteString("CREATE TABLE d" + strconv.Itoa(i) + " (id uuid PRIMARY KEY, pid uuid NOT NULL REFERENCES d" +
			strconv.Itoa(i-1) + "(id));\n")
	}
	// two rows of A and one of B at every depth
	for _, org := range []string{orgA.String(), orgA.String(), orgB.String()} {
		sql.WriteString("WITH r0 AS (INSERT INTO d0 VALUES (gen_random_uuid(), '" + org + "') RETURNING id)")
		for i := 1; i <= 8; i++ {
			sql.WriteString(", r" + strconv.Itoa(i) + " AS (INSERT INTO d" + strconv.Itoa(i) + " SELECT gen_random_uuid(), id FROM r" +
				strconv.Itoa(i-1) + " RETURNING id)")
		}
		sql.WriteString(" SELECT 1;\n")
	}
	d.exec(t, sql.String())
	m := mapOf(t, "{\"tables\": "+chainTablesNamed("d", 8)+"}")
	p := compile(t, d.super, m, LoginOwner)
	if !p.CanCount() {
		t.Fatalf("%s", jsonText(p.Findings))
	}
	r, err := p.Count(ctx, d.super, orgA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range r.Tables {
		if tr.Counted != 2 {
			t.Errorf("%s: %d", tr.Table, tr.Counted)
		}
	}
	if p.Tables[0].Name != "public.d8" || len(p.Tables[0].Chain) != 8 {
		t.Fatalf("order and chain: %s", jsonText(p.Tables[0]))
	}
}

func chainTablesNamed(prefix string, n int) string {
	s := `[{"name": "` + prefix + `0", "column": "org"}`
	for i := 1; i <= n; i++ {
		s += `, {"name": "` + prefix + strconv.Itoa(i) + `", "column": "pid", "parent": "` + prefix + strconv.Itoa(i-1) + `"}`
	}
	return s + "]"
}

func TestPrefixAndKeepEdgeCases(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	a := orgA.String()
	d.exec(t, `CREATE TABLE mem (id serial PRIMARY KEY, ns text NOT NULL, kind text);
CREATE INDEX mem_ns ON mem (ns text_pattern_ops);`)
	d.exec(t, strings.ReplaceAll(`INSERT INTO mem (ns, kind) VALUES
	('o_ORG', 'proof'),      -- exactly the prefix: counted
	('o_ORG#a', NULL),       -- prefix and separator: counted, null keep column is not kept
	('o_ORG#a#b', 'proof'),  -- deeper: counted, kept
	('o_ORGx', 'x'),         -- the id followed by more: another value
	('oXORG#a', 'x'),        -- '_' of the prefix is no wildcard
	('o_ORG.a', 'x'),        -- another separator
	('O_ORG#a', 'x'),        -- upper case
	('o_%#a', 'x'),          -- a wildcard in the data
	('', 'x')`, "ORG", a))
	m := mapOf(t, `{"tables": [{"name": "mem", "column": "ns", "starts_with": {"before": "o_", "separator": "#"},
		"keep": {"column": "kind", "in": ["proof"]}}]}`)
	p := compile(t, d.super, m, LoginOwner)
	if !p.CanCount() || len(findings(p, FindNoIndex)) != 0 {
		t.Fatalf("%s", jsonText(p.Findings))
	}
	r, err := p.Count(ctx, d.super, orgA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if tr := r.Tables[0]; tr.Counted != 3 || tr.Kept != 2 || tr.Remaining != 1 {
		t.Fatalf("%s", jsonText(tr))
	}
}

func TestFindings(t *testing.T) {
	d := newTestDB(t)
	d.exec(t, `
CREATE TABLE org_row (id uuid PRIMARY KEY, org_id uuid NOT NULL, name text);
CREATE TABLE text_org (id uuid PRIMARY KEY, org_id text NOT NULL);
CREATE TABLE no_fk (id uuid PRIMARY KEY, parent_id uuid NOT NULL);
CREATE TABLE soft_wrong (id uuid PRIMARY KEY, parent_ref text NOT NULL);
CREATE TABLE loose_parent (id uuid PRIMARY KEY, org_id uuid NOT NULL, code uuid);
CREATE TABLE via_code (id uuid PRIMARY KEY, code uuid NOT NULL);
CREATE TABLE no_key (org_id uuid NOT NULL, v text);
CREATE TABLE unmapped (id int PRIMARY KEY);
CREATE TABLE outsider (id int PRIMARY KEY, org_row_id uuid REFERENCES org_row(id));
CREATE TABLE cyc_a (id uuid PRIMARY KEY, org_id uuid NOT NULL, b_id uuid);
CREATE TABLE cyc_b (id uuid PRIMARY KEY, a_id uuid NOT NULL REFERENCES cyc_a(id));
ALTER TABLE cyc_a ADD FOREIGN KEY (b_id) REFERENCES cyc_b(id);
CREATE TABLE self_ref (id uuid PRIMARY KEY, org_id uuid NOT NULL, up uuid REFERENCES self_ref(id));
CREATE TABLE self_cascade (id uuid PRIMARY KEY, org_id uuid NOT NULL, up uuid REFERENCES self_cascade(id) ON DELETE CASCADE);
CREATE VIEW a_view AS SELECT * FROM org_row;
CREATE TABLE parted (id int, org_id uuid NOT NULL) PARTITION BY RANGE (id);
CREATE TABLE parted_1 PARTITION OF parted FOR VALUES FROM (0) TO (100);
CREATE TABLE ext_owned (id int);
ALTER EXTENSION plpgsql ADD TABLE ext_owned;
CREATE TEMP TABLE temp_one (id int);
`)
	m := mapOf(t, `{"tables": [
		{"name": "org_row", "column": "org_id"},
		{"name": "missing_one", "column": "org_id"},
		{"name": "a_view", "column": "org_id"},
		{"name": "text_org", "column": "org_id"},
		{"name": "org_row_typo", "column": "org_id"},
		{"name": "no_fk", "column": "parent_id", "parent": "org_row"},
		{"name": "soft_wrong", "column": "parent_ref", "parent": "org_row", "link": "soft"},
		{"name": "loose_parent", "column": "org_id"},
		{"name": "via_code", "column": "code", "parent": "loose_parent", "parent_column": "code", "link": "soft"},
		{"name": "no_key", "column": "org_id"},
		{"name": "cyc_a", "column": "org_id"},
		{"name": "cyc_b", "column": "a_id", "parent": "cyc_a"},
		{"name": "self_ref", "column": "org_id"},
		{"name": "self_cascade", "column": "org_id"},
		{"name": "parted", "column": "org_id"},
		{"name": "x; DROP TABLE org_row", "column": "org_id"}
	], "shared": [{"name": "org_row_shadow", "reason": "r"}]}`)
	// a wrong column of a table that exists
	m.Tables = append(m.Tables, Table{Name: "public.org_row_wrongcol", Column: "orgid"})
	d.exec(t, "CREATE TABLE org_row_wrongcol (id uuid PRIMARY KEY, org_id uuid NOT NULL)")
	d.exec(t, "CREATE TABLE org_row_shadow (id int)")
	p := compile(t, d.super, m, LoginOwner)
	want := map[string][]string{
		FindMissingTable:      {"public.a_view", "public.missing_one", "public.org_row_typo", "public.x; DROP TABLE org_row"},
		FindMissingColumn:     {"public.org_row_wrongcol"},
		FindWrongType:         {"public.soft_wrong", "public.text_org"},
		FindMissingForeignKey: {"public.no_fk"},
		FindParentNotUnique:   {"public.via_code"},
		FindUnmappedTable:     {"public.outsider", "public.unmapped"},
		FindForeignKeyOutside: {"public.outsider"},
		FindCycle:             {"", "public.self_ref"},
		FindNoPrimaryKey:      {"public.no_key", "public.parted"},
	}
	for code, tables := range want {
		var got []string
		for _, f := range findings(p, code) {
			got = append(got, f.Table)
		}
		if strings.Join(got, "|") != strings.Join(tables, "|") {
			t.Errorf("%s: got %q, want %q", code, got, tables)
		}
	}
	if cyc := findings(p, FindCycle); len(cyc) == 0 || !strings.Contains(cyc[0].Detail, "public.cyc_a, public.cyc_b") {
		t.Errorf("cycle: %s", jsonText(cyc))
	}
	if len(findings(p, FindNoIndex)) == 0 {
		t.Error("no no-index warning")
	}
	if p.CanCount() || p.CanDelete() {
		t.Fatal("a plan with failing findings can count")
	}
	// nothing ran: the table a name tried to drop is there, and Count refuses before any statement
	r, err := p.Count(context.Background(), d.super, orgA, Options{})
	if err == nil || r.Result != ResultFailed || r.Error.Code != "plan" || len(r.Tables) != 0 {
		t.Fatalf("count: %v %s", err, jsonText(r))
	}
	var n int
	if err := d.super.QueryRow(context.Background(), "SELECT count(*) FROM org_row").Scan(&n); err != nil {
		t.Fatalf("org_row is gone: %v", err)
	}
}

func TestNamesThatNeedQuoting(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, `CREATE SCHEMA "My Schema";
CREATE TABLE "My Schema"."Order" (id uuid PRIMARY KEY, "Org Id" text NOT NULL, "user" text);
CREATE TABLE "My Schema"."x; DROP TABLE y" ("select" uuid PRIMARY KEY, "user" uuid NOT NULL REFERENCES "My Schema"."Order"(id));
CREATE TABLE "My Schema".y (id int);
CREATE TABLE "My Schema"."tête" ("from" text NOT NULL);
INSERT INTO "My Schema"."Order" VALUES ('00000000-0000-4000-8000-0000000000a1', '`+orgA.String()+`', 'u'),
	('00000000-0000-4000-8000-0000000000b1', '`+orgB.String()+`', 'u');
INSERT INTO "My Schema"."x; DROP TABLE y" VALUES (gen_random_uuid(), '00000000-0000-4000-8000-0000000000a1'),
	(gen_random_uuid(), '00000000-0000-4000-8000-0000000000b1');
INSERT INTO "My Schema"."tête" VALUES ('t:`+orgA.String()+`'), ('t:`+orgA.String()+`/1'), ('t:`+orgB.String()+`');`)
	m := mapOf(t, `{"schema": "My Schema", "tenant": {"type": "text"}, "tables": [
		{"name": "Order", "column": "Org Id", "keep": {"column": "user", "in": ["nobody"]}},
		{"name": "x; DROP TABLE y", "column": "user", "parent": "Order"},
		{"name": "tête", "column": "from", "starts_with": {"before": "t:", "separator": "/"}}
	], "shared": [{"name": "y", "reason": "a table whose name a statement above tried to drop"}]}`)
	g, err := Grants(m, PurposeCheck, "ROLE")
	if err != nil {
		t.Fatal(err)
	}
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(g, `"ROLE"`, role))
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginCheck)
	if !p.CanCount() {
		t.Fatalf("%s", jsonText(p.Findings))
	}
	r, err := p.Count(ctx, c, orgA, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range r.Tables {
		want := int64(1)
		if strings.HasSuffix(tr.Table, "tête") {
			want = 2
		}
		if tr.Counted != want {
			t.Errorf("%s: %d", tr.Table, tr.Counted)
		}
	}
	var n int
	if err := d.super.QueryRow(ctx, `SELECT count(*) FROM "My Schema".y`).Scan(&n); err != nil {
		t.Fatalf("y: %v", err)
	}
	// a name in another case is another table
	lower := mapOf(t, `{"schema": "My Schema", "tenant": {"type": "text"}, "tables": [{"name": "order", "column": "Org Id"}]}`)
	if pl := compile(t, d.super, lower, LoginOwner); len(findings(pl, FindMissingTable)) != 1 {
		t.Fatalf("%s", jsonText(pl.Findings))
	}
}

func TestSimpleProtocolRefused(t *testing.T) {
	d := newTestDB(t)
	cfg, err := pgx.ParseConfig(d.url("", "") + "&default_query_exec_mode=simple_protocol")
	if err != nil {
		t.Fatal(err)
	}
	c, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	if _, err := Compile(context.Background(), c, mapOf(t, `{"tables": [{"name": "a", "column": "o"}]}`),
		LoginCheck); err == nil {
		t.Fatal("the simple protocol was accepted")
	}
}

// Review M6: a check whose time budget ends before every table is counted is unproven with the code budget, lists the
// tables it did not count, and a later run of the same binding takes over the tables it found empty.
func TestCheckBudgetAndResume(t *testing.T) {
	d, m, role := setupAgent(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginCheck)
	r, err := p.Check(ctx, c, uuid.New(), Options{Budget: time.Nanosecond, Sample: []uuid.UUID{orgB}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != ResultUnproven || r.Error == nil || r.Error.Code != "budget" {
		t.Fatalf("budget: %s", jsonText(r))
	}
	notCounted := 0
	for _, tr := range r.Tables {
		if tr.NotCounted {
			notCounted++
		}
	}
	if notCounted != len(p.Tables) {
		t.Fatalf("not counted: %d of %d", notCounted, len(p.Tables))
	}
	// an organisation that holds nothing: a full run, then one that takes every table over
	full, err := p.Check(ctx, c, uuid.New(), Options{Sample: []uuid.UUID{orgB}})
	if err != nil || full.Result != ResultVerified {
		t.Fatalf("full: %v %s", err, jsonText(full))
	}
	resume := map[string]TableReport{}
	for _, tr := range full.Tables {
		resume[tr.Table] = tr
	}
	again, err := p.Check(ctx, c, uuid.New(), Options{Sample: []uuid.UUID{orgB}, Resume: resume})
	if err != nil || again.Result != ResultVerified {
		t.Fatalf("resumed: %v %s", err, jsonText(again))
	}
	for _, tr := range again.Tables {
		if !tr.Carried {
			t.Errorf("%s was counted again", tr.Table)
		}
	}
	// a table with rows left is never taken over
	resume["public.project"] = TableReport{Table: "public.project", Remaining: 1}
	if r, _ := p.Check(ctx, c, orgA, Options{Sample: []uuid.UUID{orgB}, Resume: resume}); r.Result != ResultRowsRemain {
		t.Fatalf("a table with rows: %s", r.Result)
	}
}
