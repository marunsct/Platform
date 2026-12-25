// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/docs"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// inDirectory makes a directory of this name and works in it.
func inDirectory(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

func initialised(t *testing.T, args ...string) store.Manifest {
	t.Helper()
	code, out, errs := runApp(t, "", append([]string{"init"}, args...)...)
	if code != 0 {
		t.Fatalf("matura app init %q: exit %d\n%s%s", args, code, out, errs)
	}
	m, err := loadManifest("matura.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestAppInitWritesAManifestTheServerAccepts: as it is written, and with every flag; maturad registers it.
func TestAppInitWritesAManifestTheServerAccepts(t *testing.T) {
	inDirectory(t, "notes")
	m := initialised(t)
	if m.Slug != "notes" || m.Name != "Notes" || !m.Auth.PublicClient || m.DefaultRole != "reader" || m.OwnerRole != "admin" ||
		len(m.Auth.RedirectURIs) != 1 || m.Auth.RedirectURIs[0] != "http://localhost:8000/auth/callback" ||
		!slices.Equal(m.Auth.PostLogoutRedirectURIs, []string{"http://localhost:8000/"}) ||
		len(m.Roles) != 3 || len(m.Permissions) != 2 || m.Services != nil || m.Data != nil || m.Events != nil {
		t.Errorf("%+v", m)
	}
	raw, _ := os.ReadFile("matura.yaml")
	if !bytes.HasPrefix(raw, []byte("# yaml-language-server: $schema=./matura.schema.json\n")) || bytes.Contains(raw, []byte("tenancy")) {
		t.Errorf("%s", raw)
	}
	if schema, _ := os.ReadFile("matura.schema.json"); !bytes.Equal(schema, docs.ManifestSchema) {
		t.Error("the schema beside it is another")
	}

	inDirectory(t, "other")
	name := `Büro: "A" & 'B' #1 {x}` + "\u2028"
	m = initialised(t, "--slug", "123", "--name", name, "--confidential", "--no-schema",
		"--redirect", "https://a.example.com/cb?x=1,2]", "--redirect", "com.example.app:/cb")
	if m.Slug != "123" || m.Name != name || m.Auth.PublicClient || len(m.Auth.RedirectURIs) != 2 ||
		m.Auth.RedirectURIs[0] != "https://a.example.com/cb?x=1,2]" || m.Auth.RedirectURIs[1] != "com.example.app:/cb" {
		t.Errorf("%+v", m)
	}
	if raw, _ = os.ReadFile("matura.yaml"); bytes.Contains(raw, []byte("$schema")) {
		t.Errorf("--no-schema names a schema:\n%s", raw)
	}
	if _, err := os.Stat("matura.schema.json"); err == nil {
		t.Error("--no-schema wrote one")
	}

	inDirectory(t, "ledger")
	initialised(t)
	srv := realMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_DEV_USER", uuid.NewString())
	if code, out, errs := runApp(t, "", "apply", "matura.yaml"); code != 0 || !strings.Contains(out, "ledger: registered") {
		t.Errorf("exit %d\n%s%s", code, out, errs)
	}
}

// TestAppInitPostLogoutAddresses: the start page of every origin that sign-in returns to, once; an app of a phone has none.
func TestAppInitPostLogoutAddresses(t *testing.T) {
	for _, c := range []struct{ redirects, want []string }{
		{[]string{"https://a.example.com/cb?x=1", "com.example.app:/cb", "https://a.example.com/other/*", "http://localhost:3000/cb"},
			[]string{"https://a.example.com/", "http://localhost:3000/"}},
		{[]string{"com.example.app:/cb"}, nil},
	} {
		inDirectory(t, "notes")
		var args []string
		for _, r := range c.redirects {
			args = append(args, "--redirect", r)
		}
		if got := initialised(t, args...).Auth.PostLogoutRedirectURIs; !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.redirects, got, c.want)
		}
	}
}

// TestAppInitRefusesToOverwrite: neither file is replaced without --force, and then neither is written.
func TestAppInitRefusesToOverwrite(t *testing.T) {
	exists := func(name string) bool { _, err := os.Lstat(name); return err == nil }
	for _, name := range []string{"matura.yaml", "matura.schema.json"} {
		inDirectory(t, "notes")
		if err := os.WriteFile(name, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, errs := runApp(t, "", "init")
		if raw, _ := os.ReadFile(name); code != 2 || string(raw) != "mine" || !strings.Contains(errs, name) || !strings.Contains(errs, "--force") {
			t.Errorf("%s: exit %d %q, now %.20q", name, code, errs, raw)
		}
		if exists("matura.yaml") && exists("matura.schema.json") {
			t.Errorf("%s: the other file was written", name)
		}
		initialised(t, "--force")
	}
	// the schema of an earlier app in the same directory is no obstacle
	if code, _, errs := runApp(t, "", "init", "--out", "second.yaml", "--slug", "second"); code != 0 {
		t.Errorf("exit %d %s", code, errs)
	}
	// a link to nowhere is a file that exists
	dir := inDirectory(t, "linked")
	if err := os.Symlink(filepath.Join(dir, "target"), "matura.yaml"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runApp(t, "", "init"); code != 2 || exists("target") {
		t.Errorf("exit %d, written through a link: %v", code, exists("target"))
	}
}

func TestAppInitSlugFromDirectory(t *testing.T) {
	for dir, want := range map[string]string{
		"notes":         "notes",
		"My Notes  App": "my-notes-app",
		"3d_Viewer.":    "3d-viewer",
		"2024":          "2024",
		"null":          "null",
		strings.Repeat("a", 39) + "-" + strings.Repeat("b", 30): strings.Repeat("a", 39),
		"x":                      "x-app",
		"api":                    "api-app",
		"ノート":                    "my-app",
		"a\"; rm -rf $HOME\n: [": "a-rm-rf-home",
	} {
		inDirectory(t, dir)
		if m := initialised(t); m.Slug != want || !ids.ValidSlug(m.Slug) {
			t.Errorf("%q: slug %q, want %q", dir, m.Slug, want)
		}
	}
}

func TestAppInitRefusals(t *testing.T) {
	inDirectory(t, "notes")
	for _, args := range [][]string{{"--slug", "No"}, {"--slug", "admin"}, {"--name", "a\x00b"}, {"--name", "a\nb"}, {"--redirect", "/callback"},
		{"--redirect", ""}, {"--out", "no/such/directory/matura.yaml"}, {"--out", "a\nslug: b.yaml"},
		{"--out", "matura.schema.json"}, {"extra"}} {
		code, out, errs := runApp(t, "", append([]string{"init"}, args...)...)
		if left, _ := os.ReadDir("."); code != 2 || out != "" || errs == "" || len(left) != 0 {
			t.Errorf("%q: exit %d %q %q, left %v", args, code, out, errs, left)
		}
	}
}

func TestAppSchema(t *testing.T) {
	inDirectory(t, "notes")
	if code, out, errs := runApp(t, "", "schema"); code != 0 || out != string(docs.ManifestSchema) || errs != "" {
		t.Errorf("exit %d, %d bytes, %s", code, len(out), errs)
	}
	for range 2 { // again replaces it: this is how an editor gets a newer one
		if code, out, errs := runApp(t, "", "schema", "--out", "s.json"); code != 0 || out != "" {
			t.Errorf("exit %d %q %s", code, out, errs)
		}
	}
	if raw, _ := os.ReadFile("s.json"); !bytes.Equal(raw, docs.ManifestSchema) {
		t.Error("another schema")
	}
	if code, _, _ := runApp(t, "", "schema", "extra"); code != 2 {
		t.Errorf("exit %d", code)
	}
}
