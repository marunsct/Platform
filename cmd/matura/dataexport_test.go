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

func TestDataRLSPrintsTheStatements(t *testing.T) {
	code, out, errs := runData(t, "rls", "--manifest", notesManifest)
	if code != 0 || errs != "" {
		t.Fatalf("%d %q", code, errs)
	}
	for _, want := range []string{
		`DROP POLICY IF EXISTS "matura_tenant_isolation" ON "public"."notebook";`,
		`ALTER TABLE "public"."notebook" ENABLE ROW LEVEL SECURITY;`,
		`ALTER TABLE "public"."notebook" FORCE ROW LEVEL SECURITY;`,
		`ALTER TABLE "public"."note" FORCE ROW LEVEL SECURITY;`,
		`"public"."notebook"."org_id" = NULLIF(current_setting('app.tenant_id', true), '')::uuid`,
		`EXISTS (SELECT 1 FROM "public"."notebook" AS t1 WHERE t1."id" = "public"."note"."notebook_id"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the statements lack %s:\n%s", want, out)
		}
	}
	// it prints; with no database address it connects to nothing
	if strings.Contains(out, "CREATE ROLE") {
		t.Error("rls prints policies only")
	}
	// a map with no setting for the organisation's id cannot get policies
	raw, _ := os.ReadFile(notesManifest)
	path := filepath.Join(t.TempDir(), "m.json")
	_ = os.WriteFile(path, bytes.Replace(raw, []byte(`"session": {"app.tenant_id": "{tenant_id}"},`), nil, 1), 0o600)
	if code, _, errs = runData(t, "rls", "--manifest", path); code != 1 || !strings.Contains(errs, "session") {
		t.Fatalf("no session: %d %q", code, errs)
	}
	if code, _, _ = runData(t, "rls"); code != 2 {
		t.Fatalf("no manifest: %d", code)
	}
	// --check is the isolation check: with no database it says so
	if code, _, errs = runData(t, "rls", "--check", "--manifest", notesManifest, "--database-url-env", "CLI_DATA_NOTHING"); code != 2 ||
		!strings.Contains(errs, "no database URL") {
		t.Fatalf("--check: %d %q", code, errs)
	}
}

func TestDataExportOfflineChecks(t *testing.T) {
	id := uuid.NewString()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--tenant", "x", "--out", "o"}, "--tenant must be"},
		{[]string{"--tenant", id}, "--out is required"},
		{[]string{"--tenant", id, "--out", t.TempDir() + "/o", "--database-url-env", "CLI_DATA_NOTHING"}, "no database URL"},
	} {
		code, _, errs := runData(t, append([]string{"export", "--manifest", notesManifest}, tc.args...)...)
		if code != 2 || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: %d %q", tc.args, code, errs)
		}
	}
	// an app that exports for itself: the command says where, and reads nothing
	raw, _ := os.ReadFile(notesManifest)
	path := filepath.Join(t.TempDir(), "m.json")
	_ = os.WriteFile(path, bytes.Replace(raw, []byte(`"protection": "rls",`),
		[]byte(`"protection": "rls", "app_export": "https://notes.example/settings/export",`), 1), 0o600)
	code, out, errs := runData(t, "export", "--manifest", path, "--tenant", id)
	if code != 0 || !strings.Contains(out, "https://notes.example/settings/export") {
		t.Fatalf("linked: %d %q %q", code, out, errs)
	}
}

// TestDataExportAgainstPostgres exports one organisation with an export login made from what
// `matura data grants --purpose export --from-database` printed.
func TestDataExportAgainstPostgres(t *testing.T) {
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
	db, role := "cli_export_"+suffix, "cli_export_"+suffix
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
	u.User = url.UserPassword(role, "secret-pw-w10")
	exportURL := u.String()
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
INSERT INTO notebook SELECT gen_random_uuid(), o, 't-' || o FROM unnest(ARRAY['`+orgA.String()+`', '`+orgB.String()+
		`']::uuid[]) o, generate_series(1, 3);
INSERT INTO note SELECT gen_random_uuid(), id, 'TOPSECRET-' || title FROM notebook, generate_series(1, 4);
CREATE ROLE `+role+` LOGIN PASSWORD 'secret-pw-w10' NOSUPERUSER NOBYPASSRLS NOINHERIT;`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLI_EXPORT_OWNER", ownerURL)
	t.Setenv("CLI_EXPORT_LOGIN", exportURL)
	raw, _ := os.ReadFile(notesManifest)
	path := filepath.Join(t.TempDir(), "notes-secret.json")
	_ = os.WriteFile(path, bytes.Replace(raw, []byte(`{"name": "note", "column": "notebook_id", "parent": "notebook"}`),
		[]byte(`{"name": "note", "column": "notebook_id", "parent": "notebook", "secret": ["body"]}`), 1), 0o600)

	// the offline grants cannot know the columns
	if code, _, errs := runData(t, "grants", "--manifest", path, "--role", role, "--purpose", "export"); code != 2 ||
		!strings.Contains(errs, "--from-database") {
		t.Fatalf("offline export grants: %d %q", code, errs)
	}
	code, grants, errs := runData(t, "grants", "--manifest", path, "--role", role, "--purpose", "export", "--from-database",
		"--database-url-env", "CLI_EXPORT_OWNER")
	if code != 0 || strings.Contains(grants, `"body"`) || !strings.Contains(grants, `"title"`) {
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

	dir := filepath.Join(t.TempDir(), "out")
	code, out, errs := runData(t, "export", "--manifest", path, "--tenant", orgA.String(), "--out", dir,
		"--database-url-env", "CLI_EXPORT_LOGIN")
	if code != 0 || !strings.Contains(out, "15 rows in 2 files") {
		t.Fatalf("export: %d\n%s\n%s", code, out, errs)
	}
	var man datamap.ExportManifest
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || json.Unmarshal(b, &man) != nil || man.TenantID != orgA.String() || len(man.Tables) != 2 {
		t.Fatalf("manifest: %v %s", err, b)
	}
	for _, et := range man.Tables {
		f, err := os.ReadFile(filepath.Join(dir, et.File))
		if err != nil || int64(strings.Count(string(f), "\n")) != et.Rows {
			t.Fatalf("%s: %v", et.File, err)
		}
		if strings.Contains(string(f), "TOPSECRET") || strings.Contains(string(f), orgB.String()) {
			t.Errorf("%s holds a secret or another organisation's row", et.File)
		}
		if info, _ := os.Stat(filepath.Join(dir, et.File)); info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", et.File, info.Mode())
		}
	}
	if !strings.Contains(errs, man.MapHash) {
		t.Errorf("the person is not told to compare the map with the approved one: %q", errs)
	}
	// an organisation with no row: not proven without another's row to see, and empty with one
	none := []string{"export", "--manifest", path, "--tenant", uuid.NewString(), "--database-url-env", "CLI_EXPORT_LOGIN"}
	bare := filepath.Join(t.TempDir(), "bare")
	code, _, errs = runData(t, append(none, "--out", bare)...)
	if entries, _ := os.ReadDir(bare); code != 3 || !strings.Contains(errs, "NOT PROVEN: public.notebook") || len(entries) != 0 {
		t.Fatalf("nothing seen: %d %q %d files", code, errs, len(entries))
	}
	code, out, errs = runData(t, append(none, "--out", bare, "--sample-org", orgB.String())...)
	if code != 0 || !strings.Contains(out, "empty: ") {
		t.Fatalf("an organisation with no row: %d\n%s\n%s", code, out, errs)
	}
	if code, _, errs = runData(t, append(none, "--out", bare, "--sample-org", "x")...); code != 2 {
		t.Fatalf("a bad --sample-org: %d %q", code, errs)
	}
	// a folder that has files in it is not written to
	if code, _, errs = runData(t, "export", "--manifest", path, "--tenant", orgA.String(), "--out", dir,
		"--database-url-env", "CLI_EXPORT_LOGIN"); code != 2 || !strings.Contains(errs, "is not empty") {
		t.Fatalf("a used folder: %d %q", code, errs)
	}
	// a cap too small leaves nothing behind
	small := filepath.Join(t.TempDir(), "small")
	code, _, errs = runData(t, "export", "--manifest", path, "--tenant", orgA.String(), "--out", small, "--max-bytes", "50",
		"--database-url-env", "CLI_EXPORT_LOGIN")
	if entries, _ := os.ReadDir(small); code != 1 || !strings.Contains(errs, "nothing was kept") || len(entries) != 0 {
		t.Fatalf("a small cap: %d %q %d files", code, errs, len(entries))
	}
}
