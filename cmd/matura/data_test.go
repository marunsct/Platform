// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
)

func runData(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"data"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

const notesManifest = "testdata/data/notes.json"

func TestDataLint(t *testing.T) {
	code, out, errs := runData(t, "lint", "--manifest", notesManifest)
	if code != 0 || !strings.Contains(out, "main  sha256:") || !strings.Contains(out, "2 tables, 1 shared, deleted by app") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	code, out, _ = runData(t, "lint", "--manifest", notesManifest, "--json")
	var got struct {
		Data   datamap.Data      `json:"data"`
		Hashes map[string]string `json:"hashes"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Data.Services["main"].Tables[1].Name != "public.notebook" ||
		got.Hashes["main"] != got.Data.Services["main"].Hash() {
		t.Fatalf("%d %s", code, out)
	}
	// a parent that is not listed: Matura would refuse the manifest
	code, _, errs = runData(t, "lint", "--manifest", "testdata/data/bad.yaml")
	if code != 1 || !strings.Contains(errs, `parent "public.notebook" is not an entry of tables`) {
		t.Fatalf("%d %q", code, errs)
	}
	// an unknown field inside data
	raw, _ := os.ReadFile(notesManifest)
	path := filepath.Join(t.TempDir(), "m.json")
	_ = os.WriteFile(path, bytes.Replace(raw, []byte(`"protection": "rls"`), []byte(`"protecton": "rls"`), 1), 0o600)
	if code, _, errs = runData(t, "lint", "--manifest", path); code != 1 || !strings.Contains(errs, "protecton") {
		t.Fatalf("%d %q", code, errs)
	}
	// a manifest without data is valid, and says what that means
	_ = os.WriteFile(path, []byte(`{"slug": "plain", "auth": {"redirect_uris": ["https://p.example/cb"]},
		"roles": [{"name": "m", "permissions": ["a.b"]}], "default_role": "m"}`), 0o600)
	if code, out, _ = runData(t, "lint", "--manifest", path); code != 0 || !strings.Contains(out, "no data block") {
		t.Fatalf("%d %q", code, out)
	}
	if code, _, _ = runData(t, "lint"); code != 2 {
		t.Fatalf("no manifest: %d", code)
	}
}

func TestDataGrantsOffline(t *testing.T) {
	code, out, errs := runData(t, "grants", "--manifest", notesManifest, "--role", "notes_check")
	if code != 0 || !strings.Contains(out, `GRANT SELECT ("id", "org_id") ON TABLE "public"."notebook" TO "notes_check";`) ||
		!strings.Contains(out, `GRANT SELECT ("notebook_id") ON TABLE "public"."note" TO "notes_check";`) ||
		strings.Contains(out, "GRANT DELETE") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if code, out, _ = runData(t, "grants", "--manifest", notesManifest, "--role", "d", "--purpose", "delete"); code != 0 ||
		!strings.Contains(out, `GRANT DELETE ON TABLE "public"."note" TO "d";`) {
		t.Fatalf("%d %s", code, out)
	}
	if code, _, _ = runData(t, "grants", "--manifest", notesManifest); code != 2 {
		t.Fatalf("no role: %d", code)
	}
}

// Deleting needs --confirm-org with the organisation's id again; the checks happen before anything connects.
func TestDataDeleteNeedsConfirmation(t *testing.T) {
	id := uuid.NewString()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--confirm-org"},
		{[]string{"--confirm-org", uuid.NewString()}, "is not the organisation of --tenant"},
		{[]string{"--confirm-org", "yes"}, "is not the organisation of --tenant"},
		{[]string{"--confirm-org", id, "--dry-run"}, "not both"},
	} {
		code, _, errs := runData(t, append([]string{"delete", "--manifest", notesManifest, "--tenant", id,
			"--database-url-env", "CLI_DATA_NOTHING"}, tc.args...)...)
		if code != 2 || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: %d %q", tc.args, code, errs)
		}
	}
}

// TestDataDeleteAgainstPostgres deletes one organisation's rows with a delete login made from what
// `matura data grants --purpose delete --from-database` printed, and leaves the other's.
func TestDataDeleteAgainstPostgres(t *testing.T) {
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	su, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer su.Close(ctx)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	db, role := "cli_delete_"+suffix, "cli_delete_"+suffix
	if _, err := su.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = su.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		_, _ = su.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	ownerURL := u.String()
	u.User = url.UserPassword(role, "secret-pw-w5")
	deleteURL := u.String()
	app, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	orgA, orgB := uuid.New(), uuid.New()
	if _, err := app.Exec(ctx, `
CREATE TABLE schema_version (v int);
CREATE TABLE notebook (id uuid PRIMARY KEY, org_id uuid NOT NULL, title text);
CREATE INDEX notebook_org ON notebook (org_id);
CREATE TABLE note (id uuid PRIMARY KEY, notebook_id uuid NOT NULL REFERENCES notebook(id), body text);
CREATE INDEX note_notebook ON note (notebook_id);
ALTER TABLE notebook ENABLE ROW LEVEL SECURITY; ALTER TABLE notebook FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON notebook USING (org_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
INSERT INTO notebook SELECT gen_random_uuid(), o, 't' FROM unnest(ARRAY['`+orgA.String()+`', '`+orgB.String()+
		`']::uuid[]) o, generate_series(1, 3);
INSERT INTO note SELECT gen_random_uuid(), id, 'x' FROM notebook, generate_series(1, 4);
CREATE ROLE `+role+` LOGIN PASSWORD 'secret-pw-w5' NOSUPERUSER NOBYPASSRLS NOINHERIT;`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLI_DELETE_OWNER", ownerURL)
	t.Setenv("CLI_DELETE_LOGIN", deleteURL)
	code, grants, errs := runData(t, "grants", "--manifest", notesManifest, "--role", role, "--purpose", "delete",
		"--from-database", "--database-url-env", "CLI_DELETE_OWNER")
	if code != 0 || !strings.Contains(grants, "GRANT DELETE ON TABLE") {
		t.Fatalf("grants: %d %s %s", code, grants, errs)
	}
	var stmts []string
	for _, l := range strings.Split(grants, "\n") {
		if strings.HasPrefix(l, "GRANT") {
			stmts = append(stmts, l)
		}
	}
	if _, err := app.Exec(ctx, strings.Join(stmts, "\n")); err != nil {
		t.Fatalf("%v\n%s", err, grants)
	}
	sum := func() string {
		var s string
		if err := app.QueryRow(ctx, `SELECT md5(string_agg(x, ',' ORDER BY x)) FROM (
			SELECT md5(n::text) AS x FROM notebook n WHERE org_id = $1
			UNION ALL SELECT md5(t::text) FROM note t JOIN notebook n ON n.id = t.notebook_id WHERE n.org_id = $1) s`,
			orgB).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	b := sum()
	count := func() (n int) {
		_ = app.QueryRow(ctx, `SELECT (SELECT count(*) FROM notebook WHERE org_id = $1) + (SELECT count(*) FROM note
			JOIN notebook n ON n.id = note.notebook_id WHERE n.org_id = $1)`, orgA).Scan(&n)
		return n
	}

	// the dry run: counts, nothing deleted
	code, out, errs := runData(t, "delete", "--manifest", notesManifest, "--tenant", orgA.String(), "--dry-run",
		"--database-url-env", "CLI_DELETE_LOGIN")
	if code != 0 || !strings.Contains(out, "dry run of a delete") || !strings.Contains(out, "result: counted") ||
		count() != 15 {
		t.Fatalf("dry run: %d\n%s\n%s", code, out, errs)
	}
	// a wrong confirmation deletes nothing
	if code, _, _ = runData(t, "delete", "--manifest", notesManifest, "--tenant", orgA.String(), "--confirm-org",
		orgB.String(), "--database-url-env", "CLI_DELETE_LOGIN"); code != 2 || count() != 15 {
		t.Fatalf("wrong confirmation: %d, %d rows", code, count())
	}
	// the deletion, with its progress in a file
	progress := filepath.Join(t.TempDir(), "progress.json")
	code, out, errs = runData(t, "delete", "--manifest", notesManifest, "--tenant", orgA.String(), "--confirm-org",
		orgA.String(), "--database-url-env", "CLI_DELETE_LOGIN", "--batch", "4", "--pause", "0", "--progress", progress)
	if code != 0 || !strings.Contains(out, "result: deleted") || !strings.Contains(out, "DELETED") || count() != 0 ||
		sum() != b {
		t.Fatalf("delete: %d\n%s\n%s", code, out, errs)
	}
	var rep datamap.Report
	raw, err := os.ReadFile(progress)
	if err != nil || json.Unmarshal(raw, &rep) != nil || rep.Result != "deleted" || rep.Totals.Deleted != 15 ||
		rep.Runner.By != "cli" {
		t.Fatalf("progress file: %v %s", err, raw)
	}
	if strings.Contains(out+errs+string(raw), "secret-pw-w5") {
		t.Fatal("the password was printed")
	}
	// again: nothing left, and nothing shows that the login sees B's notebooks unless it is told where to look
	code, out, _ = runData(t, "delete", "--manifest", notesManifest, "--tenant", orgA.String(), "--confirm-org",
		orgA.String(), "--database-url-env", "CLI_DELETE_LOGIN", "--json")
	if code != 1 || !strings.Contains(out, `"result": "unproven"`) {
		t.Fatalf("again: %d\n%s", code, out)
	}
	code, out, _ = runData(t, "delete", "--manifest", notesManifest, "--tenant", orgA.String(), "--confirm-org",
		orgA.String(), "--database-url-env", "CLI_DELETE_LOGIN", "--prove-with", orgB.String())
	if code != 0 || !strings.Contains(out, "result: deleted") || sum() != b {
		t.Fatalf("again, proven: %d\n%s", code, out)
	}
}

// TestDataAgainstPostgres runs plan, count, check and grants --from-database against a database made for the test,
// with a check login made from what `matura data grants` printed.
func TestDataAgainstPostgres(t *testing.T) {
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	su, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer su.Close(ctx)
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	db, role := "cli_data_"+suffix, "cli_check_"+suffix
	if _, err := su.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = su.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		_, _ = su.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	ownerURL := u.String()
	u.User = url.UserPassword(role, "pw")
	checkURL := u.String()
	app, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	orgA, orgB := uuid.New(), uuid.New()
	if _, err := app.Exec(ctx, `
CREATE TABLE schema_version (v int);
CREATE TABLE notebook (id uuid PRIMARY KEY, org_id uuid NOT NULL, title text);
CREATE INDEX notebook_org ON notebook (org_id);
CREATE TABLE note (id uuid PRIMARY KEY, notebook_id uuid NOT NULL REFERENCES notebook(id), body text);
CREATE INDEX note_notebook ON note (notebook_id);
ALTER TABLE notebook ENABLE ROW LEVEL SECURITY; ALTER TABLE notebook FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON notebook USING (org_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
INSERT INTO notebook VALUES (gen_random_uuid(), '`+orgA.String()+`', 'a'), (gen_random_uuid(), '`+orgB.String()+`', 'b');
INSERT INTO note SELECT gen_random_uuid(), id, 'x' FROM notebook, generate_series(1, 3);
CREATE ROLE `+role+` LOGIN PASSWORD 'pw' NOSUPERUSER NOBYPASSRLS NOINHERIT;`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLI_DATA_OWNER", ownerURL)
	t.Setenv("CLI_DATA_CHECK", checkURL)

	// the grants, read from the database, run by the owner
	code, grants, errs := runData(t, "grants", "--manifest", notesManifest, "--role", role, "--from-database",
		"--database-url-env", "CLI_DATA_OWNER")
	if code != 0 {
		t.Fatalf("grants: %d %s", code, errs)
	}
	var stmts []string
	for _, l := range strings.Split(grants, "\n") {
		if strings.HasPrefix(l, "GRANT") {
			stmts = append(stmts, l)
		}
	}
	if _, err := app.Exec(ctx, strings.Join(stmts, "\n")); err != nil {
		t.Fatalf("%v\n%s", err, grants)
	}

	code, out, errs := runData(t, "plan", "--manifest", notesManifest, "--database-url-env", "CLI_DATA_CHECK")
	if code != 0 || !strings.Contains(out, "public.note") || !strings.Contains(out, "row-level security applies to it: yes") {
		t.Fatalf("plan: %d\n%s\n%s", code, out, errs)
	}
	code, out, _ = runData(t, "count", "--manifest", notesManifest, "--tenant", orgA.String(), "--database-url-env",
		"CLI_DATA_CHECK", "--json")
	var rep datamap.Report
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || rep.Totals.Counted != 4 || rep.Result != "counted" ||
		rep.Runner.By != "cli" || rep.App != "notes" {
		t.Fatalf("count: %d %s", code, out)
	}
	// the app deletes A's rows; a check by a login never seen to read a row is unproven, and verified once proven
	if _, err := app.Exec(ctx, `DELETE FROM note WHERE notebook_id IN (SELECT id FROM notebook WHERE org_id = $1);
		`, orgA); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, `DELETE FROM notebook WHERE org_id = $1`, orgA); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runData(t, "check", "--manifest", notesManifest, "--tenant", orgA.String(), "--database-url-env",
		"CLI_DATA_CHECK")
	if code != 1 || !strings.Contains(out, "result: unproven") {
		t.Fatalf("check, unproven: %d\n%s", code, out)
	}
	code, out, _ = runData(t, "check", "--manifest", notesManifest, "--tenant", orgA.String(), "--database-url-env",
		"CLI_DATA_CHECK", "--prove-with", orgB.String())
	if code != 0 || !strings.Contains(out, "result: verified") {
		t.Fatalf("check, proven: %d\n%s", code, out)
	}
	// B still has its rows: the check fails for B
	code, out, _ = runData(t, "check", "--manifest", notesManifest, "--tenant", orgB.String(), "--database-url-env",
		"CLI_DATA_CHECK")
	if code != 1 || !strings.Contains(out, "result: rows_remain") {
		t.Fatalf("check B: %d\n%s", code, out)
	}
	code, out, _ = runData(t, "delete", "--manifest", notesManifest, "--tenant", orgB.String(), "--dry-run",
		"--database-url-env", "CLI_DATA_CHECK", "--login", "check")
	if code != 0 || !strings.Contains(out, "result: counted") {
		t.Fatalf("delete --dry-run: %d\n%s", code, out)
	}
	// as a delete login (the default of delete), the dry run says that this login could not delete
	code, out, _ = runData(t, "delete", "--manifest", notesManifest, "--tenant", orgB.String(), "--dry-run",
		"--database-url-env", "CLI_DATA_CHECK")
	if code != 1 || !strings.Contains(out, "result: failed (plan)") || !strings.Contains(out, "no DELETE on the table") {
		t.Fatalf("delete --dry-run as a delete login: %d\n%s", code, out)
	}
	// a table the map does not name makes the plan incomplete, and the check of A says so
	if _, err := app.Exec(ctx, `CREATE TABLE attachment (id int)`); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runData(t, "check", "--manifest", notesManifest, "--tenant", orgA.String(), "--database-url-env",
		"CLI_DATA_CHECK", "--proven")
	if code != 1 || !strings.Contains(out, "result: incomplete") || !strings.Contains(out, "public.attachment") {
		t.Fatalf("incomplete: %d\n%s", code, out)
	}
	// no address: exit 2
	if code, _, _ = runData(t, "plan", "--manifest", notesManifest, "--database-url-env", "CLI_DATA_NOTHING"); code != 2 {
		t.Fatalf("no address: %d", code)
	}

	// the isolation check: the database as it is has a table the map lacks, no security on note, and no runtime role
	// named; it reads, finds that, and exits 1
	code, out, errs = runData(t, "isolation", "--manifest", notesManifest, "--tenant", orgA.String(), "--tenant",
		orgB.String(), "--database-url-env", "CLI_DATA_CHECK", "--json")
	var iso datamap.Report
	if code != 1 || json.Unmarshal([]byte(out), &iso) != nil || iso.Kind != "isolation" || iso.Result != "findings" ||
		iso.Isolation == nil || !strings.Contains(out, `"unmapped-table"`) || !strings.Contains(out, "public.attachment") ||
		!strings.Contains(out, `"rls-off"`) || !strings.Contains(out, `"runtime-role-unnamed"`) {
		t.Fatalf("isolation: %d\n%s\n%s", code, out, errs)
	}
	// put it right: drop the stray table, protect note, give the runtime role, and let the check login read what the new
	// policy reads
	rt := "cli_rt_" + suffix
	t.Cleanup(func() { _, _ = su.Exec(context.Background(), "DROP ROLE IF EXISTS "+rt) })
	if _, err := app.Exec(ctx, `DROP TABLE attachment;
		ALTER TABLE note ENABLE ROW LEVEL SECURITY; ALTER TABLE note FORCE ROW LEVEL SECURITY;
		CREATE POLICY tenant ON note USING (EXISTS (SELECT 1 FROM notebook n WHERE n.id = note.notebook_id));
		CREATE ROLE `+rt+` LOGIN NOSUPERUSER NOBYPASSRLS; GRANT SELECT ON ALL TABLES IN SCHEMA public TO `+rt+`;
		INSERT INTO notebook VALUES (gen_random_uuid(), '`+orgA.String()+`', 'a again');
		INSERT INTO note SELECT gen_random_uuid(), id, 'x' FROM notebook WHERE org_id = '`+orgA.String()+`';`); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(notesManifest)
	fixed := filepath.Join(t.TempDir(), "notes-rt.json")
	_ = os.WriteFile(fixed, bytes.Replace(raw, []byte(`"protection": "rls"`),
		[]byte(`"protection": "rls", "runtime_role": "`+rt+`"`), 1), 0o600)
	// the grants again, now that a policy reads notebook's id from note's table
	code, grants, errs = runData(t, "grants", "--manifest", fixed, "--role", role, "--from-database",
		"--database-url-env", "CLI_DATA_OWNER")
	if code != 0 {
		t.Fatalf("grants: %d %s", code, errs)
	}
	stmts = nil
	for _, l := range strings.Split(grants, "\n") {
		if strings.HasPrefix(l, "GRANT") {
			stmts = append(stmts, l)
		}
	}
	if _, err := app.Exec(ctx, strings.Join(stmts, "\n")); err != nil {
		t.Fatalf("%v\n%s", err, grants)
	}
	code, out, errs = runData(t, "isolation", "--manifest", fixed, "--tenant", orgA.String(), "--tenant", orgB.String(),
		"--database-url-env", "CLI_DATA_CHECK")
	if code != 0 || !strings.Contains(out, "result: passed") || !strings.Contains(out, "does not show that the app sets") ||
		strings.Contains(out, "a again") {
		t.Fatalf("isolation, right: %d\n%s\n%s", code, out, errs)
	}
	// with one organisation the policies cannot be told from a login that sees nothing: unproven, and exit 1
	code, out, _ = runData(t, "isolation", "--manifest", fixed, "--tenant", orgA.String(), "--database-url-env",
		"CLI_DATA_CHECK")
	if code != 1 || !strings.Contains(out, "result: unproven") {
		t.Fatalf("isolation, one organisation: %d\n%s", code, out)
	}
	for _, args := range [][]string{{"--tenant", "nope"}, {"--run"}, {"--app", "notes", "--manifest", fixed}} {
		if code, _, _ := runData(t, append([]string{"isolation", "--manifest", fixed, "--database-url-env", "CLI_DATA_CHECK"},
			args...)...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}
