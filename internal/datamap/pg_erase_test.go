// SPDX-License-Identifier: Apache-2.0

package datamap

// Tests of erasing a person (ADR 0012 §23, package W11) against a real Postgres; skipped without
// MATURA_TEST_DATABASE_URL. Whatever an erasure does, the rows of other people, the same person's rows in another
// organisation, and every row the map does not mark are byte for byte what they were, by checksums this file computes
// with its own SQL.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// eraseSchema is an app with its own table of people (app_user, whose matura_sub holds Matura's user id), rows a person
// owns alone (tokens, conversations), rows others use that only forget the person (a project's created_by, a
// comment's author name), an audit log that refers to people without a mark, and forced row-level security.
const eraseSchema = `
CREATE TABLE organization (id text PRIMARY KEY, name text NOT NULL);
CREATE TABLE app_user (id uuid PRIMARY KEY, matura_sub text UNIQUE, email text, display_name text);
CREATE TABLE project (id uuid PRIMARY KEY, org_id text NOT NULL REFERENCES organization(id), name text,
	created_by uuid REFERENCES app_user(id));
CREATE INDEX project_org ON project (org_id);
CREATE TABLE personal_token (id uuid PRIMARY KEY, org_id text NOT NULL, user_id uuid NOT NULL REFERENCES app_user(id),
	secret text);
CREATE TABLE conversation (id uuid PRIMARY KEY, project_id uuid NOT NULL REFERENCES project(id),
	user_id uuid REFERENCES app_user(id), title text);
CREATE TABLE comment (id bigserial PRIMARY KEY, project_id uuid NOT NULL REFERENCES project(id),
	author uuid REFERENCES app_user(id), author_name text, body text);
CREATE TABLE audit_log (id bigserial PRIMARY KEY, org_id text, actor uuid REFERENCES app_user(id), action text);
ALTER TABLE project ENABLE ROW LEVEL SECURITY; ALTER TABLE project FORCE ROW LEVEL SECURITY;
ALTER TABLE personal_token ENABLE ROW LEVEL SECURITY; ALTER TABLE personal_token FORCE ROW LEVEL SECURITY;
ALTER TABLE conversation ENABLE ROW LEVEL SECURITY; ALTER TABLE conversation FORCE ROW LEVEL SECURITY;
ALTER TABLE comment ENABLE ROW LEVEL SECURITY; ALTER TABLE comment FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON project USING (org_id = current_setting('matura.tenant_id', true));
CREATE POLICY tenant ON personal_token USING (org_id = current_setting('matura.tenant_id', true));
CREATE POLICY tenant ON conversation USING (EXISTS (SELECT 1 FROM project p WHERE p.id = conversation.project_id));
CREATE POLICY tenant ON comment USING (EXISTS (SELECT 1 FROM project p WHERE p.id = comment.project_id));
`

// eraseMap is the map of eraseSchema.
const eraseMap = `{
  "tenant": {"type": "text"},
  "session": {"matura.tenant_id": "{tenant_id}"},
  "protection": "rls",
  "people": {"table": "app_user", "column": "id", "matura_id": "matura_sub", "type": "text"},
  "tables": [
    {"name": "project", "column": "org_id", "person": {"column": "created_by", "erase": "clear", "clear": ["created_by"]}},
    {"name": "personal_token", "column": "org_id", "person": {"column": "user_id", "erase": "delete"}},
    {"name": "conversation", "column": "project_id", "parent": "project",
     "person": {"column": "user_id", "erase": "delete"}},
    {"name": "comment", "column": "project_id", "parent": "project",
     "person": {"column": "author", "erase": "clear", "clear": ["author_name"]}},
    {"name": "audit_log", "column": "org_id", "protection": "app", "reason": "an append-only log"}
  ],
  "shared": [
    {"name": "organization", "column": "id", "reason": "tombstone"},
    {"name": "app_user", "reason": "people", "person": {"column": "id", "erase": "clear", "clear": ["email", "display_name"]}}
  ]
}`

var (
	personA = uuid.MustParse("0192b7a4-0000-4000-8000-0000000000a1") // Matura's ids of three people
	personB = uuid.MustParse("0192b7a4-0000-4000-8000-0000000000b1")
	personC = uuid.MustParse("0192b7a4-0000-4000-8000-0000000000c1") // holds nothing in the app
	orgD    = uuid.MustParse("6b1f0e1a-0000-4000-8000-00000000000d") // holds nothing in the app
)

// eraseSeed: person A (the app's UID_A) works in organisations A and B, person B (UID_B) in both too, and someone the
// app knows without a Matura id (UID_C) writes comments; rows of the two organisations lie mixed on disk.
const eraseSeed = `
INSERT INTO organization VALUES ('A_ID', 'A'), ('B_ID', 'B');
INSERT INTO app_user VALUES ('UID_A', 'PID_A', 'alice@example.test', 'Alice'),
	('UID_B', 'PID_B', 'bob@example.test', 'Bob'), ('UID_C', NULL, 'carol@example.test', 'Carol');
INSERT INTO project SELECT gen_random_uuid(), x.o, 'p', x.u::uuid FROM (VALUES ('A_ID', 'UID_A'), ('A_ID', 'UID_A'),
	('A_ID', 'UID_B'), ('B_ID', 'UID_A'), ('B_ID', 'UID_B')) x(o, u) ORDER BY random();
INSERT INTO personal_token SELECT gen_random_uuid(), x.o, x.u::uuid, 's' FROM (VALUES ('A_ID', 'UID_A'),
	('A_ID', 'UID_A'), ('A_ID', 'UID_A'), ('A_ID', 'UID_B'), ('A_ID', 'UID_B'), ('B_ID', 'UID_A'), ('B_ID', 'UID_A'),
	('B_ID', 'UID_B')) x(o, u) ORDER BY random();
INSERT INTO conversation SELECT gen_random_uuid(), p.id, u::uuid, 't' FROM project p,
	unnest(ARRAY['UID_A', 'UID_A', 'UID_B']) u ORDER BY random();
INSERT INTO comment (project_id, author, author_name, body) SELECT p.id, x.u::uuid, x.n, 'Alice said so' FROM project p,
	(VALUES ('UID_A', 'Alice'), ('UID_A', 'Alice'), ('UID_B', 'Bob'), ('UID_C', 'Carol')) x(u, n) ORDER BY random();
INSERT INTO audit_log (org_id, actor, action) VALUES ('A_ID', 'UID_A', 'create'), ('A_ID', 'UID_B', 'create'),
	('B_ID', 'UID_A', 'create'), (NULL, NULL, 'boot');
`

const (
	uidA = "aaaaaaaa-0000-4000-8000-000000000001"
	uidB = "aaaaaaaa-0000-4000-8000-000000000002"
	uidC = "aaaaaaaa-0000-4000-8000-000000000003"
)

func eraseIDs(s string) string {
	return strings.NewReplacer("A_ID", orgA.String(), "B_ID", orgB.String(), "UID_A", uidA, "UID_B", uidB,
		"UID_C", uidC, "PID_A", personA.String(), "PID_B", personB.String()).Replace(s)
}

// eraseTables are the tables of eraseSchema.
var eraseTables = []string{"public.organization", "public.app_user", "public.project", "public.personal_token",
	"public.conversation", "public.comment", "public.audit_log"}

// erasing is what erasing one person in one organisation must change in eraseSeed's database, written without the
// engine's statements: per table the rows, and the columns that must be null afterwards ("" for rows to delete).
type erasing struct {
	d       *testDB
	rows    map[string][]string // table: ids of the rows to change
	clear   map[string]string   // table: columns that must be null in those rows; absent: the rows are deleted
	before  map[string]string   // table: checksum of every other row
	changes int64
}

func newErasing(t *testing.T, d *testDB, org uuid.UUID, uid string) *erasing {
	t.Helper()
	inOrg := "project_id IN (SELECT id FROM project WHERE org_id = '" + org.String() + "')"
	conds := map[string]string{
		"public.project":        "org_id = '" + org.String() + "' AND created_by = '" + uid + "'",
		"public.personal_token": "org_id = '" + org.String() + "' AND user_id = '" + uid + "'",
		"public.conversation":   inOrg + " AND user_id = '" + uid + "'",
		"public.comment":        inOrg + " AND author = '" + uid + "' AND author_name IS NOT NULL",
		"public.app_user":       "id = '" + uid + "' AND (email IS NOT NULL OR display_name IS NOT NULL)",
		"public.organization":   "false",
		"public.audit_log":      "false",
	}
	e := &erasing{d: d, rows: map[string][]string{}, before: map[string]string{},
		clear: map[string]string{"public.project": "created_by", "public.comment": "author_name",
			"public.app_user": "email, display_name"}}
	for _, table := range eraseTables {
		rows, err := d.super.Query(context.Background(), "SELECT id::text FROM "+table+" WHERE "+conds[table])
		if err != nil {
			t.Fatal(err)
		}
		e.rows[table], err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		e.changes += int64(len(e.rows[table]))
		e.before[table] = d.checksum(t, table, e.others(table))
	}
	return e
}

// others is the condition of the rows of a table the erasure must leave as they are.
func (e *erasing) others(table string) string {
	if len(e.rows[table]) == 0 {
		return "true"
	}
	return "NOT (id::text = ANY ('{" + strings.Join(e.rows[table], ",") + "}'::text[]))"
}

// done says that the rows were changed as they must be, and that every other row is byte for byte what it was.
func (e *erasing) done(t *testing.T) {
	t.Helper()
	for _, table := range eraseTables {
		if got := e.d.checksum(t, table, e.others(table)); got != e.before[table] {
			t.Errorf("%s: rows that had to stay changed: %s, were %s", table, got, e.before[table])
		}
		if len(e.rows[table]) == 0 {
			continue
		}
		in := "id::text = ANY ('{" + strings.Join(e.rows[table], ",") + "}'::text[])"
		var n, set int64
		cols, cleared := e.clear[table]
		test := "false"
		if cleared {
			test = "coalesce(" + cols + ") IS NOT NULL"
		}
		if err := e.d.super.QueryRow(context.Background(), "SELECT count(*), count(*) FILTER (WHERE "+test+") FROM "+
			table+" WHERE "+in).Scan(&n, &set); err != nil {
			t.Fatal(err)
		}
		switch {
		case !cleared && n != 0:
			t.Errorf("%s: %d of the person's rows are still there", table, n)
		case cleared && (n != int64(len(e.rows[table])) || set != 0):
			t.Errorf("%s: %d of %d rows left, %d still hold a value to clear", table, n, len(e.rows[table]), set)
		}
	}
}

// untouched says that nothing changed at all (a refusal, a dry run).
func (e *erasing) untouched(t *testing.T) {
	t.Helper()
	for _, table := range eraseTables {
		if got, want := e.d.checksum(t, table, "true"), e.d.checksum(t, table, "true"); got != want {
			t.Fatal("checksum is not stable")
		}
		in := "id::text = ANY ('{" + strings.Join(e.rows[table], ",") + "}'::text[])"
		var n int64
		_ = e.d.super.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE "+in).Scan(&n)
		if got := e.d.checksum(t, table, e.others(table)); got != e.before[table] || n != int64(len(e.rows[table])) {
			t.Errorf("%s changed", table)
		}
	}
}

// setupErase makes eraseSchema with eraseSeed's rows, logs every write, and returns the map and a delete login made
// from Plan.Grants.
func setupErase(t *testing.T) (*testDB, Map, string) {
	t.Helper()
	d := newTestDB(t)
	d.exec(t, eraseSchema)
	d.exec(t, eraseIDs(eraseSeed))
	m := mapOf(t, eraseMap)
	role := d.deleteRole(t, m)
	d.logWrites(t, eraseTables...)
	return d, m, role
}

func reportOf(r Report) map[string][3]int64 {
	out := map[string][3]int64{}
	for _, tr := range r.Tables {
		out[strings.TrimPrefix(tr.Table, "public.")] = [3]int64{tr.Counted, tr.Deleted, tr.Cleared}
	}
	return out
}

func TestErasePersonExactly(t *testing.T) {
	d, m, role := setupErase(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	if !p.CanErase() {
		t.Fatalf("the delete login cannot erase: %s", jsonText(p.Findings))
	}
	// the order: children before parents, the table of people last
	var order []string
	for _, e := range p.Erase {
		order = append(order, e.Name+":"+e.Erase)
	}
	if strings.Join(order, " ") != "public.comment:clear public.conversation:delete public.personal_token:delete "+
		"public.project:clear public.app_user:clear" {
		t.Fatalf("order: %v", order)
	}
	// the audit log refers to people without a mark: said, not erased
	if f := findings(p, FindPersonUnmarked); len(f) != 1 || f[0].Table != "public.audit_log" || f[0].Column != "actor" ||
		f[0].Erasing != EffectNoted {
		t.Fatalf("person-unmarked: %s", jsonText(f))
	}

	e := newErasing(t, d, orgA, uidA)
	want := map[string][3]int64{"comment": {6, 0, 6}, "conversation": {6, 6, 0}, "personal_token": {3, 3, 0},
		"project": {2, 0, 2}, "app_user": {1, 0, 1}}
	if e.changes != 18 {
		t.Fatalf("the seed: %d rows to change", e.changes)
	}

	// the dry run counts and writes nothing
	dry, err := p.EraseDryRun(ctx, c, orgA, personA, Options{Runner: "cli"})
	if err != nil || dry.Result != ResultCounted || !dry.DryRun || dry.Kind != KindErase || dry.Totals.Counted != 18 {
		t.Fatalf("dry run: %v %s", err, jsonText(dry))
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("the dry run wrote: %v", w)
	}
	e.untouched(t)

	// the erasure, in batches of 2
	var progress []Report
	r, err := p.ErasePerson(ctx, c, orgA, personA, ConfirmErasing(orgA, personA), Options{Runner: "cli", Batch: 2,
		Pause: -1, Progress: func(r Report) error { progress = append(progress, r); return nil }})
	if err != nil || r.Result != ResultErased || r.Error != nil || r.Kind != KindErase || !r.Runner.Proven {
		t.Fatalf("erase: %v %s", err, jsonText(r))
	}
	e.done(t)
	for table, w := range want {
		if got := reportOf(r)[table]; got != w {
			t.Errorf("%s: counted, deleted, cleared %v, want %v", table, got, w)
		}
	}
	if r.Totals.Remaining != 0 || r.Totals.Deleted != 9 || r.Totals.Cleared != 9 || r.TenantID != orgA.String() ||
		strings.Contains(jsonText(r), personA.String()) || strings.Contains(jsonText(r), uidA) {
		t.Fatalf("report (and no person id in it): %s", jsonText(r))
	}
	if len(progress) == 0 || progress[len(progress)-1].Result != ResultRunning {
		t.Fatalf("progress: %d", len(progress))
	}
	// DELETE on the tables a person owns alone, UPDATE on the others, nothing else
	for _, w := range d.writes(t) {
		switch w {
		case "public.personal_token DELETE", "public.conversation DELETE", "public.project UPDATE",
			"public.comment UPDATE", "public.app_user UPDATE":
		default:
			t.Errorf("a write the erasure must not make: %s", w)
		}
	}
	// the delete login can update the cleared columns only
	for _, q := range []string{"UPDATE project SET name = 'x'", "UPDATE app_user SET matura_sub = NULL",
		"UPDATE comment SET body = NULL", "SELECT secret FROM personal_token"} {
		if _, err := c.Exec(ctx, q, pgx.QueryExecModeExec); err == nil || !strings.Contains(err.Error(), "42501") {
			t.Errorf("%s: want permission denied, got %v", q, err)
		}
	}

	// again: nothing left, nothing changed; the organisation's own rows show that the login sees the tables
	r, err = p.ErasePerson(ctx, c, orgA, personA, ConfirmErasing(orgA, personA), Options{Pause: -1})
	if err != nil || r.Result != ResultErased || r.Totals.Deleted+r.Totals.Cleared != 0 {
		t.Fatalf("again: %v %s", err, jsonText(r))
	}
	if known := func(f Finding) bool { return f.Code == FindPersonUnknown }; slices.ContainsFunc(r.Findings, known) {
		t.Fatalf("a person the app's table of people holds was reported as unknown: %s", jsonText(r.Findings))
	}
	e.done(t)

	// a person who holds nothing in the app is erased with nothing changed
	r, err = p.ErasePerson(ctx, c, orgA, personC, ConfirmErasing(orgA, personC), Options{Pause: -1})
	if err != nil || r.Result != ResultErased || r.Totals.Counted != 0 {
		t.Fatalf("a person with nothing: %v %s", err, jsonText(r))
	}
	// the app's table of people holds no row for them: the report says that nothing could be looked for by its id
	if i := slices.IndexFunc(r.Findings, func(f Finding) bool { return f.Code == FindPersonUnknown }); i < 0 ||
		r.Findings[i].Table != "public.app_user" || r.Findings[i].Erasing != EffectNoted ||
		strings.Contains(jsonText(r), personC.String()) {
		t.Fatalf("a person the app does not know: %s", jsonText(r))
	}
	if w := d.writes(t); len(w) != 0 {
		t.Fatalf("erasing nothing wrote: %v", w)
	}

	// the same person in organisation B: B's rows of person A go, B's rows of person B and A's rows stay; the
	// person's own row was cleared by the first run and is not counted again
	e2 := newErasing(t, d, orgB, uidA)
	r, err = p.ErasePerson(ctx, c, orgB, personA, ConfirmErasing(orgB, personA), Options{Pause: -1})
	if err != nil || r.Result != ResultErased {
		t.Fatalf("erase in B: %v %s", err, jsonText(r))
	}
	e2.done(t)
	if got := reportOf(r); got["personal_token"] != [3]int64{2, 2, 0} || got["conversation"] != [3]int64{4, 4, 0} ||
		got["project"] != [3]int64{1, 0, 1} || got["app_user"] != [3]int64{0, 0, 0} {
		t.Fatalf("erase in B: %v", got)
	}
	// person B is untouched everywhere
	var bobs int64
	if err := d.super.QueryRow(ctx, eraseIDs(`SELECT (SELECT count(*) FROM personal_token WHERE user_id = 'UID_B') +
		(SELECT count(*) FROM conversation WHERE user_id = 'UID_B') + (SELECT count(*) FROM comment
		WHERE author_name = 'Bob') + (SELECT count(*) FROM project WHERE created_by = 'UID_B') +
		(SELECT count(*) FROM app_user WHERE email = 'bob@example.test')`)).Scan(&bobs); err != nil || bobs != 3+5+5+2+1 {
		t.Fatalf("person B's rows: %d %v", bobs, err)
	}
}

// An erasure stopped half-way goes on when it is run again; what changed over the runs adds up to what there was.
func TestEraseStoppedAndResumed(t *testing.T) {
	d, m, role := setupErase(t)
	ctx := context.Background()
	e := newErasing(t, d, orgA, uidA)
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	total := int64(0)

	cctx, cancel := context.WithCancel(ctx)
	batches := 0
	r, err := p.ErasePerson(cctx, c, orgA, personA, ConfirmErasing(orgA, personA), Options{Batch: 1, Pause: -1,
		Progress: func(Report) error {
			if batches++; batches == 3 {
				cancel()
			}
			return nil
		}})
	cancel()
	if err == nil || r.Result != ResultFailed || r.Error.Code != "interrupted" || r.Totals.Deleted+r.Totals.Cleared != 3 {
		t.Fatalf("cancelled: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted + r.Totals.Cleared

	c2 := d.connect(t, role, "pw")
	r, err = p.ErasePerson(ctx, c2, orgA, personA, ConfirmErasing(orgA, personA), Options{Batch: 1,
		Pause: 30 * time.Millisecond, Budget: 80 * time.Millisecond})
	if !errors.Is(err, ErrUnfinished) || r.Result != ResultRunning || r.Error != nil {
		t.Fatalf("budget: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted + r.Totals.Cleared

	r, err = p.ErasePerson(ctx, c2, orgA, personA, ConfirmErasing(orgA, personA), Options{Pause: -1})
	if err != nil || r.Result != ResultErased {
		t.Fatalf("resumed: %v %s", err, jsonText(r))
	}
	total += r.Totals.Deleted + r.Totals.Cleared
	if total != e.changes {
		t.Fatalf("changed %d rows over the runs, want %d", total, e.changes)
	}
	e.done(t)
}

// Refusals happen before any statement that writes: no confirmation, another person or organisation, a check login,
// and every finding that stops an erasure.
func TestEraseRefusesBeforeWriting(t *testing.T) {
	d, m, role := setupErase(t)
	ctx := context.Background()
	e := newErasing(t, d, orgA, uidA)
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	try := func(name string, p *Plan, confirm Erasing, code string) {
		t.Helper()
		r, err := p.ErasePerson(ctx, c, orgA, personA, confirm, Options{Pause: -1})
		if err == nil || r.Result != ResultFailed || r.Error == nil || r.Error.Code != code ||
			r.Totals.Deleted+r.Totals.Cleared != 0 {
			t.Errorf("%s: %v %s", name, err, jsonText(r))
		}
		if w := d.writes(t); len(w) != 0 {
			t.Errorf("%s wrote: %v", name, w)
		}
	}
	try("no confirmation", p, Erasing{}, "confirmation")
	try("another person", p, ConfirmErasing(orgA, personB), "confirmation")
	try("another organisation", p, ConfirmErasing(orgB, personA), "confirmation")
	check := d.role(t, "")
	owner := compile(t, d.super, m, LoginOwner)
	g, _ := owner.Grants(PurposeCheck, "ROLE")
	d.grantRole(t, strings.ReplaceAll(g, `"ROLE"`, check))
	try("a check login", compile(t, d.connect(t, check, "pw"), m, LoginCheck), ConfirmErasing(orgA, personA), "login")

	// a map without person marks has nothing to erase by
	noMarks := m
	noMarks.People = nil
	noMarks.Tables = slices.Clone(m.Tables)
	for i := range noMarks.Tables {
		noMarks.Tables[i].Person = nil
	}
	noMarks.Shared = slices.Clone(m.Shared)
	for i := range noMarks.Shared {
		noMarks.Shared[i].Person = nil
	}
	try("no person mark", compile(t, c, noMarks, LoginDelete), ConfirmErasing(orgA, personA), "no-person-mark")

	// each finding that stops an erasure, made by changing the database, then put back
	for _, tc := range []struct {
		name, change, undo, code string
	}{
		{"a column to clear that is NOT NULL", "ALTER TABLE comment ALTER author_name SET NOT NULL",
			"ALTER TABLE comment ALTER author_name DROP NOT NULL", FindClearNotNull},
		{"a column to clear that others point at", "ALTER TABLE app_user ADD CONSTRAINT email_unique UNIQUE (email); " +
			"CREATE TABLE fan (n text REFERENCES app_user(email))",
			"DROP TABLE fan; ALTER TABLE app_user DROP CONSTRAINT email_unique", FindClearKey},
		{"a cascade into a table erased by deleting", "ALTER TABLE audit_log ADD COLUMN token_id uuid " +
			"REFERENCES personal_token(id) ON DELETE CASCADE", "ALTER TABLE audit_log DROP COLUMN token_id",
			FindEraseCascade},
		{"people that are not unique", "ALTER TABLE app_user DROP CONSTRAINT app_user_matura_sub_key",
			"ALTER TABLE app_user ADD CONSTRAINT app_user_matura_sub_key UNIQUE (matura_sub)", FindPeopleNotUnique},
		{"a person column of another type", "ALTER TABLE app_user ALTER matura_sub TYPE uuid USING matura_sub::uuid",
			"ALTER TABLE app_user ALTER matura_sub TYPE text", FindWrongType},
		{"no UPDATE on a column to clear", "REVOKE UPDATE (author_name) ON comment FROM " + role,
			"GRANT UPDATE (author_name) ON comment TO " + role, FindNoPrivilege},
		{"no DELETE on a table erased by deleting", "REVOKE DELETE ON personal_token FROM " + role,
			"GRANT DELETE ON personal_token TO " + role, FindNoPrivilege},
		{"row-level security on the table of people", "ALTER TABLE app_user ENABLE ROW LEVEL SECURITY; " +
			"ALTER TABLE app_user FORCE ROW LEVEL SECURITY",
			"ALTER TABLE app_user NO FORCE ROW LEVEL SECURITY; ALTER TABLE app_user DISABLE ROW LEVEL SECURITY",
			FindNoPrivilege},
	} {
		d.exec(t, tc.change)
		pp := compile(t, c, m, LoginDelete)
		if pp.CanErase() || !slices.ContainsFunc(pp.Findings, func(f Finding) bool {
			return f.Code == tc.code && f.Erasing == EffectFails
		}) {
			t.Errorf("%s: no %s finding: %s", tc.name, tc.code, jsonText(pp.Findings))
		}
		try(tc.name, pp, ConfirmErasing(orgA, personA), "plan")
		// a dry run still counts, and says why an erasure would stop
		if r, err := pp.EraseDryRun(ctx, c, orgA, personA, Options{}); err == nil || r.Error == nil ||
			r.Error.Code != "plan" {
			t.Errorf("%s: dry run: %v %s", tc.name, err, jsonText(r))
		}
		d.exec(t, tc.undo)
		_ = d.writes(t)
	}
	e.untouched(t)
	if !compile(t, c, m, LoginDelete).CanErase() {
		t.Fatal("the database was not put back")
	}
}

// Under forced row-level security a zero proves nothing: an organisation with no rows, or a map whose session settings
// do not satisfy the policies, is unproven, never erased; another live organisation's rows prove the login sees the
// tables.
func TestEraseUnprovenUnderForcedRLS(t *testing.T) {
	d, m, role := setupErase(t)
	ctx := context.Background()
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	r, err := p.ErasePerson(ctx, c, orgD, personB, ConfirmErasing(orgD, personB), Options{Pause: -1})
	if !errors.Is(err, ErrUnproven) || r.Result != ResultUnproven || len(r.Runner.Unproven) != 4 {
		t.Fatalf("an organisation with nothing: %v %s", err, jsonText(r))
	}
	r, err = p.ErasePerson(ctx, c, orgD, personB, ConfirmErasing(orgD, personB), Options{Pause: -1,
		Sample: []uuid.UUID{orgA}})
	if err != nil || r.Result != ResultErased || r.Tables[0].Proof != ProofOther {
		t.Fatalf("with A to look at: %v %s", err, jsonText(r))
	}
	// a wrong setting: the login sees nothing of anyone, and nothing can prove the zeros
	wrong := m
	wrong.Session = map[string]string{"matura.other": "{tenant_id}"}
	pw := compile(t, c, wrong, LoginDelete)
	r, err = pw.ErasePerson(ctx, c, orgA, personB, ConfirmErasing(orgA, personB), Options{Pause: -1,
		Sample: []uuid.UUID{orgB}})
	if !errors.Is(err, ErrUnproven) || r.Result != ResultUnproven {
		t.Fatalf("a wrong session setting: %v %s", err, jsonText(r))
	}
	// the policies hid the organisation's rows: only the person's own row of people, which no policy covers, changed
	var cleared int64
	for _, tr := range r.Tables {
		if tr.Table != "public.app_user" {
			cleared += tr.Deleted + tr.Cleared
		}
	}
	if cleared != 0 {
		t.Fatalf("rows changed through a wrong setting: %s", jsonText(r))
	}
}

// The person columns may hold Matura's user id itself (no table of people): the default.
func TestEraseByMaturasID(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE TABLE note (id serial PRIMARY KEY, org_id uuid NOT NULL, owner uuid NOT NULL, body text);
INSERT INTO note (org_id, owner, body) SELECT o, p, 'x' FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o,
	unnest(ARRAY['`+personA.String()+`', '`+personB.String()+`']::uuid[]) p, generate_series(1, 3);`))
	m := mapOf(t, `{"tables": [{"name": "note", "column": "org_id", "person": {"column": "owner", "erase": "delete"}}]}`)
	role := d.deleteRole(t, m)
	others := d.checksum(t, "note", "NOT (org_id = '"+orgA.String()+"' AND owner = '"+personA.String()+"')")
	c := d.connect(t, role, "pw")
	r, err := compile(t, c, m, LoginDelete).ErasePerson(ctx, c, orgA, personA, ConfirmErasing(orgA, personA),
		Options{Pause: -1})
	if err != nil || r.Result != ResultErased || r.Totals.Deleted != 3 {
		t.Fatalf("erase: %v %s", err, jsonText(r))
	}
	if got := d.checksum(t, "note", "true"); got != others {
		t.Fatalf("other rows changed: %s, were %s", got, others)
	}
	// a person column of another type than the people's is refused
	d.exec(t, "ALTER TABLE note ALTER owner TYPE text")
	if p := compile(t, c, m, LoginDelete); p.CanErase() || len(findings(p, FindWrongType)) != 1 {
		t.Fatalf("a text column for a uuid: %s", jsonText(p.Findings))
	}
}
