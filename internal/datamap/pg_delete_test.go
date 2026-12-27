// SPDX-License-Identifier: Apache-2.0

package datamap

// Tests of the deleting half (ADR 0012 §4.5, package W5) against a real Postgres; skipped without
// MATURA_TEST_DATABASE_URL. The adversarial ones first: whatever a deletion does, another organisation's rows, and
// rows of nobody, are byte for byte what they were, by a checksum of every table that this file computes with its own
// SQL, not the engine's.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// checksum is the number of rows of a table that satisfy where, and an md5 over those rows' text, in an order that
// does not depend on how the rows lie on disk.
func (d *testDB) checksum(t *testing.T, table, where string) string {
	t.Helper()
	var n int64
	var h string
	if err := d.super.QueryRow(context.Background(), "SELECT count(*), md5(coalesce(string_agg(h, ',' ORDER BY h), "+
		"'')) FROM (SELECT md5(x::text) AS h FROM "+table+" x WHERE "+where+") s").Scan(&n, &h); err != nil {
		t.Fatalf("checksum of %s: %v", table, err)
	}
	return fmt.Sprintf("%d rows, %s", n, h)
}

// oracle says, per table, which rows a deletion of organisation A must remove, in SQL written for the test. Before the
// deletion it takes the checksum of every other row; after it, the whole table must have exactly that checksum.
type oracle struct {
	d      *testDB
	gone   map[string]string // table: the rows to be deleted ("false": none)
	before map[string]string // table: checksum of the rows that must stay
	count  map[string]int64  // table: rows to be deleted
}

func newOracle(t *testing.T, d *testDB, gone map[string]string) *oracle {
	t.Helper()
	o := &oracle{d: d, gone: gone, before: map[string]string{}, count: map[string]int64{}}
	for table, cond := range gone {
		o.before[table] = d.checksum(t, table, "NOT coalesce(("+cond+"), false)")
		var n int64
		if err := d.super.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE "+cond).Scan(&n); err != nil {
			t.Fatal(err)
		}
		o.count[table] = n
	}
	return o
}

// untouched says that every table holds exactly the rows that had to stay, unchanged.
func (o *oracle) untouched(t *testing.T) {
	t.Helper()
	for table := range o.gone {
		if got := o.d.checksum(t, table, "true"); got != o.before[table] {
			t.Errorf("%s: after the deletion %s; the rows that had to stay were %s", table, got, o.before[table])
		}
	}
}

// unchanged says that no row of any table changed at all (a refusal, a dry run).
func (o *oracle) unchanged(t *testing.T) {
	t.Helper()
	for table, cond := range o.gone {
		got := o.d.checksum(t, table, "NOT coalesce(("+cond+"), false)")
		var n int64
		_ = o.d.super.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE "+cond).Scan(&n)
		if got != o.before[table] || n != o.count[table] {
			t.Errorf("%s changed: %s and %d rows of A, were %s and %d", table, got, n, o.before[table], o.count[table])
		}
	}
}

// logWrites records every INSERT, UPDATE, DELETE and TRUNCATE statement sent to the tables, even one that changes no
// row, in w5_log.writes.
func (d *testDB) logWrites(t *testing.T, tables ...string) {
	t.Helper()
	d.exec(t, `CREATE SCHEMA IF NOT EXISTS w5_log; CREATE TABLE IF NOT EXISTS w5_log.writes (tbl text, op text);
CREATE OR REPLACE FUNCTION w5_log.note() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
AS $$ BEGIN INSERT INTO w5_log.writes VALUES (TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME, TG_OP); RETURN NULL; END $$;`)
	for _, table := range tables {
		d.exec(t, "CREATE TRIGGER w5_note BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON "+table+
			" FOR EACH STATEMENT EXECUTE FUNCTION w5_log.note()")
	}
}

// writes are the statements logWrites recorded, and forgets them.
func (d *testDB) writes(t *testing.T) []string {
	t.Helper()
	rows, err := d.super.Query(context.Background(), "DELETE FROM w5_log.writes RETURNING tbl || ' ' || op")
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// deleteRole makes a login from the statements Plan.Grants prints for a deletion.
func (d *testDB) deleteRole(t *testing.T, m Map) string {
	t.Helper()
	owner := compile(t, d.super, m, LoginOwner)
	g, err := owner.Grants(PurposeDelete, "ROLE")
	if err != nil {
		t.Fatal(err)
	}
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(g, `"ROLE"`, role))
	return role
}

// agentSeed fills agentSchema with organisations A and B, row for row in random order, so that their rows lie mixed
// on disk; rows that belong to nobody; memories whose names only look like A's; and Matura's contract tables.
const agentSeed = `
INSERT INTO organization VALUES ('A_ID', 'org A'), ('B_ID', 'org B');
INSERT INTO app_user VALUES (gen_random_uuid(), 'someone@example.test');
INSERT INTO alembic_version VALUES ('v1');
INSERT INTO project SELECT gen_random_uuid(), o, 'p' || g FROM generate_series(1, 3) g, unnest(ARRAY['A_ID', 'B_ID']) o
	ORDER BY g, o;
INSERT INTO workflow SELECT gen_random_uuid(), p.id, 'secret body' FROM project p, generate_series(1, 2) ORDER BY random();
INSERT INTO thread SELECT gen_random_uuid()::text, w.id, 't' FROM workflow w, generate_series(1, 2) ORDER BY random();
INSERT INTO run SELECT gen_random_uuid(), th.id, 'out' FROM thread th ORDER BY random();
INSERT INTO checkpoints SELECT th.id, '', 'c' || g, '\x00' FROM thread th, generate_series(1, 3) g ORDER BY random();
INSERT INTO checkpoints VALUES ('nobody', '', 'c1', NULL);
INSERT INTO store SELECT v.p, v.k, '{}' FROM unnest(ARRAY['A_ID', 'B_ID']) o, LATERAL (VALUES ('org:' || o, 'k1'),
	('org:' || o || '.a', 'k1'), ('org:' || o || '.a', 'k2'), ('org:' || o || 'x', 'k1'), ('org:' || o || ':x', 'k1'),
	('orgX' || o || '.a', 'k1'), ('org:' || o || '.a.b', 'k1')) v(p, k) ORDER BY random();
INSERT INTO store_vectors SELECT v.p, v.k, 'v' FROM unnest(ARRAY['A_ID', 'B_ID']) o, LATERAL (VALUES
	('org:' || o || '.a', 'k1'), ('org:' || o || '.a', 'k2'), ('org:' || o || 'x', 'k1')) v(p, k) ORDER BY random();
INSERT INTO audit_log (org_id, action, detail) SELECT o, a, 'd' FROM unnest(ARRAY['A_ID', 'B_ID']) o,
	unnest(ARRAY['create', 'update', 'update', 'delete_organization', NULL]) a ORDER BY random();
INSERT INTO audit_log (org_id, action) VALUES (NULL, 'boot');
INSERT INTO matura_tenant VALUES ('A_ID', 'a', 'A', 'company', 'deleting', NULL, 'shared', 1, now()),
	('B_ID', 'b', 'B', 'company', 'active', NULL, 'shared', 1, now());
INSERT INTO matura_workspace VALUES (gen_random_uuid(), 'A_ID', 'w', 'active', true, 1, now()),
	(gen_random_uuid(), 'B_ID', 'w', 'active', true, 1, now());
INSERT INTO matura_user VALUES ('00000000-0000-4000-8000-000000000001', 'only-a@example.test', true, NULL, NULL, NULL,
	'human', 'active', 1, now()),
	('00000000-0000-4000-8000-000000000002', 'both@example.test', true, NULL, NULL, NULL, 'human', 'active', 1, now()),
	('00000000-0000-4000-8000-000000000003', 'only-b@example.test', true, NULL, NULL, NULL, 'human', 'active', 1, now());
INSERT INTO matura_membership VALUES ('A_ID', '00000000-0000-4000-8000-000000000001', 'owner', 'active', now(), 1, now()),
	('A_ID', '00000000-0000-4000-8000-000000000002', 'member', 'active', now(), 1, now()),
	('B_ID', '00000000-0000-4000-8000-000000000002', 'owner', 'active', now(), 1, now()),
	('B_ID', '00000000-0000-4000-8000-000000000003', 'member', 'active', now(), 1, now());
INSERT INTO matura_role_grant SELECT gen_random_uuid(), o, NULL, 'user', '00000000-0000-4000-8000-000000000002', 'admin',
	'active', 1, now() FROM unnest(ARRAY['A_ID'::uuid, 'B_ID'::uuid]) o;
`

// agentGone is what deleting A must remove from agentSeed's database, written without the engine's statements.
const agentAThreads = `(SELECT th.id FROM thread th JOIN workflow w ON w.id = th.workflow_id JOIN project p
	ON p.id = w.project_id WHERE p.org_id = 'A_ID')`

var agentGone = map[string]string{
	"public.project":  "org_id = 'A_ID'",
	"public.workflow": "project_id IN (SELECT id FROM project WHERE org_id = 'A_ID')",
	"public.thread": "workflow_id IN (SELECT w.id FROM workflow w JOIN project p ON p.id = w.project_id " +
		"WHERE p.org_id = 'A_ID')",
	"public.run":         "thread_id IN " + agentAThreads,
	"public.checkpoints": "thread_id IN " + agentAThreads,
	// a memory is A's when its name up to the first dot is exactly org:<A>
	"public.store":         "split_part(prefix, '.', 1) = 'org:A_ID'",
	"public.store_vectors": "split_part(prefix, '.', 1) = 'org:A_ID'",
	// the audit entry that records the deletion stays
	"public.audit_log":          "org_id = 'A_ID' AND action IS DISTINCT FROM 'delete_organization'",
	"public.organization":       "false",
	"public.app_user":           "false",
	"public.alembic_version":    "false",
	"public.matura_tenant":      "false",
	"public.matura_workspace":   "tenant_id = 'A_ID'",
	"public.matura_membership":  "tenant_id = 'A_ID'",
	"public.matura_role_grant":  "tenant_id = 'A_ID'",
	"public.matura_user":        "id = '00000000-0000-4000-8000-000000000001'",
	"public.matura_app_role":    "false",
	"public.matura_sync_cursor": "false",
	"public.matura_inbox":       "false",
	"public.matura_contract":    "false",
}

// agentTables are the tables of agentSchema and the contract.
func agentTables() []string {
	out := make([]string, 0, len(agentGone))
	for table := range agentGone {
		out = append(out, table)
	}
	slices.Sort(out)
	return out
}

func ids(s string) string {
	return strings.NewReplacer("A_ID", orgA.String(), "B_ID", orgB.String()).Replace(s)
}

// setupAgentDelete makes agentSchema with the contract tables and agentSeed's rows, logs every write, and returns the
// map, a delete login made from Plan.Grants, and the oracle of deleting A.
func setupAgentDelete(t *testing.T) (*testDB, Map, string, *oracle) {
	t.Helper()
	d := newTestDB(t)
	d.exec(t, agentSchema)
	contract, err := os.ReadFile("../../docs/contract/sql/postgres.sql")
	if err != nil {
		t.Fatal(err)
	}
	d.exec(t, string(contract))
	d.exec(t, ids(agentSeed))
	m := mapOf(t, agentMap)
	role := d.deleteRole(t, m)
	d.logWrites(t, agentTables()...)
	gone := map[string]string{}
	for table, cond := range agentGone {
		gone[table] = ids(cond)
	}
	return d, m, role, newOracle(t, d, gone)
}

// wantDeleted are the rows of A that deleting removes from agentSeed's database.
var wantDeleted = map[string]int64{"public.project": 3, "public.workflow": 6, "public.thread": 12, "public.run": 12,
	"public.checkpoints": 36, "public.store": 4, "public.store_vectors": 2, "public.audit_log": 4,
	"public.matura_role_grant": 1, "public.matura_membership": 2, "public.matura_user": 1, "public.matura_workspace": 1}

func TestDeleteExactlyOrganisationA(t *testing.T) {
	d, m, role, o := setupAgentDelete(t)
	ctx := context.Background()
	for table, n := range wantDeleted {
		if o.count[table] != n {
			t.Fatalf("the seed: %s holds %d rows of A, want %d", table, o.count[table], n)
		}
	}
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	if !p.CanDelete() {
		t.Fatalf("the delete login cannot delete: %s", jsonText(p.Findings))
	}

	// the dry run: the counts in the order of the deletion, and no statement that writes
	dry, err := p.DryRun(ctx, c, orgA, Options{Runner: "cli"})
	if err != nil || dry.Result != ResultCounted || !dry.DryRun || dry.Kind != KindDelete {
		t.Fatalf("dry run: %v %s", err, jsonText(dry))
	}
	for i, tr := range dry.Tables {
		if tr.Table != p.Tables[i].Name || tr.Deleted != 0 || tr.Counted != wantDeleted[tr.Table]+tr.Kept {
			t.Errorf("dry run %s: %s", tr.Table, jsonText(tr))
		}
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("the dry run wrote: %v", w)
	}
	o.unchanged(t)

	// the deletion, in batches of 5, with its progress after each batch
	var progress []Report
	r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Runner: "cli", Batch: 5, Pause: -1,
		Progress: func(r Report) error { progress = append(progress, r); return nil }})
	if err != nil || r.Result != ResultDeleted || r.Error != nil {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o.untouched(t)
	first := r
	got := map[string]int64{}
	for _, tr := range r.Tables {
		got[tr.Table] = tr.Deleted
		if tr.Remaining != 0 || (tr.Counted != tr.Deleted+tr.Kept) {
			t.Errorf("%s: %s", tr.Table, jsonText(tr))
		}
	}
	for _, cr := range r.Contract {
		got[cr.Table] = cr.Deleted
		if cr.Remaining != 0 {
			t.Errorf("%s: %s", cr.Table, jsonText(cr))
		}
	}
	for table, n := range wantDeleted {
		if got[table] != n {
			t.Errorf("%s: deleted %d, want %d", table, got[table], n)
		}
	}
	if r.Totals.Deleted != 84 || r.Totals.Remaining != 0 || r.Totals.Kept != 3 || r.Map.Hash != p.Hash ||
		r.Runner.By != "cli" || r.Runner.Login != LoginDelete || !r.Runner.Proven || r.TenantID != orgA.String() {
		t.Fatalf("report: %s", jsonText(r))
	}
	if tr := r.Tables[slices.IndexFunc(r.Tables, func(tr TableReport) bool { return tr.Table == "public.checkpoints" })]; tr.Batches != 8 {
		t.Errorf("checkpoints: %d batches of 5 for 36 rows", tr.Batches)
	}
	// progress after every batch, running, with the rows deleted so far
	if len(progress) == 0 || progress[len(progress)-1].Totals.Deleted != r.Totals.Deleted {
		t.Fatalf("progress: %d reports", len(progress))
	}
	for i, pr := range progress {
		if pr.Result != ResultRunning || (i > 0 && pr.Totals.Deleted <= progress[i-1].Totals.Deleted) {
			t.Fatalf("progress %d: %s", i, jsonText(pr.Totals))
		}
	}
	// the engine sent DELETE and nothing else that writes
	for _, w := range d.writes(t) {
		if !strings.HasSuffix(w, " DELETE") {
			t.Errorf("a statement that is not a DELETE: %s", w)
		}
	}
	// the person in A and B keeps their row; the person only in A is gone; B's people are there
	var people []string
	rows, _ := d.super.Query(ctx, "SELECT email FROM matura_user ORDER BY email")
	people, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	if strings.Join(people, ",") != "both@example.test,only-b@example.test" {
		t.Fatalf("people: %v", people)
	}

	// the delete login can do nothing else
	for _, q := range []string{"TRUNCATE project", "UPDATE project SET name = 'x'", "INSERT INTO audit_log (action) VALUES ('x')",
		"DROP TABLE store", "DELETE FROM organization", "SELECT name FROM project"} {
		if _, err := c.Exec(ctx, q, pgx.QueryExecModeExec); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: want permission denied, got %v", q, err)
		}
	}

	// again: nothing left, so nothing is deleted; zero proves nothing until the login is seen to read rows
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1})
	if !errors.Is(err, ErrUnproven) || r.Result != ResultUnproven || r.Totals.Deleted != 0 {
		t.Fatalf("again, unproven: %v %s", err, jsonText(r))
	}
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Sample: []uuid.UUID{orgB}})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 0 {
		t.Fatalf("again, with B to look at: %v %s", err, jsonText(r))
	}
	o.untouched(t)
	// or with the tables of the earlier run's report (what a caller that deletes over several runs holds): its counts
	// before, under the same policies, show that the login sees the rows; under other policies they show nothing
	earlier := map[string]TableReport{}
	for _, tr := range first.Tables {
		earlier[tr.Table] = tr
	}
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Before: earlier})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 0 {
		t.Fatalf("again, with the earlier run's counts: %v %s", err, jsonText(r))
	}
	for name, tr := range earlier {
		if tr.Policies != "" {
			tr.Policies = "other"
			earlier[name] = tr
		}
	}
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Before: earlier})
	if !errors.Is(err, ErrUnproven) || r.Result != ResultUnproven {
		t.Fatalf("again, with counts made under other policies: %v %s", err, jsonText(r))
	}
	o.untouched(t)
	// the lock was given back
	var free bool
	if err := d.super.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext('matura.data'), hashtext($1))",
		orgA.String()).Scan(&free); err != nil || !free {
		t.Fatalf("the lock: %v %v", free, err)
	}
}

// A deletion stopped half-way, by the caller or by the connection going, goes on when it is run again, and nothing
// of B changes; the rows deleted over the runs add up to what there was.
func TestDeleteStoppedAndResumed(t *testing.T) {
	d, m, role, o := setupAgentDelete(t)
	ctx := context.Background()
	total := int64(0)

	// the caller cancels after three batches
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	cctx, cancel := context.WithCancel(ctx)
	batches := 0
	r, err := p.Delete(cctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 4, Pause: -1,
		Progress: func(Report) error {
			if batches++; batches == 3 {
				cancel()
			}
			return nil
		}})
	cancel()
	if err == nil || r.Result != ResultFailed || r.Error.Code != "interrupted" || r.Totals.Deleted != 12 {
		t.Fatalf("cancelled: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted

	// the connection is killed after two batches of the next run
	c2 := d.connect(t, role, "pw")
	batches = 0
	r, err = p.Delete(ctx, c2, orgA, ConfirmDeleting(orgA), Options{Batch: 4, Pause: -1,
		Progress: func(Report) error {
			if batches++; batches == 2 {
				d.exec(t, "SELECT pg_terminate_backend("+strconv.Itoa(int(c2.PgConn().PID()))+")")
			}
			return nil
		}})
	if err == nil || r.Result != ResultFailed || r.Totals.Deleted != 8 {
		t.Fatalf("killed: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted

	// a progress that cannot be saved stops the run between two batches
	c3 := d.connect(t, role, "pw")
	r, err = p.Delete(ctx, c3, orgA, ConfirmDeleting(orgA), Options{Batch: 4, Pause: -1,
		Progress: func(Report) error { return errors.New("disk full") }})
	if err == nil || r.Error.Code != "progress" || r.Totals.Deleted != 4 {
		t.Fatalf("progress: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted

	// the budget ends a turn between batches: running, not an error of the database
	r, err = p.Delete(ctx, c3, orgA, ConfirmDeleting(orgA), Options{Batch: 4, Pause: 300 * time.Millisecond,
		Budget: 500 * time.Millisecond})
	if !errors.Is(err, ErrUnfinished) || r.Result != ResultRunning || r.Totals.Deleted == 0 || r.Error != nil {
		t.Fatalf("budget: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted
	o2 := newOracle(t, d, o.gone) // what is left of A, for the last run to delete
	rest := int64(0)
	for _, n := range o2.count {
		rest += n
	}

	// the last run finishes
	r, err = p.Delete(ctx, c3, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Sample: []uuid.UUID{orgB}})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != rest {
		t.Fatalf("resumed: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted
	if total != 84 {
		t.Fatalf("deleted %d rows over the runs, want 84", total)
	}
	o.untouched(t)
}

// Refusals happen before any statement that writes: no confirmation, a check login, and every finding that stops a
// deletion.
func TestDeleteRefusesBeforeWriting(t *testing.T) {
	d, m, role, o := setupAgentDelete(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	try := func(name string, p *Plan, c *pgx.Conn, confirm Deleting, code string, compare ...bool) {
		t.Helper()
		r, err := p.Delete(ctx, c, orgA, confirm, Options{Pause: -1})
		if err == nil || r.Result != ResultFailed || r.Error == nil || r.Error.Code != code || r.Totals.Deleted != 0 {
			t.Errorf("%s: %v %s", name, err, jsonText(r))
		}
		if w := d.writes(t); len(w) != 0 {
			t.Errorf("%s: written %v", name, w)
		}
		if len(compare) == 0 {
			o.unchanged(t)
		}
	}
	try("no confirmation", p, c, Deleting{}, "confirmation")
	try("confirmation for B", p, c, ConfirmDeleting(orgB), "confirmation")
	check := compile(t, c, m, LoginCheck)
	try("a check login", check, c, ConfirmDeleting(orgA), "login")

	// a table the map does not name
	d.exec(t, "CREATE TABLE stray (id int)")
	try("an unmapped table", p, c, ConfirmDeleting(orgA), "plan")
	d.exec(t, "DROP TABLE stray")
	// a foreign key into a mapped table from one the map does not name
	d.exec(t, "CREATE TABLE outsider (id int PRIMARY KEY, project_id uuid REFERENCES project(id))")
	mo := m
	mo.Shared = append(slices.Clone(m.Shared), Shared{Name: "public.outsider", Reason: "r"})
	try("a foreign key from outside", compile(t, d.super, mo, LoginOwner), d.super, ConfirmDeleting(orgA), "plan")
	d.exec(t, "DROP TABLE outsider")
	// a column that is not there
	mc := mapOf(t, strings.Replace(agentMap, `"column": "org_id"}`, `"column": "orgid"}`, 1))
	try("a missing column", compile(t, d.super, mc, LoginOwner), d.super, ConfirmDeleting(orgA), "plan")
	// a cycle: a foreign key from project to run makes the order go round
	d.exec(t, "ALTER TABLE project ADD COLUMN last_run uuid REFERENCES run(id)")
	try("a cycle", compile(t, d.super, m, LoginOwner), d.super, ConfirmDeleting(orgA), "plan", false)
	d.exec(t, "ALTER TABLE project DROP COLUMN last_run")
	o.unchanged(t) // the rows' text holds the added column until it is dropped
	// a delete login without DELETE on one table
	d.exec(t, "REVOKE DELETE ON store FROM "+role)
	try("no DELETE privilege", p, c, ConfirmDeleting(orgA), "plan")
	d.exec(t, "GRANT DELETE ON store TO "+role)
	// a batch out of bounds
	r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 10001})
	if err == nil || r.Error.Code != "plan" {
		t.Fatalf("batch: %v", err)
	}
	// another engine holds the organisation's lock
	if _, err := d.super.Exec(ctx, "SELECT pg_advisory_lock(hashtext('matura.data'), hashtext($1))", orgA.String()); err != nil {
		t.Fatal(err)
	}
	try("busy", p, c, ConfirmDeleting(orgA), "busy")
	if _, err := d.super.Exec(ctx, "SELECT pg_advisory_unlock(hashtext('matura.data'), hashtext($1))", orgA.String()); err != nil {
		t.Fatal(err)
	}
	// and the dry run of a plan that cannot delete counts, and says why
	d.exec(t, "CREATE TABLE stray (id int)")
	dry, err := p.DryRun(ctx, c, orgA, Options{})
	if err == nil || dry.Result != ResultFailed || dry.Error.Code != "plan" || dry.Totals.Counted == 0 {
		t.Fatalf("dry run that cannot delete: %v %s", err, jsonText(dry))
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("dry run wrote %v", w)
	}
}

// Row-level security forced on the table, with the map's session settings in every transaction: a map that names the
// wrong column of the right type cannot make the delete login touch B's rows, which the same map without the policy
// would have reached. A map whose settings do not satisfy the policy deletes nothing and is not a deletion.
func TestDeleteWrongMapUnderForcedRLS(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE TABLE item (id uuid PRIMARY KEY, org_id uuid NOT NULL, assigned_org uuid NOT NULL, content text);
CREATE INDEX item_assigned ON item (assigned_org);
ALTER TABLE item ENABLE ROW LEVEL SECURITY; ALTER TABLE item FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON item USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid);
INSERT INTO item SELECT gen_random_uuid(), o.org, o.assigned, 'c' FROM (VALUES ('A_ID'::uuid, 'A_ID'::uuid, 3),
	('B_ID', 'A_ID', 4), ('B_ID', 'B_ID', 2)) o(org, assigned, n), generate_series(1, o.n) ORDER BY random();`))
	o := newOracle(t, d, map[string]string{"item": ids("org_id = 'A_ID'")})
	wrongColumn := mapOf(t, `{"session": {"app.tenant": "{tenant_id}"}, "protection": "rls",
		"tables": [{"name": "item", "column": "assigned_org"}]}`)
	wrongSession := mapOf(t, `{"session": {"app.tenant_id": "{tenant_id}"}, "protection": "rls",
		"tables": [{"name": "item", "column": "assigned_org"}]}`)

	// without the policy (the owner, a superuser), the wrong column reaches B's rows: the reason guard 6 exists
	dry, err := compile(t, d.super, wrongColumn, LoginOwner).DryRun(ctx, d.super, orgA, Options{})
	if err != nil || dry.Tables[0].Counted != 7 {
		t.Fatalf("the wrong map, unprotected: %v %s", err, jsonText(dry))
	}
	role := d.deleteRole(t, wrongColumn)
	c := d.connect(t, role, "pw")

	// settings that do not satisfy the policy: the login sees nothing, deletes nothing, and says it proved nothing
	pw := compile(t, c, wrongSession, LoginDelete)
	r, err := pw.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Sample: []uuid.UUID{orgB}})
	if !errors.Is(err, ErrUnproven) || r.Result != ResultUnproven || r.Totals.Counted != 0 || r.Totals.Deleted != 0 {
		t.Fatalf("wrong settings: %v %s", err, jsonText(r))
	}
	o.unchanged(t)

	// the wrong column with the right settings: the database refuses B's rows, and only A's go
	p := compile(t, c, wrongColumn, LoginDelete)
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 3 {
		t.Fatalf("the wrong column: %v %s", err, jsonText(r))
	}
	o.untouched(t)
	var bAssignedToA int
	if err := d.super.QueryRow(ctx, ids("SELECT count(*) FROM item WHERE org_id = 'B_ID' AND assigned_org = 'A_ID'")).
		Scan(&bAssignedToA); err != nil || bAssignedToA != 4 {
		t.Fatalf("B's rows: %d %v", bAssignedToA, err)
	}
}

// A writer holding a lock on one of A's rows makes each try of the batch run into the lock time-out; after the tries
// the run fails with lock-timeout, deleting nothing of the batch, and the next run finishes.
func TestDeleteLockTimeout(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE TABLE item (id uuid PRIMARY KEY, org_id uuid NOT NULL, email text);
INSERT INTO item SELECT gen_random_uuid(), o, 'x@example.test' FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o,
	generate_series(1, 20) ORDER BY random();`))
	o := newOracle(t, d, map[string]string{"item": ids("org_id = 'A_ID'")})
	m := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	holder := d.connect(t, "", "")
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SELECT 1 FROM item WHERE org_id = $1 LIMIT 1 FOR UPDATE", orgA); err != nil {
		t.Fatal(err)
	}
	c := d.connect(t, "", "")
	start := time.Now()
	r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{LockTimeout: 100 * time.Millisecond, Retries: 2,
		RetryPause: 10 * time.Millisecond, Pause: -1})
	if err == nil || r.Result != ResultFailed || r.Error.Code != "lock-timeout" || r.Error.SQLState != "55P03" ||
		r.Error.Table != "public.item" || r.Totals.Deleted != 0 {
		t.Fatalf("lock time-out: %v %s", err, jsonText(r))
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatalf("three tries of 100 ms took %s", time.Since(start))
	}
	if strings.Contains(jsonText(r), "canceling") || strings.Contains(jsonText(r), "example.test") {
		t.Fatalf("Postgres's words or a value in the report: %s", jsonText(r))
	}
	o.unchanged(t)
	_ = tx.Rollback(ctx)
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 20 {
		t.Fatalf("after the lock: %v %s", err, jsonText(r))
	}
	o.untouched(t)
}

// The organisation's condition is in the outer WHERE: a row the batch picked as A's, which another session moves to
// B while the deletion waits for its lock, is not deleted.
func TestDeleteOuterCondition(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	moved := uuid.New()
	d.exec(t, ids(`CREATE TABLE item (id uuid PRIMARY KEY, org_id uuid NOT NULL);
INSERT INTO item SELECT gen_random_uuid(), o FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o, generate_series(1, 5);
INSERT INTO item VALUES ('`+moved.String()+`', 'A_ID');`))
	m := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	mover := d.connect(t, "", "")
	tx, err := mover.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "UPDATE item SET org_id = $1 WHERE id = $2", orgB, moved); err != nil {
		t.Fatal(err)
	}
	c := d.connect(t, "", "")
	pid := c.PgConn().PID()
	type result struct {
		r   Report
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Sample: []uuid.UUID{orgB}})
		done <- result{r, err}
	}()
	// wait until the deletion waits for the moved row's lock, then let the move commit
	waiting := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !waiting; {
		_ = d.super.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = $1 AND wait_event_type = "+
			"'Lock' AND query LIKE 'DELETE%')", pid).Scan(&waiting)
		time.Sleep(20 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("the deletion never waited for the lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.err != nil || res.r.Result != ResultDeleted || res.r.Totals.Deleted != 5 || res.r.Tables[0].Counted != 6 {
		t.Fatalf("delete: %v %s", res.err, jsonText(res.r))
	}
	var org uuid.UUID
	if err := d.super.QueryRow(ctx, "SELECT org_id FROM item WHERE id = $1", moved).Scan(&org); err != nil || org != orgB {
		t.Fatalf("the moved row: %v %v", org, err)
	}
	var b int
	if err := d.super.QueryRow(ctx, "SELECT count(*) FROM item WHERE org_id = $1", orgB).Scan(&b); err != nil || b != 6 {
		t.Fatalf("B: %d %v", b, err)
	}
}

// The count guard: rows written for A while the deletion runs are allowed up to max(batch, count/100); beyond it the
// batch that would pass it is rolled back and the run stops.
func TestDeleteCountGuard(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE TABLE item (id serial PRIMARY KEY, org_id uuid NOT NULL);
INSERT INTO item (org_id) SELECT o FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o, generate_series(1, 10) ORDER BY random();`))
	b := d.checksum(t, "item", ids("org_id = 'B_ID'"))
	m := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	c := d.connect(t, "", "")
	wrote := false
	r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 5, Pause: -1, Progress: func(Report) error {
		if !wrote {
			wrote = true
			d.exec(t, ids("INSERT INTO item (org_id) SELECT 'A_ID' FROM generate_series(1, 20)"))
		}
		return nil
	}})
	// counted 10, allowance 5: three batches of 5, and the fourth is rolled back
	if err == nil || r.Result != ResultFailed || r.Error.Code != "count-guard" || r.Tables[0].Deleted != 15 {
		t.Fatalf("count guard: %v %s", err, jsonText(r))
	}
	var left int
	_ = d.super.QueryRow(ctx, "SELECT count(*) FROM item WHERE org_id = $1", orgA).Scan(&left)
	if left != 15 || d.checksum(t, "item", ids("org_id = 'B_ID'")) != b {
		t.Fatalf("A has %d rows left; B changed: %v", left, d.checksum(t, "item", ids("org_id = 'B_ID'")) != b)
	}
	// a writer within the allowance does not stop the run
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 5, Pause: -1})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 15 {
		t.Fatalf("afterwards: %v %s", err, jsonText(r))
	}

	// kept rows are no part of the guard's measure: 30 rows counted, 25 of them kept, so 5 to delete and 5 allowed
	d.exec(t, ids(`CREATE TABLE note (id serial PRIMARY KEY, org_id uuid NOT NULL, kind text);
INSERT INTO note (org_id, kind) SELECT 'A_ID', CASE WHEN g <= 25 THEN 'legal' END FROM generate_series(1, 30) g;`))
	mk := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"},
		{"name": "note", "column": "org_id", "keep": {"column": "kind", "in": ["legal"]}}]}`)
	wrote = false
	r, err = compile(t, d.super, mk, LoginOwner).Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 5, Pause: -1,
		Progress: func(Report) error {
			if !wrote {
				wrote = true
				d.exec(t, ids("INSERT INTO note (org_id) SELECT 'A_ID' FROM generate_series(1, 40)"))
			}
			return nil
		}})
	note := r.Tables[slices.IndexFunc(r.Tables, func(tr TableReport) bool { return tr.Table == "public.note" })]
	if err == nil || r.Error == nil || r.Error.Code != "count-guard" || note.Deleted != 10 || note.Kept != 25 {
		t.Fatalf("count guard with kept rows: %v %s", err, jsonText(r))
	}
	var kept int
	_ = d.super.QueryRow(ctx, "SELECT count(*) FROM note WHERE kind = 'legal'").Scan(&kept)
	if kept != 25 {
		t.Fatalf("%d kept rows left, want 25", kept)
	}
}

// Foreign keys a deletion could follow out of the organisation's rows: a cascade from a row of another organisation
// is refused before anything is deleted; a cascade the declared link or the organisation's own rows explain is
// deleted and counted; a cascade into Matura's people is refused by the plan; a key without an action stops the run
// with the constraint's name and no value of the row.
func TestDeleteCascades(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE TABLE doc (id uuid PRIMARY KEY, org_id uuid NOT NULL);
CREATE TABLE ref (id uuid PRIMARY KEY, org_id uuid NOT NULL, doc_id uuid REFERENCES doc(id) ON DELETE CASCADE);
CREATE TABLE node (id uuid PRIMARY KEY, org_id uuid NOT NULL, up uuid REFERENCES node(id) ON DELETE CASCADE);
INSERT INTO doc SELECT gen_random_uuid(), o FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o, generate_series(1, 3);
INSERT INTO ref SELECT gen_random_uuid(), org_id, id FROM doc;
WITH r AS (INSERT INTO node SELECT gen_random_uuid(), o, NULL FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o RETURNING id, org_id)
INSERT INTO node SELECT gen_random_uuid(), org_id, id FROM r, generate_series(1, 3);`))
	m := mapOf(t, `{"tables": [{"name": "doc", "column": "org_id"}, {"name": "ref", "column": "org_id"},
		{"name": "node", "column": "org_id"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	cascades := findings(p, FindCascade)
	if len(cascades) != 2 || !p.CanDelete() {
		t.Fatalf("findings: %s", jsonText(p.Findings))
	}
	// a row of B pointing at a document of A: deleting the document would delete B's row
	d.exec(t, ids(`INSERT INTO ref SELECT gen_random_uuid(), 'B_ID', id FROM doc WHERE org_id = 'A_ID' LIMIT 1`))
	o := newOracle(t, d, map[string]string{"doc": ids("org_id = 'A_ID'"), "ref": ids("org_id = 'A_ID'"),
		"node": ids("org_id = 'A_ID'")})
	c := d.connect(t, "", "")
	r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1})
	if err == nil || r.Error.Code != "cross-reference" || r.Error.Table != "public.ref" || r.Error.Constraint == "" ||
		r.Totals.Deleted != 0 {
		t.Fatalf("cross reference: %v %s", err, jsonText(r))
	}
	o.unchanged(t)
	if dry, err := p.DryRun(ctx, c, orgA, Options{}); err == nil || dry.Error.Code != "cross-reference" {
		t.Fatalf("dry run: %v %s", err, jsonText(dry))
	}
	// without it: A's documents, references and tree are deleted, B's are not
	d.exec(t, ids(`DELETE FROM ref WHERE org_id = 'B_ID' AND doc_id IN (SELECT id FROM doc WHERE org_id = 'A_ID')`))
	o = newOracle(t, d, o.gone)
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Batch: 2})
	if err != nil || r.Result != ResultDeleted || r.Totals.Remaining != 0 {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o.untouched(t)

	// under forced row-level security the login cannot see what a cascade could reach: the plan refuses
	d.exec(t, `ALTER TABLE ref ENABLE ROW LEVEL SECURITY; ALTER TABLE ref FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON ref USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid);`)
	ms := mapOf(t, `{"session": {"app.tenant": "{tenant_id}"}, "tables": [{"name": "doc", "column": "org_id"},
		{"name": "ref", "column": "org_id"}, {"name": "node", "column": "org_id"}]}`)
	role := d.deleteRole(t, ms)
	cr := d.connect(t, role, "pw")
	if pr := compile(t, cr, ms, LoginDelete); pr.CanDelete() || !slices.ContainsFunc(findings(pr, FindCascade),
		func(f Finding) bool { return f.Table == "public.ref" && f.Deleting == EffectFails }) {
		t.Fatalf("a cascade the login cannot see: %s", jsonText(pr.Findings))
	}

	// a key with no action from B's row: the database refuses the delete, and the report names the constraint and
	// keeps no value of the row
	d2 := newTestDB(t)
	d2.exec(t, ids(`CREATE TABLE person (email text PRIMARY KEY, org_id uuid NOT NULL);
CREATE TABLE mention (id serial PRIMARY KEY, org_id uuid NOT NULL, email text CONSTRAINT mention_email REFERENCES person(email));
INSERT INTO person VALUES ('alice@example.test', 'A_ID'), ('bob@example.test', 'B_ID');
INSERT INTO mention (org_id, email) VALUES ('B_ID', 'alice@example.test'), ('A_ID', 'alice@example.test');`))
	o2 := newOracle(t, d2, map[string]string{"person": "false", "mention": ids("org_id = 'A_ID'")})
	m2 := mapOf(t, `{"tables": [{"name": "person", "column": "org_id"}, {"name": "mention", "column": "org_id"}]}`)
	r, err = compile(t, d2.super, m2, LoginOwner).Delete(ctx, d2.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1})
	if err == nil || r.Error.Code != "sqlstate" || r.Error.SQLState != "23503" || r.Error.Table != "public.person" ||
		r.Error.Constraint != "mention_email" || strings.Contains(jsonText(r), "alice") {
		t.Fatalf("a key from B's row: %v %s", err, jsonText(r))
	}
	// what was deleted stays deleted (A's mention), and nothing else changed
	o2.untouched(t)

	// a cascade into Matura's people from a table of the app
	d3 := newTestDB(t)
	contract, _ := os.ReadFile("../../docs/contract/sql/postgres.sql")
	d3.exec(t, string(contract))
	d3.exec(t, `CREATE TABLE item (id int PRIMARY KEY, org_id uuid NOT NULL);
CREATE TABLE profile (user_id uuid PRIMARY KEY REFERENCES matura_user(id) ON DELETE CASCADE);`)
	m3 := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"}], "shared": [{"name": "profile", "reason": "r"}]}`)
	p3 := compile(t, d3.super, m3, LoginOwner)
	if p3.CanDelete() || len(findings(p3, FindCascade)) != 1 || findings(p3, FindCascade)[0].Table != "public.profile" {
		t.Fatalf("a cascade into matura_user: %s", jsonText(p3.Findings))
	}

	// a cascade that would take the rows keep leaves: the plan refuses, whatever the link
	d4 := newTestDB(t)
	d4.exec(t, ids(`CREATE TABLE doc (id uuid PRIMARY KEY, org_id uuid NOT NULL);
CREATE TABLE log (id serial PRIMARY KEY, kind text, doc_id uuid NOT NULL REFERENCES doc(id) ON DELETE CASCADE);
INSERT INTO doc SELECT gen_random_uuid(), o FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o;
INSERT INTO log (kind, doc_id) SELECT k, id FROM doc, unnest(ARRAY['legal', 'other']) k;`))
	o4 := newOracle(t, d4, map[string]string{"doc": ids("org_id = 'A_ID'"),
		"log": ids("doc_id IN (SELECT id FROM doc WHERE org_id = 'A_ID')")})
	m4 := mapOf(t, `{"tables": [{"name": "doc", "column": "org_id"},
		{"name": "log", "column": "doc_id", "parent": "doc", "keep": {"column": "kind", "in": ["legal"]}}]}`)
	p4 := compile(t, d4.super, m4, LoginOwner)
	if p4.CanDelete() || !slices.ContainsFunc(findings(p4, FindCascade), func(f Finding) bool {
		return f.Table == "public.log" && f.Deleting == EffectFails
	}) {
		t.Fatalf("a cascade over kept rows: %s", jsonText(p4.Findings))
	}
	if r, err := p4.Delete(ctx, d4.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err == nil || r.Error.Code != "plan" {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o4.unchanged(t)
}

// The people a deletion removes are those no other organisation has. Two ways a deletion could take a person, or a
// membership, of another organisation with them are refused by the plan: a key from Matura's own memberships to the
// people that cascades, and row-level security that hides other organisations' memberships from the login.
func TestDeletePeopleOfOtherOrganisations(t *testing.T) {
	ctx := context.Background()
	contract, err := os.ReadFile("../../docs/contract/sql/postgres.sql")
	if err != nil {
		t.Fatal(err)
	}
	people := ids(`CREATE TABLE item (id int PRIMARY KEY, org_id uuid NOT NULL);
INSERT INTO item VALUES (1, 'A_ID'), (2, 'B_ID');
INSERT INTO matura_tenant VALUES ('A_ID', 'a', 'A', 'company', 'deleting', NULL, 'shared', 1, now()),
	('B_ID', 'b', 'B', 'company', 'active', NULL, 'shared', 1, now());
INSERT INTO matura_user VALUES ('00000000-0000-4000-8000-000000000001', 'only-a@example.test', true, NULL, NULL, NULL,
	'human', 'active', 1, now()),
	('00000000-0000-4000-8000-000000000002', 'both@example.test', true, NULL, NULL, NULL, 'human', 'active', 1, now());
INSERT INTO matura_membership VALUES ('A_ID', '00000000-0000-4000-8000-000000000001', 'owner', 'active', now(), 1, now()),
	('A_ID', '00000000-0000-4000-8000-000000000002', 'member', 'active', now(), 1, now()),
	('B_ID', '00000000-0000-4000-8000-000000000002', 'owner', 'active', now(), 1, now());`)
	gone := map[string]string{"item": ids("org_id = 'A_ID'"), "matura_membership": ids("tenant_id = 'A_ID'"),
		"matura_user": "id = '00000000-0000-4000-8000-000000000001'"}

	// a cascading key from memberships to people
	d := newTestDB(t)
	d.exec(t, string(contract))
	d.exec(t, people)
	d.exec(t, `ALTER TABLE matura_membership ADD CONSTRAINT member_person FOREIGN KEY (user_id) REFERENCES matura_user(id)
	ON DELETE CASCADE`)
	m := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"}]}`)
	o := newOracle(t, d, gone)
	p := compile(t, d.super, m, LoginOwner)
	if p.CanDelete() || !slices.ContainsFunc(findings(p, FindCascade), func(f Finding) bool {
		return f.Table == "public.matura_membership" && f.Deleting == EffectFails
	}) {
		t.Fatalf("a cascade from memberships to people: %s", jsonText(p.Findings))
	}
	if r, err := p.Delete(ctx, d.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err == nil || r.Error.Code != "plan" {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o.unchanged(t)

	// row-level security on memberships, for a login it applies to: the login sees A's memberships only, so every
	// member of A would look like a person of A alone
	d2 := newTestDB(t)
	d2.exec(t, string(contract))
	d2.exec(t, people)
	ms := mapOf(t, `{"session": {"app.tenant": "{tenant_id}"}, "tables": [{"name": "item", "column": "org_id"}]}`)
	role := d2.deleteRole(t, ms)
	c := d2.connect(t, role, "pw")
	if pr := compile(t, c, ms, LoginDelete); !pr.CanDelete() {
		t.Fatalf("without row-level security on memberships: %s", jsonText(pr.Findings))
	}
	d2.exec(t, `ALTER TABLE matura_membership ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON matura_membership USING (tenant_id = nullif(current_setting('app.tenant', true), '')::uuid);`)
	o2 := newOracle(t, d2, gone)
	pr := compile(t, c, ms, LoginDelete)
	if pr.CanDelete() || !slices.ContainsFunc(findings(pr, FindNoPrivilege), func(f Finding) bool {
		return f.Table == "public.matura_membership" && f.Deleting == EffectFails && f.Counting != EffectFails
	}) {
		t.Fatalf("memberships under row-level security: %s", jsonText(pr.Findings))
	}
	if r, err := pr.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err == nil || r.Error.Code != "plan" {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o2.unchanged(t)
	// the owner, whom the policy does not apply to, deletes A's memberships and the person only A has
	po := compile(t, d2.super, ms, LoginOwner)
	if r, err := po.Delete(ctx, d2.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err != nil || r.Result != ResultDeleted {
		t.Fatalf("the owner: %v %s", err, jsonText(r))
	}
	o2.untouched(t)

	// row-level security on workspaces (or role grants) for the deleting login: a zero there proves nothing, so the
	// plan stops deleting; counting is not affected (W5 review, finding 6; W7)
	d3 := newTestDB(t)
	d3.exec(t, string(contract))
	d3.exec(t, people)
	role3 := d3.deleteRole(t, ms)
	c3 := d3.connect(t, role3, "pw")
	d3.exec(t, `ALTER TABLE matura_workspace ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON matura_workspace USING (tenant_id = nullif(current_setting('app.other', true), '')::uuid);`)
	o3 := newOracle(t, d3, gone)
	pw := compile(t, c3, ms, LoginDelete)
	if pw.CanDelete() || !pw.CanCount() || !slices.ContainsFunc(findings(pw, FindNoPrivilege), func(f Finding) bool {
		return f.Table == "public.matura_workspace" && f.Deleting == EffectFails && f.Counting != EffectFails
	}) {
		t.Fatalf("workspaces under row-level security: %s", jsonText(pw.Findings))
	}
	if r, err := pw.Delete(ctx, c3, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err == nil || r.Error.Code != "plan" {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o3.unchanged(t)
}

// Names that need quoting in every position, now deleted from.
func TestDeleteNamesThatNeedQuoting(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE SCHEMA "My Schema";
CREATE TABLE "My Schema"."Order" ("Order Id" uuid PRIMARY KEY, "Org Id" text NOT NULL, "user" text);
CREATE TABLE "My Schema"."x; DROP TABLE y" ("select" uuid PRIMARY KEY, "user" uuid NOT NULL REFERENCES "My Schema"."Order"("Order Id"));
CREATE TABLE "My Schema".y (id int);
CREATE TABLE "My Schema"."tête" ("from" text NOT NULL);
INSERT INTO "My Schema"."Order" SELECT gen_random_uuid(), o, u FROM unnest(ARRAY['A_ID', 'B_ID']) o,
	unnest(ARRAY['u', 'keep me', NULL]) u ORDER BY random();
INSERT INTO "My Schema"."x; DROP TABLE y" SELECT gen_random_uuid(), "Order Id" FROM "My Schema"."Order", generate_series(1, 2);
INSERT INTO "My Schema"."tête" SELECT v FROM unnest(ARRAY['t:A_ID', 't:A_ID/1', 't:A_ID/1/2', 't:A_IDx', 't:B_ID', 't:B_ID/1']) v;`))
	m := mapOf(t, `{"schema": "My Schema", "tenant": {"type": "text"}, "delete": {"by": "matura", "batch": 100}, "tables": [
		{"name": "Order", "column": "Org Id", "keep": {"column": "user", "in": ["keep me"]}},
		{"name": "x; DROP TABLE y", "column": "user", "parent": "Order", "parent_column": "Order Id"},
		{"name": "tête", "column": "from", "starts_with": {"before": "t:", "separator": "/"}}
	], "shared": [{"name": "y", "reason": "a table whose name a statement above tried to drop"}]}`)
	o := newOracle(t, d, map[string]string{
		`"My Schema"."Order"`:           ids(`"Org Id" = 'A_ID' AND "user" IS DISTINCT FROM 'keep me'`),
		`"My Schema"."x; DROP TABLE y"`: ids(`"user" IN (SELECT "Order Id" FROM "My Schema"."Order" WHERE "Org Id" = 'A_ID')`),
		`"My Schema"."tête"`:            ids(`split_part("from", '/', 1) = 't:A_ID'`),
		`"My Schema".y`:                 "false",
	})
	role := d.deleteRole(t, m)
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	if !p.CanDelete() {
		t.Fatalf("%s", jsonText(p.Findings))
	}
	r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: -1, Proven: true})
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 2+6+3 || r.Totals.Kept != 1 {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	o.untouched(t)
}

// A table of a million rows, a quarter of them A's, and a child table through a parent link: deleted in batches,
// stopped at a random batch and resumed, with B's rows unchanged by checksum. MATURA_DATAMAP_ROWS changes the size.
func TestDeleteMillionRows(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rows := 1_000_000
	if v, err := strconv.Atoi(os.Getenv("MATURA_DATAMAP_ROWS")); err == nil && v > 0 {
		rows = v
	}
	d := newTestDB(t)
	ctx := context.Background()
	start := time.Now()
	d.exec(t, `CREATE TABLE big (id bigint PRIMARY KEY, org_id uuid NOT NULL, payload text);
CREATE TABLE big_child (id bigint PRIMARY KEY, big_id bigint NOT NULL REFERENCES big(id));
INSERT INTO big SELECT g, CASE WHEN g % 4 = 0 THEN '`+orgA.String()+`'::uuid
	ELSE ('6b1f0e1a-0000-4000-8000-' || lpad((g % 4)::text, 12, '0'))::uuid END, repeat('x', 40)
	FROM generate_series(1, `+strconv.Itoa(rows)+`) g;
INSERT INTO big_child SELECT g, g FROM generate_series(1, `+strconv.Itoa(rows)+`) g WHERE g % 5 = 0;
CREATE INDEX big_org ON big (org_id); CREATE INDEX big_child_big ON big_child (big_id);
ANALYZE big; ANALYZE big_child;`)
	t.Logf("%d rows written in %s", rows, time.Since(start).Round(time.Millisecond))
	o := newOracle(t, d, map[string]string{"big": "org_id = '" + orgA.String() + "'",
		"big_child": "big_id IN (SELECT id FROM big WHERE org_id = '" + orgA.String() + "')"})
	m := mapOf(t, `{"delete": {"by": "matura", "batch": 10000}, "tables": [{"name": "big", "column": "org_id"},
		{"name": "big_child", "column": "big_id", "parent": "big"}]}`)
	role := d.deleteRole(t, m)
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)

	stopAt := 3 + rand.IntN(20)
	cctx, cancel := context.WithCancel(ctx)
	n := 0
	start = time.Now()
	r, err := p.Delete(cctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: time.Millisecond, Progress: func(Report) error {
		if n++; n == stopAt {
			cancel()
		}
		return nil
	}})
	cancel()
	if err == nil || r.Error.Code != "interrupted" {
		t.Fatalf("stopped: %v %s", err, jsonText(r))
	}
	first := r.Totals.Deleted
	t.Logf("stopped after %d batches, %d rows, in %s", n, first, time.Since(start).Round(time.Millisecond))
	start = time.Now()
	r, err = p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Pause: time.Millisecond})
	if err != nil || r.Result != ResultDeleted {
		t.Fatalf("resumed: %v %s", err, jsonText(r))
	}
	for _, tr := range r.Tables {
		t.Logf("%s: %d rows in %d batches, %d ms", tr.Table, tr.Deleted, tr.Batches, tr.MS)
	}
	t.Logf("resumed run: %s", time.Since(start).Round(time.Millisecond))
	if first+r.Totals.Deleted != o.count["big"]+o.count["big_child"] {
		t.Fatalf("deleted %d + %d, want %d", first, r.Totals.Deleted, o.count["big"]+o.count["big_child"])
	}
	o.untouched(t)
}
