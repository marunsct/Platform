// SPDX-License-Identifier: Apache-2.0

package datamap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// memSink keeps an export's files in memory.
type memSink struct {
	files map[string]*bytes.Buffer
	order []string
}

type memFile struct{ *bytes.Buffer }

func (memFile) Close() error { return nil }

func (s *memSink) open(name string) (io.WriteCloser, error) {
	if s.files == nil {
		s.files = map[string]*bytes.Buffer{}
	}
	b := &bytes.Buffer{}
	s.files[name] = b
	s.order = append(s.order, name)
	return memFile{b}, nil
}

// exportLogin makes the login of `matura data grants --purpose export` for the AgentCanvas-like database.
func exportLogin(t *testing.T, d *testDB, m Map) string {
	t.Helper()
	owner := compile(t, d.super, m, LoginOwner)
	grants, err := owner.Grants(PurposeExport, "ROLE")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(grants, `"checkpoint"`) {
		t.Fatalf("the export grants name the secret column:\n%s", grants)
	}
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(grants, `"ROLE"`, role))
	return role
}

func lines(b *bytes.Buffer) []string {
	s := strings.TrimSuffix(b.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// TestExportRoundTrip exports organisation A of the AgentCanvas-like database and loads the files into empty copies of
// the tables: the counts are A's, no row of B is in any file, the secret column is in no file, and the manifest's
// counts and hashes are those of the files.
func TestExportRoundTrip(t *testing.T) {
	d, _, _ := setupAgent(t)
	ctx := context.Background()
	m := mapOf(t, agentMap)
	role := exportLogin(t, d, m)
	conn := d.connect(t, role, "pw")
	p := compile(t, conn, m, LoginExport)
	if !p.CanCount() {
		t.Fatalf("the export login cannot read: %s", jsonText(p.Findings))
	}
	var sink memSink
	man, err := p.Export(ctx, conn, orgA, ExportOptions{}, sink.open)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if man.Format != ExportFormat || man.TenantID != orgA.String() || man.MapHash != m.Hash() {
		t.Fatalf("manifest: %s", jsonText(man))
	}
	want := map[string]int64{}
	for k, v := range wantA {
		want["public."+k] = v
	}
	var sumRows int64
	for _, et := range man.Tables {
		if got := int64(len(lines(sink.files[et.File]))); got != et.Rows || et.Rows != want[et.Table] {
			t.Errorf("%s: %d lines, manifest %d rows, want %d", et.Table, got, et.Rows, want[et.Table])
		}
		sum := sha256.Sum256(sink.files[et.File].Bytes())
		if et.SHA256 != "sha256:"+hex.EncodeToString(sum[:]) || et.Bytes != int64(sink.files[et.File].Len()) {
			t.Errorf("%s: the manifest's hash or size is not the file's", et.Table)
		}
		sumRows += et.Rows
	}
	if len(man.Tables) != len(wantA) || man.Totals.Rows != sumRows || man.Totals.Tables != len(wantA) {
		t.Fatalf("tables %d, totals %+v, want %d tables", len(man.Tables), man.Totals, len(wantA))
	}
	// the manifest is written as a file of its own, and says the same
	var onDisk ExportManifest
	if err := json.Unmarshal(sink.files[ExportManifestFile].Bytes(), &onDisk); err != nil || len(onDisk.Tables) != len(man.Tables) {
		t.Fatalf("manifest.json: %v %s", err, sink.files[ExportManifestFile])
	}
	// the secret column: left out, named in the manifest, in no file
	for _, et := range man.Tables {
		if et.Table == "public.checkpoints" {
			if strings.Join(et.LeftOut, ",") != "checkpoint" || strings.Contains(strings.Join(et.Columns, ","), "checkpoint,") ||
				len(et.Columns) != 3 {
				t.Errorf("checkpoints: columns %v, left out %v", et.Columns, et.LeftOut)
			}
			for _, l := range lines(sink.files[et.File]) {
				if strings.Contains(l, `"checkpoint"`) || !strings.Contains(l, `"checkpoint_id"`) {
					t.Fatalf("a line of checkpoints: %s", l)
				}
			}
		}
	}
	// no other organisation's row: B's projects and audit entries carry B's id, and none is in a file
	for name, f := range sink.files {
		if strings.Contains(f.String(), orgB.String()) {
			t.Errorf("%s names organisation B", name)
		}
	}
	// round trip: load each file into an empty copy of its table; the copies hold A's rows and nothing else
	d.exec(t, "CREATE SCHEMA rt")
	for _, et := range man.Tables {
		tb := strings.TrimPrefix(et.Table, "public.")
		d.exec(t, "CREATE TABLE rt."+tb+" (LIKE public."+tb+")")
		for _, l := range lines(sink.files[et.File]) {
			if _, err := d.super.Exec(ctx, "INSERT INTO rt."+tb+" SELECT * FROM json_populate_record(NULL::rt."+tb+", $1::json)", l); err != nil {
				t.Fatalf("load %s: %v\n%s", tb, err, l)
			}
		}
		var n int64
		if err := d.super.QueryRow(ctx, "SELECT count(*) FROM rt."+tb).Scan(&n); err != nil || n != et.Rows {
			t.Errorf("round trip of %s: %d rows, want %d (%v)", tb, n, et.Rows, err)
		}
	}
	var projects int64
	if err := d.super.QueryRow(ctx, "SELECT count(*) FROM rt.project WHERE org_id <> $1", orgA.String()).Scan(&projects); err != nil || projects != 0 {
		t.Errorf("projects of another organisation after the round trip: %d %v", projects, err)
	}
	// B's export is B's
	var sinkB memSink
	manB, err := p.Export(ctx, conn, orgB, ExportOptions{}, sinkB.open)
	if err != nil {
		t.Fatal(err)
	}
	for _, et := range manB.Tables {
		if et.Table == "public.project" && et.Rows != 3 {
			t.Errorf("B's projects: %d", et.Rows)
		}
	}
	for name, f := range sinkB.files {
		if strings.Contains(f.String(), orgA.String()) {
			t.Errorf("B's %s names organisation A", name)
		}
	}
}

const vaultSchema = `
CREATE TABLE vault (id uuid PRIMARY KEY, org_id uuid NOT NULL, label text, token text, "weird""name" text);
CREATE INDEX vault_org ON vault (org_id);
CREATE TABLE "Odd Table/1" (id int PRIMARY KEY, org_id uuid NOT NULL, note text);
CREATE INDEX odd_org ON "Odd Table/1" (org_id);
CREATE TABLE cache (id int PRIMARY KEY, org_id uuid NOT NULL, blob text);
CREATE INDEX cache_org ON cache (org_id);
INSERT INTO vault SELECT gen_random_uuid(), o, 'label ' || g, 'TOPSECRET-' || g, 'w' FROM
	(VALUES ('6b1f0e1a-0000-4000-8000-00000000000a'::uuid), ('6b1f0e1a-0000-4000-8000-00000000000b'::uuid)) v(o),
	generate_series(1, 3) g;
INSERT INTO "Odd Table/1" VALUES (1, '6b1f0e1a-0000-4000-8000-00000000000a', E'line\nbreak and "quote"'),
	(2, '6b1f0e1a-0000-4000-8000-00000000000b', 'b');
INSERT INTO cache VALUES (1, '6b1f0e1a-0000-4000-8000-00000000000a', 'cached');
`

const vaultMap = `{"protection": "app", "tables": [
	{"name": "vault", "column": "org_id", "secret": ["token"]},
	{"name": "Odd Table/1", "column": "org_id"},
	{"name": "cache", "column": "org_id", "export": false, "reason": "a cache"}]}`

// TestExportNeverCarriesASecret reads with a login that could read the secret column (the owner), and with the export
// login: the column is never in the statement, so it is in no file whoever reads.
func TestExportNeverCarriesASecret(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, vaultSchema)
	m := mapOf(t, vaultMap)
	role := exportLogin(t, d, m)
	for name, conn := range map[string]string{"export login": role, "superuser": ""} {
		c := d.connect(t, conn, "pw")
		if conn == "" {
			c = d.connect(t, "", "")
		}
		who := LoginExport
		if conn == "" {
			who = LoginOwner
		}
		var sink memSink
		man, err := compile(t, c, m, who).Export(ctx, c, orgA, ExportOptions{}, sink.open)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for file, b := range sink.files {
			// the manifest names the column it left out; no file holds its name as a key or any of its values
			if strings.Contains(b.String(), "TOPSECRET") || (file != ExportManifestFile && strings.Contains(b.String(), `"token"`)) {
				t.Errorf("%s: %s carries the secret column", name, file)
			}
		}
		if len(man.Tables) != 2 || len(man.Skipped) != 1 || man.Skipped[0].Table != "public.cache" ||
			man.Skipped[0].Reason != "a cache" {
			t.Errorf("%s: manifest %s", name, jsonText(man))
		}
		for _, et := range man.Tables {
			switch et.Table {
			case "public.vault":
				if et.Rows != 3 || strings.Join(et.Columns, ",") != `id,org_id,label,weird"name` {
					t.Errorf("%s: vault %+v", name, et)
				}
			case "public.Odd Table/1":
				if et.File != "public.Odd_Table_1.ndjson" || et.Rows != 1 {
					t.Errorf("%s: odd table %+v", name, et)
				}
				if got := lines(sink.files[et.File]); len(got) != 1 || !strings.Contains(got[0], `line\nbreak and \"quote\"`) {
					t.Errorf("%s: odd table lines %q", name, got)
				}
			}
		}
	}
}

func TestExportRefusals(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, vaultSchema)
	m := mapOf(t, vaultMap)

	// the check login reads key columns only: the export says what it cannot read and writes nothing
	owner := compile(t, d.super, m, LoginOwner)
	grants, err := owner.Grants(PurposeCheck, "ROLE")
	if err != nil {
		t.Fatal(err)
	}
	role := d.role(t, "")
	d.grantRole(t, strings.ReplaceAll(grants, `"ROLE"`, role))
	c := d.connect(t, role, "pw")
	var sink memSink
	_, err = compile(t, c, m, LoginExport).Export(ctx, c, orgA, ExportOptions{}, sink.open)
	var le *ExportLoginError
	if !errors.As(err, &le) || len(le.Missing["public.vault"]) == 0 || len(sink.files) != 0 {
		t.Fatalf("a check login: %v (files %d)", err, len(sink.files))
	}
	if strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatal("the error holds row content")
	}

	// the size cap
	sup := d.connect(t, "", "")
	sink = memSink{}
	_, err = compile(t, sup, m, LoginOwner).Export(ctx, sup, orgA, ExportOptions{MaxBytes: 100}, sink.open)
	var big *ExportTooLargeError
	if !errors.As(err, &big) || big.MaxBytes != 100 {
		t.Fatalf("a small cap: %v", err)
	}
	// and the files as a whole stay within it: one that fits is let through
	sink = memSink{}
	if _, err := compile(t, sup, m, LoginOwner).Export(ctx, sup, orgA, ExportOptions{MaxBytes: 1 << 20}, sink.open); err != nil {
		t.Fatal(err)
	}

	// an app that deletes its own data and has an export of its own: a link, no file, no read
	linked := m
	linked.AppExport = "https://app.example.test/export"
	sink = memSink{}
	man, err := compile(t, sup, linked, LoginOwner).Export(ctx, sup, orgA, ExportOptions{}, sink.open)
	if err != nil || man.Link != linked.AppExport || len(sink.files) != 0 || len(man.Tables) != 0 {
		t.Fatalf("linked: %v %s (%d files)", err, jsonText(man), len(sink.files))
	}
	sink = memSink{}
	if man, err = compile(t, sup, linked, LoginOwner).Export(ctx, sup, orgA, ExportOptions{Even: true}, sink.open); err != nil ||
		man.Link != "" || len(man.Tables) != 2 {
		t.Fatalf("linked, exported anyway: %v %s", err, jsonText(man))
	}
}

const itemSchema = `CREATE TABLE item (id uuid PRIMARY KEY, org_id uuid NOT NULL, content text);
CREATE INDEX item_org ON item (org_id);
ALTER TABLE item ENABLE ROW LEVEL SECURITY; ALTER TABLE item FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON item USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid);
CREATE TABLE tag (id uuid PRIMARY KEY, org_id uuid NOT NULL);
CREATE INDEX tag_org ON tag (org_id);
ALTER TABLE tag ENABLE ROW LEVEL SECURITY; ALTER TABLE tag FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON tag USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid);`

func itemMap(t *testing.T, setting string) Map {
	t.Helper()
	return mapOf(t, `{"session": {"`+setting+`": "{tenant_id}"}, "protection": "rls",
		"tables": [{"name": "item", "column": "org_id"}, {"name": "tag", "column": "org_id"}]}`)
}

// TestExportUnprovenUnderForcedRLS: rows that the database's policies hide are not "no rows". An export in which no
// table could be shown to be readable ends with an error and without a manifest; an organisation that has none, with
// a login that is shown to read, gets an export that says it is empty.
func TestExportUnprovenUnderForcedRLS(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, itemSchema)
	d.exec(t, "INSERT INTO item VALUES (gen_random_uuid(), '"+orgA.String()+"', 'x'), (gen_random_uuid(), '"+
		orgB.String()+"', 'y')")
	right, wrong := itemMap(t, "app.tenant"), itemMap(t, "app.tenant_id")
	c := d.connect(t, exportLogin(t, d, right), "pw")
	none := uuid.MustParse("6b1f0e1a-0000-4000-8000-0000000000ff")
	sample := []uuid.UUID{orgA, orgB}

	unproven := func(name string, m Map, org uuid.UUID, sample []uuid.UUID) {
		t.Helper()
		var sink memSink
		_, err := compile(t, c, m, LoginExport).Export(ctx, c, org, ExportOptions{Options: Options{Sample: sample}}, sink.open)
		var ue *ExportUnprovenError
		if !errors.As(err, &ue) || !slices.Contains(ue.Tables, "public.item") {
			t.Errorf("%s: %v, want ExportUnprovenError", name, err)
		}
		if sink.files[ExportManifestFile] != nil {
			t.Errorf("%s: a manifest was written", name)
		}
	}
	unproven("settings the policies do not take", wrong, orgA, sample)
	unproven("no row and nothing to compare with", right, none, nil)
	unproven("only the organisation itself in the sample", right, none, []uuid.UUID{none})

	var sink memSink
	man, err := compile(t, c, right, LoginExport).Export(ctx, c, orgA, ExportOptions{Options: Options{Sample: sample}}, sink.open)
	if err != nil || man.Totals.Rows != 1 || man.Empty || strings.Join(man.UnprovenTables, ",") != "public.tag" {
		t.Fatalf("A's export: %v %s", err, jsonText(man))
	}
	if !strings.Contains(sink.files[ExportManifestFile].String(), `"unproven_tables"`) {
		t.Errorf("manifest.json does not name the unproven table: %s", sink.files[ExportManifestFile])
	}
	sink = memSink{}
	man, err = compile(t, c, right, LoginExport).Export(ctx, c, none, ExportOptions{Options: Options{Sample: sample}}, sink.open)
	if err != nil || !man.Empty || man.Totals.Rows != 0 {
		t.Fatalf("an organisation with no row: %v %s", err, jsonText(man))
	}
	for name, f := range sink.files {
		if strings.Contains(f.String(), orgA.String()) || strings.Contains(f.String(), orgB.String()) {
			t.Errorf("%s names an organisation of the sample", name)
		}
	}
}

// TestExportEmptyWithoutRLS: where the app's own code separates organisations, no row at all, of anybody, does not
// say that the login looks at the app's live database.
func TestExportEmptyWithoutRLS(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, vaultSchema)
	m := mapOf(t, vaultMap)
	c := d.connect(t, exportLogin(t, d, m), "pw")
	none := uuid.MustParse("6b1f0e1a-0000-4000-8000-0000000000ff")
	export := func(sample ...uuid.UUID) (ExportManifest, error) {
		var sink memSink
		return compile(t, c, m, LoginExport).Export(ctx, c, none, ExportOptions{Options: Options{Sample: sample}}, sink.open)
	}
	if _, err := export(); !errors.As(err, new(*ExportUnprovenError)) {
		t.Errorf("nothing seen: %v", err)
	}
	if man, err := export(orgB); err != nil || !man.Empty {
		t.Errorf("B's rows seen: %v %s", err, jsonText(man))
	}
}

// TestExportRowOverCap: a row larger than what is left of the cap ends the export before the server sends it.
func TestExportRowOverCap(t *testing.T) {
	d := newTestDB(t)
	ctx := context.Background()
	d.exec(t, `CREATE TABLE doc (id int PRIMARY KEY, org_id uuid NOT NULL, body text);
CREATE INDEX doc_org ON doc (org_id);
INSERT INTO doc VALUES (1, '`+orgA.String()+`', 'small'), (2, '`+orgA.String()+`', repeat('x', 70 << 20));`)
	m := mapOf(t, `{"protection": "app", "tables": [{"name": "doc", "column": "org_id"}]}`)
	c := d.connect(t, exportLogin(t, d, m), "pw")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var sink memSink
	_, err := compile(t, c, m, LoginExport).Export(ctx, c, orgA, ExportOptions{}, sink.open)
	runtime.ReadMemStats(&after)
	var big *ExportTooLargeError
	if !errors.As(err, &big) || big.Table != "public.doc" || big.MaxBytes != DefaultExportMaxBytes {
		t.Fatalf("a row over the cap: %v", err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 16<<20 {
		t.Errorf("the export allocated %d MiB for a row it refuses", got>>20)
	}
}
