// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestConformance runs "matura-conformance signin" (S1 to S20) against an app that uses the kit, with the session in the
// cookie and in a store. It needs the command: MATURA_CONFORMANCE_BIN, or bin/matura-conformance of this repository.
func TestConformance(t *testing.T) {
	bin := os.Getenv("MATURA_CONFORMANCE_BIN")
	if bin == "" {
		bin = "../../../bin/matura-conformance"
	}
	if _, err := os.Stat(bin); err != nil && os.Getenv("MATURA_CONFORMANCE_BIN") != "" {
		t.Fatal(err)
	} else if err != nil {
		t.Skip("matura-conformance is not built")
	}
	for _, c := range []struct {
		name   string
		store  Store
		passed int
	}{{"cookie", nil, 20}, {"store", NewMemoryStore(), 18}} { // S17 and S20 look into the cookie
		t.Run(c.name, func(t *testing.T) { checkApp(t, bin, c.store, c.passed) })
	}
}

func checkApp(t *testing.T, bin string, store Store, want int) {
	app, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	issuer := free.Addr().String()
	free.Close()
	origin := fmt.Sprintf("http://localhost:%d", app.Addr().(*net.TCPAddr).Port)
	cmd := exec.CommandContext(t.Context(), bin, "signin", "--json", "--app", origin, "--issuer-addr", issuer,
		"--client-id", "notes", "--forbidden", "/admin", "--step-up", "/admin", "--api", "/api/notes")
	var report strings.Builder
	cmd.Stdout = &report
	said, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(said)
	for lines.Scan() {
		if !strings.Contains(lines.Text(), "MATURA_ISSUER=") {
			continue
		}
		for _, setting := range strings.Fields(lines.Text()) {
			name, value, _ := strings.Cut(setting, "=")
			t.Setenv(name, value)
		}
		break
	}
	o, err := OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	o.Store = store
	kit, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	show := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := SessionFrom(r.Context()).Principal
		fmt.Fprintf(w, "%s in %s", p.Email, p.TenantSlug)
	})
	mux := http.NewServeMux()
	mux.Handle(kit.Prefix()+"/", kit.Handler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "Notes") })
	mux.Handle("GET /notes", kit.Require(show))
	mux.Handle("GET /admin", kit.Require(show, WithPermission("note.write"), WithStepUp()))
	mux.Handle("GET /api/notes", kit.Require(show, WithBearer()))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(app) }()
	defer srv.Close()

	rest, _ := io.ReadAll(said)
	failed := cmd.Wait()
	var r struct {
		OK     bool
		Passed int
		Checks []struct{ ID, Title, Status, Reason string }
	}
	if err := json.Unmarshal([]byte(report.String()), &r); err != nil {
		t.Fatalf("%v, %v: %s", failed, err, rest)
	}
	if !r.OK || r.Passed != want {
		t.Errorf("%d passed, want %d", r.Passed, want)
	}
	for _, c := range r.Checks {
		t.Logf("%-3s %-4s %s %s", c.ID, c.Status, c.Title, c.Reason)
	}
}
