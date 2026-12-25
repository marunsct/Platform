// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSignInCommand(t *testing.T) {
	// an app without sign-in: every check that is made fails, and says what to do
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) }))
	defer srv.Close()
	var out, info bytes.Buffer
	args := []string{"signin", "--app", srv.URL, "--client-id", "notes", "--issuer-addr", "127.0.0.1:0"}
	if code := run(append(args, "--json"), &out, &info); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, info.String())
	}
	var rep struct {
		OK              bool `json:"ok"`
		Failed, Skipped int
		Checks          []struct{ ID, Status, Reason, Fix string }
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.OK || rep.Failed != 18 || rep.Skipped != 2 || len(rep.Checks) != 20 || rep.Checks[0].Fix == "" {
		t.Errorf("report: %s", out.String())
	}
	for _, name := range []string{"MATURA_ISSUER=", "MATURA_CLIENT_ID=notes", "MATURA_CLIENT_SECRET=", "MATURA_APP_URL=" + srv.URL,
		"MATURA_SESSION_SECRET=", "MATURA_URL="} {
		if !strings.Contains(info.String(), name) {
			t.Errorf("the settings lack %s: %s", name, info.String())
		}
	}
	out.Reset()
	if code := run(args, &out, &info); code != 1 || !strings.Contains(out.String(), "S1   FAILED") ||
		!strings.HasSuffix(out.String(), "0 of 20 checks passed, 18 failed, 2 not tested\n") {
		t.Errorf("exit %d: %s", code, out.String())
	}
	for _, bad := range [][]string{{"signin"}, {"signin", "--app", "http://notes.example.com", "--issuer-addr", "127.0.0.1:0"},
		{"signin", "--app", srv.URL, "extra"}} {
		if code := run(bad, &out, &info); code != 2 {
			t.Errorf("%v: exit %d, want 2", bad, code)
		}
	}
}
