// SPDX-License-Identifier: Apache-2.0

package datamap

// Tests of the folders and files the agent removes (ADR 0012 §3.5, package W8). The first half needs no database: the
// name rule, the place of a root, and what removal does with ".." names, absolute paths and symbolic links. The second
// half runs the whole of RemoveFiles against a real Postgres (MATURA_TEST_DATABASE_URL) and checks that the other
// organisation's folders, and everything outside the roots, are byte for byte what they were.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestValidFolderName(t *testing.T) {
	for _, ok := range []string{"a", "Project_1", "7f3e2c1a-0000-4000-8000-000000000001", strings.Repeat("x", 128)} {
		if !ValidFolderName(ok) {
			t.Errorf("%q should be a name", ok)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", "a\\b", "/etc", "../x", "a b", "a.b", "~", "a\x00b", "C:",
		"é", "a\n", strings.Repeat("x", 129)} {
		if ValidFolderName(bad) {
			t.Errorf("%q must not be a name", bad)
		}
	}
}

func TestOpenFilesRootRefusals(t *testing.T) {
	for _, dir := range []string{"", "relative/dir", "/", "/does/not/exist/at/all"} {
		if r, err := OpenFilesRoot("projects", dir); err == nil {
			_ = r.Close()
			t.Errorf("%q was opened", dir)
		}
	}
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenFilesRoot("projects", file); err == nil {
		_ = r.Close()
		t.Error("a file was opened as a root")
	}
}

// layout builds a root with a folder per project, a folder of another's beside it, and a secret outside.
func layout(t *testing.T) (root *FilesRoot, base string) {
	t.Helper()
	base = t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"root/mine/deep", "root/other", "outside/secret-dir"} {
		must(os.MkdirAll(filepath.Join(base, d), 0o755))
	}
	for _, f := range []string{"root/mine/a.txt", "root/mine/deep/b.txt", "root/other/c.txt", "outside/secret.txt",
		"outside/secret-dir/d.txt", "root/file1", "root/file2"} {
		must(os.WriteFile(filepath.Join(base, f), []byte("x"), 0o600))
	}
	r, err := OpenFilesRoot("projects", filepath.Join(base, "root"))
	must(err)
	t.Cleanup(func() { _ = r.Close() })
	return r, base
}

func exists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Lstat(p)
	return err == nil
}

func TestRemoveFolderInsideRootOnly(t *testing.T) {
	r, base := layout(t)
	// a link inside the folder that points out of the root: removed as a link, never followed
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(base, "root/mine/escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside/secret.txt"), filepath.Join(base, "root/mine/filelink")); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Remove("mine", true); got != Removed || err != nil {
		t.Fatalf("remove mine: %v %v", got, err)
	}
	if exists(t, filepath.Join(base, "root/mine")) {
		t.Fatal("the folder is still there")
	}
	for _, kept := range []string{"root/other/c.txt", "outside/secret.txt", "outside/secret-dir/d.txt", "root/file1"} {
		if !exists(t, filepath.Join(base, kept)) {
			t.Errorf("%s was touched", kept)
		}
	}
	// again: nothing to do, no error
	if got, err := r.Remove("mine", true); got != Absent || err != nil {
		t.Fatalf("remove again: %v %v", got, err)
	}
}

func TestRemoveRefusesWhatCouldLeaveTheRoot(t *testing.T) {
	r, base := layout(t)
	// the folder itself is a link to a folder outside
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(base, "root/linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside/secret.txt"), filepath.Join(base, "root/filelinked")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		dir  bool
	}{
		{"..", true}, {"../outside", true}, {"a/b", true}, {base + "/outside", true}, {"/", true}, {"", true},
		{"mine/deep", true}, {".", true}, {"linked", true}, {"filelinked", false}, {"file1", true}, {"other", false},
		{"../outside/secret.txt", false},
	} {
		if got, _ := r.Remove(c.name, c.dir); got != Skipped {
			t.Errorf("Remove(%q, dir=%v) = %v, want Skipped", c.name, c.dir, got)
		}
	}
	for _, kept := range []string{"outside/secret.txt", "outside/secret-dir/d.txt", "root/mine/a.txt", "root/mine/deep/b.txt",
		"root/other/c.txt", "root/file1"} {
		if !exists(t, filepath.Join(base, kept)) {
			t.Errorf("%s was touched", kept)
		}
	}
	// a link in a name's place is left, not even removed
	if !exists(t, filepath.Join(base, "root/linked")) || !exists(t, filepath.Join(base, "root/filelinked")) {
		t.Error("a link was removed")
	}
	// a file for a file layout
	if got, err := r.Remove("file1", false); got != Removed || err != nil || exists(t, filepath.Join(base, "root/file1")) {
		t.Fatalf("file1: %v %v", got, err)
	}
	if !exists(t, filepath.Join(base, "root/file2")) {
		t.Error("file2 was touched")
	}
}

// A root that is replaced by a link after it was opened still points where it was opened.
func TestRootStaysWhereItWasOpened(t *testing.T) {
	r, base := layout(t)
	moved := filepath.Join(base, "moved")
	if err := os.Rename(filepath.Join(base, "root"), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(base, "root")); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Remove("mine", true); got != Removed {
		t.Fatalf("remove: %v", got)
	}
	if !exists(t, filepath.Join(base, "outside/secret.txt")) || exists(t, filepath.Join(moved, "mine")) {
		t.Error("the removal followed the new link")
	}
}

const filesMap = `{
	"delete": {"by": "agent"},
	"protection": "app",
	"tables": [
		{"name": "project", "column": "org_id"},
		{"name": "task", "column": "project_id", "parent": "project"},
		{"name": "attachment", "column": "project_id", "parent": "project"}
	],
	"files": [
		{"root": "projects", "layout": "folder-per-row", "table": "project", "column": "folder"},
		{"root": "exports", "layout": "file-per-row", "table": "attachment", "column": "stored_as"},
		{"root": "tenants", "layout": "folder-per-tenant"}
	]
}`

func TestRemoveFilesAgainstPostgres(t *testing.T) {
	d := newTestDB(t)
	a, b := uuid.New(), uuid.New()
	d.exec(t, strings.NewReplacer("A_ID", a.String(), "B_ID", b.String()).Replace(`
CREATE TABLE project (id uuid PRIMARY KEY, org_id uuid NOT NULL, folder text UNIQUE, kept boolean);
CREATE INDEX project_org ON project (org_id);
CREATE TABLE task (id uuid PRIMARY KEY, project_id uuid NOT NULL REFERENCES project(id));
CREATE INDEX task_project ON task (project_id);
CREATE TABLE attachment (id uuid PRIMARY KEY, project_id uuid NOT NULL REFERENCES project(id), stored_as text UNIQUE);
CREATE INDEX attachment_project ON attachment (project_id);
INSERT INTO project VALUES
	(gen_random_uuid(), 'A_ID', 'pa1', false), (gen_random_uuid(), 'A_ID', 'pa2', false),
	(gen_random_uuid(), 'A_ID', '..', false), (gen_random_uuid(), 'A_ID', 'a/b', false),
	(gen_random_uuid(), 'A_ID', '/etc', false), (gen_random_uuid(), 'A_ID', 'linkout', false),
	(gen_random_uuid(), 'A_ID', NULL, false), (gen_random_uuid(), 'A_ID', 'gone-already', false),
	(gen_random_uuid(), 'B_ID', 'pb1', false), (gen_random_uuid(), 'B_ID', 'pa1b', false);
INSERT INTO attachment SELECT gen_random_uuid(), id, 'att-' || folder FROM project WHERE folder IN ('pa1', 'pb1');
`))
	m := mapOf(t, filesMap)
	login := compile(t, d.super, m, LoginOwner)
	if !login.CanDelete() {
		t.Fatalf("findings: %s", jsonText(login.Findings))
	}

	base := t.TempDir()
	mk := func(rel string, files ...string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(base, rel), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(base, rel, f), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("projects/pa1", "f.txt")
	mk("projects/pa2/sub", "g.txt")
	mk("projects/pb1", "h.txt") // B's
	mk("projects/pa1b", "i.txt")
	mk("projects/stranger", "j.txt") // in no row
	mk("exports", "att-pa1", "att-pb1")
	mk("tenants/"+a.String(), "k.txt")
	mk("tenants/"+b.String(), "l.txt")
	mk("outside", "secret.txt")
	// the value 'linkout' names a link in the root that points outside it
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(base, "projects/linkout")); err != nil {
		t.Fatal(err)
	}
	roots := map[string]*FilesRoot{}
	for _, name := range []string{"projects", "exports", "tenants"} {
		r, err := OpenFilesRoot(name, filepath.Join(base, name))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		roots[name] = r
	}

	// a root with no place is refused before anything is removed
	if _, err := login.RemoveFiles(context.Background(), d.super, a, map[string]*FilesRoot{"projects": roots["projects"]},
		false, Options{}); !errors.Is(err, ErrRootMissing) || !exists(t, filepath.Join(base, "projects/pa1/f.txt")) {
		t.Fatalf("missing root: %v", err)
	}

	// the dry run counts and removes nothing
	dry, err := login.RemoveFiles(context.Background(), d.super, a, roots, true, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !exists(t, filepath.Join(base, "projects/pa1/f.txt")) || !exists(t, filepath.Join(base, "tenants/"+a.String())) {
		t.Fatal("the dry run removed something")
	}
	if got := dry[0]; got.Root != "projects" || got.Deleted != 0 || got.Skipped != 3 || got.Found < 4 {
		t.Fatalf("dry run report: %+v", dry)
	}

	rep, err := login.RemoveFiles(context.Background(), d.super, a, roots, false, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]FileReport{
		// pa1, pa2 removed; "..", "a/b", "/etc" skipped by the name rule; linkout skipped (a link); gone-already absent
		"projects": {Root: "projects", Found: 6, Deleted: 2, Skipped: 4},
		"exports":  {Root: "exports", Found: 1, Deleted: 1},
		"tenants":  {Root: "tenants", Found: 1, Deleted: 1},
	}
	for _, r := range rep {
		if r != want[r.Root] {
			t.Errorf("report of %s: %+v, want %+v", r.Root, r, want[r.Root])
		}
	}
	gone := []string{"projects/pa1", "projects/pa2", "exports/att-pa1", "tenants/" + a.String()}
	stay := []string{"projects/pb1/h.txt", "projects/pa1b/i.txt", "projects/stranger/j.txt", "exports/att-pb1",
		"tenants/" + b.String() + "/l.txt", "outside/secret.txt", "projects/linkout"}
	for _, p := range gone {
		if exists(t, filepath.Join(base, p)) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range stay {
		if !exists(t, filepath.Join(base, p)) {
			t.Errorf("%s was removed", p)
		}
	}
	// the rows are untouched: files go before rows, and RemoveFiles deletes none
	var n int
	if err := d.super.QueryRow(context.Background(), `SELECT count(*) FROM project`).Scan(&n); err != nil || n != 10 {
		t.Fatalf("rows: %d %v", n, err)
	}
	// repeating changes nothing and fails nothing
	rep, err = login.RemoveFiles(context.Background(), d.super, a, roots, false, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep {
		if r.Deleted != 0 || r.Failed != 0 {
			t.Errorf("the repeat removed or failed: %+v", r)
		}
	}
	// the folder names come from B's rows only for B
	names, err := login.FolderNames(context.Background(), d.super, b, m.Files[0], Options{})
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"pa1b", "pb1"}) {
		t.Fatalf("B's names: %v %v", names, err)
	}
}

// A row whose keep rule keeps it keeps its folder.
func TestFolderNamesLeaveKeptRows(t *testing.T) {
	d := newTestDB(t)
	a := uuid.New()
	d.exec(t, strings.ReplaceAll(`
CREATE TABLE project (id uuid PRIMARY KEY, org_id uuid NOT NULL, folder text UNIQUE, status text);
CREATE INDEX project_org ON project (org_id);
INSERT INTO project VALUES (gen_random_uuid(), 'A_ID', 'gone', 'open'), (gen_random_uuid(), 'A_ID', 'stays', 'audit');
`, "A_ID", a.String()))
	m := mapOf(t, `{"delete": {"by": "agent"}, "protection": "app",
		"tables": [{"name": "project", "column": "org_id", "keep": {"column": "status", "in": ["audit"]}}],
		"files": [{"root": "projects", "layout": "folder-per-row", "table": "project", "column": "folder"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	names, err := p.FolderNames(context.Background(), d.super, a, m.Files[0], Options{})
	if err != nil || !slices.Equal(names, []string{"gone"}) {
		t.Fatalf("names: %v %v", names, err)
	}
}

// A column of names that is not unique is refused before anything of any root is removed: a row of this organisation
// could hold the name of another organisation's folder (review of W8).
func TestFolderColumnMustBeUnique(t *testing.T) {
	d := newTestDB(t)
	a, b := uuid.New(), uuid.New()
	d.exec(t, strings.NewReplacer("A_ID", a.String(), "B_ID", b.String()).Replace(`
CREATE TABLE project (id uuid PRIMARY KEY, org_id uuid NOT NULL, folder text);
CREATE INDEX project_org ON project (org_id);
INSERT INTO project VALUES (gen_random_uuid(), 'A_ID', 'mine'), (gen_random_uuid(), 'A_ID', 'theirs'),
	(gen_random_uuid(), 'B_ID', 'theirs');
`))
	m := mapOf(t, `{"delete": {"by": "agent"}, "protection": "app", "tables": [{"name": "project", "column": "org_id"}],
		"files": [{"root": "tenants", "layout": "folder-per-tenant"},
			{"root": "projects", "layout": "folder-per-row", "table": "project", "column": "folder"}]}`)
	p := compile(t, d.super, m, LoginOwner)
	base := t.TempDir()
	roots := map[string]*FilesRoot{}
	for _, dir := range []string{"projects/mine", "projects/theirs", "tenants/" + a.String()} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"projects", "tenants"} {
		r, err := OpenFilesRoot(name, filepath.Join(base, name))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		roots[name] = r
	}
	for _, dry := range []bool{true, false} {
		if _, err := p.RemoveFiles(context.Background(), d.super, a, roots, dry, Options{}); !errors.Is(err, ErrFilesColumn) {
			t.Fatalf("dry %v: %v", dry, err)
		}
	}
	if _, err := p.FolderNames(context.Background(), d.super, a, m.Files[1], Options{}); !errors.Is(err, ErrFilesColumn) {
		t.Fatalf("names: %v", err)
	}
	for _, dir := range []string{"projects/mine", "projects/theirs", "tenants/" + a.String()} {
		if !exists(t, filepath.Join(base, dir)) {
			t.Fatalf("%s was removed", dir)
		}
	}
	// with a unique index (and so no shared name) the organisation's folders go
	d.exec(t, `UPDATE project SET folder = 'theirs2' WHERE org_id = '`+b.String()+`';
		CREATE UNIQUE INDEX project_folder ON project (folder)`)
	p = compile(t, d.super, m, LoginOwner)
	if _, err := p.RemoveFiles(context.Background(), d.super, a, roots, false, Options{}); err != nil {
		t.Fatal(err)
	}
	if exists(t, filepath.Join(base, "projects/mine")) || exists(t, filepath.Join(base, "tenants/"+a.String())) {
		t.Fatal("the organisation's folders are still there")
	}
}

// A login that cannot read the folder column is refused, and the grants of a delete login add the column.
func TestFolderColumnNeedsSelect(t *testing.T) {
	d := newTestDB(t)
	a := uuid.New()
	d.exec(t, `
CREATE TABLE project (id uuid PRIMARY KEY, org_id uuid NOT NULL, folder text UNIQUE);
CREATE INDEX project_org ON project (org_id);`)
	m := mapOf(t, `{"delete": {"by": "agent"}, "protection": "app", "tables": [{"name": "project", "column": "org_id"}],
		"files": [{"root": "projects", "layout": "folder-per-row", "table": "project", "column": "folder"}]}`)
	grants, err := Grants(m, PurposeDelete, "ROLE")
	if err != nil || !strings.Contains(grants, `"folder"`) {
		t.Fatalf("grants: %v\n%s", err, grants)
	}
	check, err := Grants(m, PurposeCheck, "ROLE")
	if err != nil || strings.Contains(check, `"folder"`) {
		t.Fatalf("a check login needs no folder column: %v\n%s", err, check)
	}
	role := d.role(t, "")
	// the key columns only: the folder column is missing
	d.exec(t, `GRANT USAGE ON SCHEMA public TO `+role+`; GRANT SELECT (org_id, id) ON public.project TO `+role+
		`; GRANT DELETE ON public.project TO `+role)
	c := d.connect(t, role, "pw")
	p := compile(t, c, m, LoginDelete)
	if _, err := p.FolderNames(context.Background(), c, a, m.Files[0], Options{}); err == nil ||
		!strings.Contains(err.Error(), "may not read") {
		t.Fatalf("folder column: %v", err)
	}
	d.exec(t, `GRANT SELECT (folder) ON public.project TO `+role)
	p = compile(t, c, m, LoginDelete)
	if _, err := p.FolderNames(context.Background(), c, a, m.Files[0], Options{}); err != nil {
		t.Fatalf("after the grant: %v", err)
	}
}
