// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

const ledgerYAML = `# a manifest as a team keeps it in its repository
slug: ledger
name: Ledger
auth:
  redirect_uris: [http://localhost:8000/cb]
  public_client: true
roles:
  - { name: reader, permissions: [entry.read] }
default_role: reader
conformance:
  webhook_path: /events
  resources: [{ name: entries }]
`

// realMaturad is maturad's API on a test database, in development authentication.
func realMaturad(t *testing.T) *httptest.Server {
	t.Helper()
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(pool), api.DevAuthenticator{}, secrets.NewRing(local),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func runApp(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := appCmd(args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestAppApply: RL-1 from a script, against maturad itself.
func TestAppApply(t *testing.T) {
	srv := realMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_DEV_USER", uuid.NewString())
	file := writeFile(t, "ledger.yaml", ledgerYAML)
	expect := func(wantCode int, wants []string, stdin string, args ...string) string {
		t.Helper()
		code, out, stderr := runApp(t, stdin, args...)
		if code != wantCode {
			t.Fatalf("matura app %v: exit %d, want %d\n%s%s", args, code, wantCode, out, stderr)
		}
		for _, w := range wants {
			if !strings.Contains(out+stderr, w) {
				t.Fatalf("matura app %v lacks %q:\n%s%s", args, w, out, stderr)
			}
		}
		return out
	}
	expect(0, []string{"ledger: would be registered", `added    default_role: "reader"`, "role reader added: entry.read"}, "",
		"apply", "--dry-run", file)
	expect(0, []string{"ledger: would be registered"}, "", "apply", file, "--dry-run") // a flag after the file counts too
	expect(0, []string{"ledger: registered"}, "", "apply", file)
	expect(0, []string{"ledger: no changes"}, "", "apply", file)
	expect(0, []string{"ledger: no changes"}, ledgerYAML, "apply", "-")

	changed := strings.Replace(ledgerYAML, "name: Ledger", "name: Ledger 2", 1)
	asJSON := writeFile(t, "other.json", `{"slug":"other","auth":{"redirect_uris":["http://localhost/cb"],"public_client":true},
		"roles":[{"name":"user","permissions":["x.read"]}],"default_role":"user"}`)
	out := expect(0, []string{`"changed": true`}, "", "apply", "--json", writeFile(t, "ledger.yml", changed), asJSON)
	var answers []struct {
		App     struct{ Slug, Name string }
		Created bool
	}
	if err := json.Unmarshal([]byte(out), &answers); err != nil || len(answers) != 2 || answers[0].App.Name != "Ledger 2" ||
		answers[0].Created || answers[1].App.Slug != "other" || !answers[1].Created {
		t.Fatalf("--json: %v %+v\n%s", err, answers, out)
	}

	// a manifest maturad refuses is status 1, and the others are still applied
	bad := writeFile(t, "bad.yaml", "slug: bad\nauth: {redirect_uris: []}\nrolez: []\n")
	expect(1, []string{"bad.yaml: maturad answered 400", "rolez", "ledger: updated", `changed  name: "Ledger 2" -> "Ledger"`}, "",
		"apply", bad, file)

	// nothing is applied when one of the files cannot be used
	for name, content := range map[string]string{
		"empty.yaml":   "",
		"noslug.yaml":  "name: x\n",
		"two.yaml":     "slug: a\n---\nslug: b\n",
		"list.yaml":    "- slug: a\n",
		"broken.yaml":  "slug: [\n",
		"twice.yaml":   ledgerYAML,
		"numkeys.yaml": "slug: a\nconformance: { ? [1] : 2 }\n",
	} {
		code, out, stderr := runApp(t, "", "apply", file, writeFile(t, name, content))
		if code != 2 || out != "" || stderr == "" {
			t.Errorf("%s: exit %d, %q %q", name, code, out, stderr)
		}
	}
	expect(2, []string{"no such file"}, "", "apply", filepath.Join(t.TempDir(), "gone.yaml"))
	expect(2, []string{"usage: matura app apply"}, "", "apply")
	expect(2, []string{"usage: matura app apply"}, "", "delete")

	// not an operator, and unreachable, are status 2
	t.Setenv("MATURA_DEV_USER", "")
	expect(2, []string{"401", "MATURA_TOKEN"}, "", "apply", file)
	expect(2, []string{"matura app apply:"}, "", "apply", "--url", "http://127.0.0.1:1", file)
}

// TestAppApplyOldServerAndRedirects: a server that ignores dry_run is reported, and a redirect is not followed.
func TestAppApplyOldServerAndRedirects(t *testing.T) {
	var followed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/moved/"):
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		case r.URL.Path == "/elsewhere":
			followed = true
		default:
			_, _ = w.Write([]byte(`{"app":{},"changed":true}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MATURA_TOKEN", "op-token")
	file := writeFile(t, "ledger.yaml", ledgerYAML)
	if code, _, stderr := runApp(t, "", "apply", "--url", srv.URL, "--dry-run", file); code != 2 || !strings.Contains(stderr, "APPLIED") {
		t.Fatalf("old server: %d %s", code, stderr)
	}
	if code, _, stderr := runApp(t, "", "apply", "--url", srv.URL+"/moved", file); code != 2 || followed {
		t.Fatalf("redirect: %d followed=%v %s", code, followed, stderr)
	}
}
