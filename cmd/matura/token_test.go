// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestTokenCommands: an operator makes a token for a job against maturad itself. The token is in the file and nowhere
// else, works, is listed without itself, and stops when it is revoked.
func TestTokenCommands(t *testing.T) {
	srv := realMaturad(t)
	t.Setenv("MATURA_URL", srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_DEV_USER", uuid.NewString())
	file := filepath.Join(t.TempDir(), "token")
	code, out, errs := runMatura("token", "create", "--name", "pipeline", "--scope", "readiness:read,tenants:read", "--scope",
		"apps:write", "--expires-in", "24h", "--token-file", file)
	raw, err := os.ReadFile(file)
	token := strings.TrimSpace(string(raw))
	if code != 0 || err != nil || !strings.HasPrefix(token, "mop_") || strings.Contains(out+errs, token) {
		t.Fatalf("create: exit %d %v\n%s%s", code, err, out, errs)
	}
	if info, _ := os.Stat(file); runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode %o", info.Mode().Perm())
	}
	id := regexp.MustCompile(`[0-9a-f-]{36}`).FindString(out)

	for _, args := range [][]string{{"token", "list"}, {"token", "list", "--json"}} {
		code, out, errs = runMatura(args...)
		if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "pipeline") || strings.Contains(out, "mop_") ||
			!strings.Contains(out, "tenants:read") {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errs)
		}
	}

	t.Setenv("MATURA_TOKEN", token)
	if _, e, out := runDoctor(t); e.of("sign-in").Status != healthy || e.of("version").Status != healthy || strings.Contains(out, token) {
		t.Errorf("doctor with it: %+v", e)
	}
	// a token never makes or manages tokens, and what was not made leaves no file
	other := filepath.Join(t.TempDir(), "other")
	code, out, errs = runMatura("token", "create", "--name", "x", "--scope", "readiness:read", "--token-file", other)
	if _, err := os.Stat(other); code != 2 || err == nil || strings.Contains(out+errs, token) {
		t.Errorf("by a token: exit %d %v\n%s", code, err, errs)
	}
	t.Setenv("MATURA_TOKEN", "")

	// a file that exists is not written over, and no token is made
	code, _, errs = runMatura("token", "create", "--name", "second", "--scope", "readiness:read", "--token-file", file)
	if now, _ := os.ReadFile(file); code != 2 || string(now) != string(raw) || !strings.Contains(errs, "exists") {
		t.Errorf("an existing file: exit %d %s", code, errs)
	}
	if _, out, _ = runMatura("token", "list"); strings.Contains(out, "second") {
		t.Errorf("a token was made for it:\n%s", out)
	}
	// maturad's no is exit status 1
	if code, _, errs = runMatura("token", "create", "--name", "bad", "--scope", "everything", "--token-file", other); code != 1 {
		t.Errorf("an unknown scope: exit %d %s", code, errs)
	}

	if code, out, errs = runMatura("token", "revoke", id); code != 0 {
		t.Fatalf("revoke: exit %d %s%s", code, out, errs)
	}
	if _, out, _ = runMatura("token", "list"); !strings.Contains(out, "revoked") {
		t.Errorf("after revoking:\n%s", out)
	}
	t.Setenv("MATURA_TOKEN", token)
	if code, e, _ := runDoctor(t); code != 1 || e.of("sign-in").Status != broken {
		t.Errorf("a revoked token: exit %d %+v", code, e)
	}
}
