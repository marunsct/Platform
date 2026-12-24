// SPDX-License-Identifier: Apache-2.0

package datamap

// Tests of tables that keep their rows in several relations (partitions, inheritance children), of foreign keys that
// stop a deletion or an erasure, and of the counts of a deletion that goes on over several turns, against a real
// Postgres; skipped without MATURA_TEST_DATABASE_URL. Every one has rows of a second organisation, compared by
// checksum before and after.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// spreadSchema holds two tables without a key: parted, in two partitions, and base, with an inheritance child. The rows
// of A and B, and of two people, lie at the same positions in both parts.
const spreadSchema = `
CREATE TABLE parted (part int NOT NULL, org_id uuid NOT NULL, person uuid, name text, v int) PARTITION BY LIST (part);
CREATE TABLE parted_1 PARTITION OF parted FOR VALUES IN (1);
CREATE TABLE parted_2 PARTITION OF parted FOR VALUES IN (2);
CREATE TABLE base (part int NOT NULL, org_id uuid NOT NULL, person uuid, name text, v int);
CREATE TABLE base_kid () INHERITS (base);
INSERT INTO parted SELECT part, o, p, 'n', g FROM generate_series(1, 5) g, unnest(ARRAY[1, 2]) part,
	unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o, unnest(ARRAY['PID_A', 'PID_B']::uuid[]) p ORDER BY g, o, p, part;
INSERT INTO base SELECT * FROM parted_1;
INSERT INTO base_kid SELECT * FROM parted_2;`

func TestDeleteKeylessTablesInSeveralParts(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, eraseIDs(spreadSchema))
	m := mapOf(t, `{"tables": [{"name": "parted", "column": "org_id"}, {"name": "base", "column": "org_id"},
		{"name": "base_kid", "column": "org_id"}]}`)
	a := ids("org_id = 'A_ID'")
	o := newOracle(t, d, map[string]string{"parted": a, "base": a, "base_kid": a})
	if o.count["parted"] != 20 || o.count["base"] != 20 || o.count["base_kid"] != 10 {
		t.Fatalf("seed: %v", o.count)
	}
	role := d.deleteRole(t, m)
	c := d.connect(t, role, "pw")
	r, err := compile(t, c, m, LoginDelete).Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 3, Pause: -1})
	if err != nil || r.Result != ResultDeleted || r.Totals.Remaining != 0 {
		t.Fatalf("delete: %v %s", err, jsonText(r))
	}
	for _, tr := range r.Tables {
		if tr.Table == "public.parted" && (tr.Deleted != 20 || tr.Batches != 7) {
			t.Errorf("parted: %s", jsonText(tr))
		}
	}
	o.untouched(t)
	if n := o.d.checksum(t, "parted", ids("org_id = 'B_ID'")); !strings.HasPrefix(n, "20 rows") {
		t.Fatalf("B has %s", n)
	}
}

func TestEraseKeylessTablesInSeveralParts(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, eraseIDs(spreadSchema))
	m := mapOf(t, `{"tables": [
		{"name": "parted", "column": "org_id", "person": {"column": "person", "erase": "delete"}},
		{"name": "base", "column": "org_id", "person": {"column": "person", "erase": "clear", "clear": ["name"]}},
		{"name": "base_kid", "column": "org_id",
			"person": {"column": "person", "erase": "clear", "clear": ["name"]}}]}`)
	mine := eraseIDs("org_id = 'A_ID' AND person = 'PID_A'")
	parted := d.checksum(t, "parted", "NOT ("+mine+")")
	base := d.checksum(t, "base", "NOT ("+mine+")")
	if !strings.HasPrefix(parted, "30 rows") || !strings.HasPrefix(base, "30 rows") {
		t.Fatalf("seed: %s, %s", parted, base)
	}
	role := d.deleteRole(t, m)
	c := d.connect(t, role, "pw")
	r, err := compile(t, c, m, LoginDelete).ErasePerson(ctx, c, orgA, personA, ConfirmErasing(orgA, personA),
		Options{Batch: 3, Pause: -1})
	if err != nil || r.Result != ResultErased || r.Totals.Deleted != 10 || r.Totals.Cleared != 10 {
		t.Fatalf("erase: %v %s", err, jsonText(r))
	}
	if got := d.checksum(t, "parted", "true"); got != parted {
		t.Errorf("parted: %s, the rows that had to stay were %s", got, parted)
	}
	if got := d.checksum(t, "base", "NOT ("+mine+")"); got != base {
		t.Errorf("base: %s, the rows that had to stay were %s", got, base)
	}
	if got := d.checksum(t, "base", mine+" AND name IS NULL"); !strings.HasPrefix(got, "10 rows") {
		t.Errorf("base: %s cleared, want 10", got)
	}
}

// Rows that keep leaves and that point at rows a deletion removes: the plan refuses, whatever the key's action and
// whether or not it is the declared link, and nothing is written.
func TestDeleteKeptRowsThatPointAtDeletedOnes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, action, entry, code string }{
		{"declared link, no action", "", `"column": "doc_id", "parent": "doc"`, FindKeepBlocksParent},
		{"declared link, restrict", "ON DELETE RESTRICT", `"column": "doc_id", "parent": "doc"`, FindKeepBlocksParent},
		{"another key, no action", "", `"column": "org_id"`, FindKeepBlocksParent},
		{"declared link, set null", "ON DELETE SET NULL", `"column": "doc_id", "parent": "doc"`, FindCascade},
		{"declared link, set default", "ON DELETE SET DEFAULT", `"column": "doc_id", "parent": "doc"`, FindCascade},
		{"another key, set null", "ON DELETE SET NULL", `"column": "org_id"`, FindCascade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			d.exec(t, ids(`CREATE TABLE doc (id uuid PRIMARY KEY, org_id uuid NOT NULL);
CREATE TABLE log (id serial PRIMARY KEY, org_id uuid NOT NULL, kind text, doc_id uuid REFERENCES doc(id) `+tc.action+`);
INSERT INTO doc SELECT gen_random_uuid(), o FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o;
INSERT INTO log (org_id, kind, doc_id) SELECT org_id, k, id FROM doc, unnest(ARRAY['legal', 'other']) k;`))
			o := newOracle(t, d, map[string]string{"doc": ids("org_id = 'A_ID'"), "log": ids("org_id = 'A_ID'")})
			m := mapOf(t, `{"tables": [{"name": "doc", "column": "org_id"},
				{"name": "log", `+tc.entry+`, "keep": {"column": "kind", "in": ["legal"]}}]}`)
			p := compile(t, d.super, m, LoginOwner)
			if !p.CanCount() || p.CanDelete() || !slices.ContainsFunc(findings(p, tc.code), func(f Finding) bool {
				return f.Table == "public.log" && f.Deleting == EffectFails
			}) {
				t.Errorf("findings: %s", jsonText(p.Findings))
			}
			if r, err := p.DryRun(ctx, d.super, orgA, Options{}); err == nil || r.Error == nil || r.Error.Code != "plan" ||
				r.Totals.Counted != 3 {
				t.Errorf("dry run: %v %s", err, jsonText(r))
			}
			if r, err := p.Delete(ctx, d.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err == nil ||
				r.Error == nil || r.Error.Code != "plan" || r.Totals.Deleted != 0 {
				t.Errorf("delete: %v %s", err, jsonText(r))
			}
			o.unchanged(t)
		})
	}
	// without keep the same keys stop nothing: the child's rows go first
	d := newTestDB(t)
	d.exec(t, ids(`CREATE TABLE doc (id uuid PRIMARY KEY, org_id uuid NOT NULL);
CREATE TABLE log (id serial PRIMARY KEY, doc_id uuid REFERENCES doc(id));
INSERT INTO doc SELECT gen_random_uuid(), o FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o;
INSERT INTO log (doc_id) SELECT id FROM doc;`))
	o := newOracle(t, d, map[string]string{"doc": ids("org_id = 'A_ID'"),
		"log": ids("doc_id IN (SELECT id FROM doc WHERE org_id = 'A_ID')")})
	p := compile(t, d.super, mapOf(t, `{"tables": [{"name": "doc", "column": "org_id"},
		{"name": "log", "column": "doc_id", "parent": "doc"}]}`), LoginOwner)
	if r, err := p.Delete(ctx, d.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err != nil ||
		r.Totals.Deleted != 2 {
		t.Fatalf("without keep: %v %s", err, jsonText(r))
	}
	o.untouched(t)
}

// A key without an action into a table erased by deleting, from rows the erasure does not delete first, stops the
// plan of the erasure and not the organisation's deletion; from rows it deletes first, it stops nothing.
func TestEraseRowsOthersPointAt(t *testing.T) {
	ctx := context.Background()
	const del = `"person": {"column": "person", "erase": "delete"}`
	for _, tc := range []struct {
		name, note string
		erases     bool
	}{
		{"a table without a mark", ``, false},
		{"a table that is cleared", `, "person": {"column": "person", "erase": "clear", "clear": ["body"]}`, false},
		{"a table that keeps rows", `, "keep": {"column": "body", "in": ["legal"]}, ` + del, false},
		{"a table deleted first", `, ` + del, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			d.exec(t, eraseIDs(`CREATE TABLE doc (id uuid PRIMARY KEY, org_id uuid NOT NULL, person uuid);
CREATE TABLE note (id serial PRIMARY KEY, org_id uuid NOT NULL, person uuid, body text, doc_id uuid REFERENCES doc(id));
INSERT INTO doc SELECT gen_random_uuid(), o, p FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o,
	unnest(ARRAY['PID_A', 'PID_B']::uuid[]) p;
INSERT INTO note (org_id, person, body, doc_id) SELECT org_id, person, 'x', id FROM doc;`))
			mine := eraseIDs("org_id = 'A_ID' AND person = 'PID_A'")
			o := newOracle(t, d, map[string]string{"doc": mine, "note": mine})
			p := compile(t, d.super, mapOf(t, `{"tables": [{"name": "doc", "column": "org_id", `+del+`},
				{"name": "note", "column": "org_id"`+tc.note+`}]}`), LoginOwner)
			f := findings(p, FindEraseBlocked)
			if p.CanErase() != tc.erases || (len(f) == 0) != tc.erases || !p.CanCount() {
				t.Errorf("findings: %s", jsonText(p.Findings))
			}
			for _, x := range f {
				if x.Table != "public.note" || x.Erasing != EffectFails || x.Deleting != EffectNoted {
					t.Errorf("finding: %s", jsonText(x))
				}
			}
			r, err := p.ErasePerson(ctx, d.super, orgA, personA, ConfirmErasing(orgA, personA), Options{Pause: -1})
			if tc.erases {
				if err != nil || r.Totals.Deleted != 2 {
					t.Errorf("erase: %v %s", err, jsonText(r))
				}
				o.untouched(t)
				return
			}
			if err == nil || r.Error == nil || r.Error.Code != "plan" || r.Totals.Deleted+r.Totals.Cleared != 0 {
				t.Errorf("erase: %v %s", err, jsonText(r))
			}
			if r, err := p.EraseDryRun(ctx, d.super, orgA, personA, Options{}); err == nil || r.Error.Code != "plan" {
				t.Errorf("dry run: %v %s", err, jsonText(r))
			}
			o.unchanged(t)
		})
	}
}

// countLog keeps the counts a connection sends for a table.
type countLog struct {
	table string
	sql   []string
}

func (l *countLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(q.SQL, "SELECT count(*)") && strings.Contains(q.SQL, `"`+l.table+`"`) {
		l.sql = append(l.sql, q.SQL)
	}
	return ctx
}

func (*countLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A turn that goes on with a deletion counts a table an earlier turn counted only as far as one turn deletes, deletes
// no more than it counted, and leaves the full count to the turn that finishes.
func TestDeleteTurnsCountAsFarAsTheyDelete(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, ids(`CREATE TABLE item (id serial PRIMARY KEY, org_id uuid NOT NULL);
INSERT INTO item (org_id) SELECT o FROM generate_series(1, 2600) g, unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o;`))
	o := newOracle(t, d, map[string]string{"item": ids("org_id = 'A_ID'")})
	m := mapOf(t, `{"tables": [{"name": "item", "column": "org_id"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	cfg, err := pgx.ParseConfig(d.url("", ""))
	if err != nil {
		t.Fatal(err)
	}
	seen := &countLog{table: "item"}
	cfg.Tracer = seen
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	turn := func(before map[string]TableReport, written int) (Report, []string, error) {
		t.Helper()
		seen.sql = nil
		wrote := false
		r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), Options{Batch: 1, Pause: -1, Budget: 1 << 40,
			Before: before, Sample: []uuid.UUID{orgB}, Progress: func(Report) error {
				if !wrote && written > 0 {
					wrote = true
					if _, err := d.super.Exec(ctx, "INSERT INTO item (org_id) SELECT $1 FROM generate_series(1, $2::int)",
						orgA, written); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			}})
		return r, seen.sql, err
	}
	before := map[string]TableReport{"public.item": {Table: "public.item", Counted: 2600}}

	// more rows than one turn deletes: it stops at the limit, however many rows the app writes meanwhile
	r, sql, err := turn(before, 5)
	if !errors.Is(err, ErrUnfinished) || r.Result != ResultRunning || r.Totals.Deleted != turnBatches {
		t.Fatalf("first: %v %s", err, jsonText(r))
	}
	if len(sql) != 1 || !strings.Contains(sql[0], "LIMIT") {
		t.Fatalf("counts of a turn that goes on: %q", sql)
	}
	if tr := r.Tables[0]; tr.Counted != 2600 || tr.Remaining != 1600 {
		t.Fatalf("what the turn says is left: %s", jsonText(tr))
	}
	o.unchangedOthers(t)
	r, _, err = turn(map[string]TableReport{"public.item": r.Tables[0]}, 0)
	if !errors.Is(err, ErrUnfinished) || r.Totals.Deleted != turnBatches || r.Tables[0].Remaining != 600 {
		t.Fatalf("second: %v %s", err, jsonText(r))
	}
	// what is left fits: counted to the end, deleted, and counted in full afterwards
	r, sql, err = turn(map[string]TableReport{"public.item": r.Tables[0]}, 0)
	if err != nil || r.Result != ResultDeleted || r.Totals.Deleted != 605 || r.Tables[0].Counted != 605 {
		t.Fatalf("last: %v %s", err, jsonText(r))
	}
	if len(sql) != 2 || !strings.Contains(sql[0], "LIMIT") || strings.Contains(sql[1], "LIMIT") {
		t.Fatalf("counts of the turn that finishes: %q", sql)
	}
	o.untouched(t)

	// the guard is as narrow as with a full count: counted 10, one row allowed, whatever an earlier turn counted
	d.exec(t, ids("INSERT INTO item (org_id) SELECT 'A_ID' FROM generate_series(1, 10)"))
	r, _, err = turn(before, 40)
	if err == nil || r.Error == nil || r.Error.Code != "count-guard" || r.Totals.Deleted != 11 {
		t.Fatalf("count guard: %v %s", err, jsonText(r))
	}
	o.unchangedOthers(t)

	// a first turn, another set of policies, or a run without a budget counts in full
	for name, opt := range map[string]Options{"first": {Budget: 1 << 40}, "no budget": {Before: before},
		"policies": {Budget: 1 << 40, Before: map[string]TableReport{"public.item": {Table: "public.item", Counted: 9,
			Policies: "other"}}}} {
		d.exec(t, ids("INSERT INTO item (org_id) VALUES ('A_ID')"))
		seen.sql = nil
		opt.Pause = -1
		if r, err := p.Delete(ctx, c, orgA, ConfirmDeleting(orgA), opt); err != nil {
			t.Fatalf("%s: %v %s", name, err, jsonText(r))
		}
		if len(seen.sql) != 2 || strings.Contains(seen.sql[0], "LIMIT") {
			t.Errorf("%s: %q", name, seen.sql)
		}
	}
	o.untouched(t)
}

// unchangedOthers says that the rows that have to stay are what they were, whatever was deleted so far.
func (o *oracle) unchangedOthers(t *testing.T) {
	t.Helper()
	for table, cond := range o.gone {
		if got := o.d.checksum(t, table, "NOT coalesce(("+cond+"), false)"); got != o.before[table] {
			t.Errorf("%s: rows that had to stay changed: %s, were %s", table, got, o.before[table])
		}
	}
}

// What a statement on a table reaches in its parts beyond what the map says of the table: a key with an action into one
// part, which could change another organisation's rows, and a part the map gives another rule. The plan refuses both.
func TestDeletePartsWithRulesOfTheirOwn(t *testing.T) {
	ctx := context.Background()
	const mark = `"person": {"column": "person", "erase": "delete"}`
	for _, tc := range []struct{ name, ddl, tables, shared, code, table string }{
		{"a key that cascades into a partition", `CREATE UNIQUE INDEX parted_1_id ON parted_1 (id);
CREATE TABLE elsewhere (id serial PRIMARY KEY, org_id uuid NOT NULL, parted_id uuid REFERENCES parted_1(id) ON DELETE CASCADE);
INSERT INTO elsewhere (org_id, parted_id) SELECT 'B_ID', id FROM parted_1 WHERE org_id = 'A_ID';`,
			`{"name": "parted", "column": "org_id", ` + mark + `}, {"name": "elsewhere", "column": "org_id"}`, ``,
			FindCascade, "public.elsewhere"},
		{"a key that cascades into a partition in another schema", `CREATE SCHEMA parts;
CREATE TABLE parts.parted_3 PARTITION OF parted FOR VALUES IN (3);
INSERT INTO parted SELECT 3, id, org_id, person, kind FROM parted_1;
CREATE UNIQUE INDEX parted_3_id ON parts.parted_3 (id);
CREATE TABLE parts.elsewhere (org_id uuid NOT NULL, parted_id uuid REFERENCES parts.parted_3(id) ON DELETE CASCADE);
CREATE VIEW elsewhere AS SELECT * FROM parts.elsewhere;
INSERT INTO parts.elsewhere SELECT 'B_ID', id FROM parts.parted_3 WHERE org_id = 'A_ID';`,
			`{"name": "parted", "column": "org_id", ` + mark + `}`, ``, FindCascade, "parts.elsewhere"},
		{"an inheriting table with a keep rule", ``,
			`{"name": "base", "column": "org_id", ` + mark + `}, {"name": "base_kid", "column": "org_id",
				"keep": {"column": "kind", "in": ["legal"]}}`, ``, FindPartsDiffer, "public.base_kid"},
		{"a table with a keep rule that another inherits from", ``,
			`{"name": "base", "column": "org_id", ` + mark + `, "keep": {"column": "kind", "in": ["legal"]}},
				{"name": "base_kid", "column": "org_id"}`, ``, FindPartsDiffer, "public.base_kid"},
		{"an inheriting table with another organisation column", `ALTER TABLE base ADD owner uuid;`,
			`{"name": "base", "column": "org_id", ` + mark + `}, {"name": "base_kid", "column": "owner", ` + mark + `}`, ``,
			FindPartsDiffer, "public.base_kid"},
		{"an inheriting table that is shared", ``, `{"name": "base", "column": "org_id", ` + mark + `}`,
			`{"name": "base_kid", "reason": "r"}`, FindPartsDiffer, "public.base_kid"},
		{"an inheriting table in a schema the map does not name", `CREATE SCHEMA parts; ALTER TABLE base_kid SET SCHEMA parts;
CREATE VIEW base_kid AS SELECT * FROM parts.base_kid;`, `{"name": "base", "column": "org_id", ` + mark + `}`, ``,
			FindPartsDiffer, "parts.base_kid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDB(t)
			d.exec(t, eraseIDs(`CREATE TABLE parted (part int NOT NULL, id uuid, org_id uuid NOT NULL, person uuid, kind text)
	PARTITION BY LIST (part);
CREATE TABLE parted_1 PARTITION OF parted FOR VALUES IN (1);
CREATE TABLE base (id uuid, org_id uuid NOT NULL, person uuid, kind text);
CREATE TABLE base_kid () INHERITS (base);
INSERT INTO parted SELECT 1, gen_random_uuid(), o, 'PID_A', k FROM unnest(ARRAY['A_ID', 'B_ID']::uuid[]) o,
	unnest(ARRAY['legal', 'other']) k;
INSERT INTO base SELECT id, org_id, person, kind FROM parted_1;
INSERT INTO base_kid SELECT id, org_id, person, kind FROM parted_1;`+tc.ddl))
			checked := map[string]string{"parted": "false", "base": "false", "base_kid": "false"}
			if strings.Contains(tc.ddl, "elsewhere") {
				checked["elsewhere"] = "false"
			}
			o := newOracle(t, d, checked)
			var shared []string
			for _, n := range []string{"parted", "base", "base_kid"} { // what a case does not map is nobody's business
				if !strings.Contains(tc.tables+tc.shared, `"`+n+`"`) && (n != "base_kid" || !strings.Contains(tc.ddl, "SET SCHEMA")) {
					shared = append(shared, `{"name": "`+n+`", "reason": "r"}`)
				}
			}
			if tc.shared != "" {
				shared = append(shared, tc.shared)
			}
			m := mapOf(t, `{"tables": [`+tc.tables+`], "shared": [`+strings.Join(shared, ", ")+`]}`)
			p := compile(t, d.super, m, LoginOwner)
			if !p.CanCount() || p.CanDelete() || p.CanErase() || !slices.ContainsFunc(findings(p, tc.code),
				func(f Finding) bool {
					return f.Table == tc.table && f.Deleting == EffectFails && f.Erasing == EffectFails
				}) {
				t.Errorf("findings: %s", jsonText(p.Findings))
			}
			if r, err := p.Delete(ctx, d.super, orgA, ConfirmDeleting(orgA), Options{Pause: -1}); err == nil ||
				r.Error == nil || r.Error.Code != "plan" {
				t.Errorf("delete: %v %s", err, jsonText(r.Tables))
			}
			if r, err := p.ErasePerson(ctx, d.super, orgA, personA, ConfirmErasing(orgA, personA),
				Options{Pause: -1}); err == nil || r.Error == nil || r.Error.Code != "plan" {
				t.Errorf("erase: %v %s", err, jsonText(r.Tables))
			}
			o.unchanged(t)
		})
	}
}
