// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/datamap"
)

// maturad stands in for the server: it records what the CLI sent and answers as scripted by path.
type maturad struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string]string
	auth   []string
	reply  map[string]func(r *http.Request) (int, string)
	srv    *httptest.Server
}

func newMaturad(t *testing.T) *maturad {
	m := &maturad{reply: map[string]func(*http.Request) (int, string){}, bodies: map[string]string{}}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.RequestURI()
		m.mu.Lock()
		m.calls = append(m.calls, key)
		m.bodies[key] = string(b)
		m.auth = append(m.auth, r.Header.Get("Authorization"))
		h := m.reply[key]
		m.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		status, body := h(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(m.srv.Close)
	t.Setenv("MATURA_URL", m.srv.URL)
	t.Setenv("MATURA_TOKEN", "mop_test_token")
	return m
}

func (m *maturad) on(key string, status int, body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply[key] = func(*http.Request) (int, string) { return status, body }
}

func TestDataLoginSetSendsThePasswordFromTheEnvironmentOnly(t *testing.T) {
	m := newMaturad(t)
	m.on("PUT /admin/v1/apps/notes/data/main/logins/check", 200, `{"purpose":"check","secret_fingerprint":"fp-1"}`)
	t.Setenv("MATURA_DATA_PASSWORD", "s3cret-from-env")
	code, out, errs := runData(t, "login", "set", "--app", "notes", "--host", "10.0.0.5", "--database", "notes",
		"--username", "matura_check", "--sslmode", "disable")
	if code != 0 || !strings.Contains(out, "fp-1") || !strings.Contains(out, "matura data login test --app notes") ||
		strings.Contains(out+errs, "s3cret") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(m.bodies["PUT /admin/v1/apps/notes/data/main/logins/check"]), &sent); err != nil ||
		sent["password"] != "s3cret-from-env" || sent["host"] != "10.0.0.5" || sent["port"] != 5432.0 ||
		sent["sslmode"] != "disable" || sent["database"] != "notes" || sent["username"] != "matura_check" {
		t.Fatalf("sent %v %v", sent, err)
	}
	if m.auth[0] != "Bearer mop_test_token" {
		t.Fatalf("auth %q", m.auth[0])
	}
	// from a file
	pw := filepath.Join(t.TempDir(), "pw")
	_ = os.WriteFile(pw, []byte("from-file\n"), 0o600)
	t.Setenv("MATURA_DATA_PASSWORD", "")
	if code, _, errs = runData(t, "login", "set", "--app", "notes", "--host", "h", "--database", "d", "--username", "u",
		"--password-file", pw); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	if !strings.Contains(m.bodies["PUT /admin/v1/apps/notes/data/main/logins/check"], `"password":"from-file"`) {
		t.Fatalf("password file: %s", m.bodies["PUT /admin/v1/apps/notes/data/main/logins/check"])
	}
	// no password, no call
	m.calls = nil
	if code, _, errs = runData(t, "login", "set", "--app", "notes", "--host", "h", "--database", "d", "--username", "u"); code != 2 ||
		!strings.Contains(errs, "no password") || len(m.calls) != 0 {
		t.Fatalf("%d %q %v", code, errs, m.calls)
	}
	// the delete login is a person's: maturad says so to a token, and the CLI says what to do
	m.on("PUT /admin/v1/apps/notes/data/main/logins/delete", 403,
		`{"type":"urn:matura:problem:operator-token-scope","detail":"operator tokens cannot call this endpoint"}`)
	t.Setenv("MATURA_DATA_PASSWORD", "x")
	code, _, errs = runData(t, "login", "set", "--app", "notes", "--purpose", "delete", "--host", "h", "--database", "d", "--username", "u")
	if code != 2 || !strings.Contains(errs, "sign in as an operator") {
		t.Fatalf("%d %q", code, errs)
	}
	// maturad's no is exit 1
	m.on("PUT /admin/v1/apps/notes/data/main/logins/check", 422, `{"detail":"address 169.254.169.254 is a link-local"}`)
	if code, _, errs = runData(t, "login", "set", "--app", "notes", "--host", "169.254.169.254", "--database", "d", "--username", "u"); code != 1 ||
		!strings.Contains(errs, "link-local") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestDataLoginTestAndRemove(t *testing.T) {
	m := newMaturad(t)
	m.on("POST /admin/v1/apps/notes/data/main/logins/check/test", 200,
		`{"login":{"status":"failing"},"result":{"ok":false,"connected":true,"codes":["can-insert","bypassrls"],"proof_needed":true,"proven":false,"organisations_sampled":3,"findings":[],"tables":2}}`)
	code, out, _ := runData(t, "login", "test", "--app", "notes")
	if code != 1 || !strings.Contains(out, "cannot be used") || !strings.Contains(out, "can-insert, bypassrls") ||
		!strings.Contains(out, "seen to read a row: no (3 live organisations") {
		t.Fatalf("%d %q", code, out)
	}
	m.on("POST /admin/v1/apps/notes/data/main/logins/check/test", 200, `{"result":{"ok":true,"connected":true,"codes":[],"tables":2}}`)
	if code, out, _ = runData(t, "login", "test", "--app", "notes", "--json"); code != 0 || !strings.Contains(out, `"ok": true`) {
		t.Fatalf("%d %q", code, out)
	}
	m.on("DELETE /admin/v1/apps/notes/data/main/logins/check", 204, ``)
	if code, out, _ = runData(t, "login", "remove", "--app", "notes"); code != 0 || !strings.Contains(out, "removed the check login") {
		t.Fatalf("%d %q", code, out)
	}
	if code, _, errs := runData(t, "login", "frobnicate"); code != 2 || !strings.Contains(errs, "usage: matura data login") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs := runData(t, "login", "test"); code != 2 || !strings.Contains(errs, "--app is required") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestDataApprove(t *testing.T) {
	m := newMaturad(t)
	m.on("POST /admin/v1/apps/notes/data/main:approve", 200, `{"map_hash":"x"}`)
	if code, out, errs := runData(t, "approve", "--app", "notes", "--map-hash", "sha256:abc"); code != 0 ||
		!strings.Contains(out, "approved the map sha256:abc") || m.bodies["POST /admin/v1/apps/notes/data/main:approve"] != `{"map_hash":"sha256:abc"}` {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	// the hash taken from the manifest the person read
	_, lint, _ := runData(t, "lint", "--manifest", notesManifest, "--json")
	var l struct {
		Hashes map[string]string `json:"hashes"`
	}
	if err := json.Unmarshal([]byte(lint), &l); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := runData(t, "approve", "--app", "notes", "--manifest", notesManifest); code != 0 ||
		m.bodies["POST /admin/v1/apps/notes/data/main:approve"] != `{"map_hash":"`+l.Hashes["main"]+`"}` {
		t.Fatalf("%d %q %s", code, errs, m.bodies["POST /admin/v1/apps/notes/data/main:approve"])
	}
	m.on("POST /admin/v1/apps/notes/data/main:approve", 409, `{"detail":"the data map of main changed since you saw it"}`)
	if code, _, errs := runData(t, "approve", "--app", "notes", "--map-hash", "sha256:old"); code != 1 || !strings.Contains(errs, "changed since") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs := runData(t, "approve", "--app", "notes"); code != 2 || !strings.Contains(errs, "--map-hash or --manifest") {
		t.Fatalf("%d %q", code, errs)
	}
}

const verifiedRun = `{"id":"r1","app":"notes","service":"main","kind":"check","state":"succeeded","result":"verified","runner":"matura",
	"created_at":"2026-12-02T10:00:00Z","finished_at":"2026-12-02T10:00:01Z","counted":0,"remaining":0,
	"report":{"format":"matura.data.report/v1","kind":"check","result":"verified","tenant_id":"t1","map":{"hash":"sha256:m"},
		"tables":[{"table":"public.notebook","order":1,"counted":0,"kept":0,"remaining":0,"ms":3}],"findings":[],"totals":{}}}`

func TestDataRunWaitAndReport(t *testing.T) {
	m := newMaturad(t)
	path := "POST /admin/v1/tenants/t1/apps/notes/bindings/main/data-runs"
	m.on(path, 202, `{"id":"r1","state":"queued","kind":"check"}`)
	if code, out, _ := runData(t, "run", "--app", "notes", "--tenant", "t1"); code != 0 || !strings.Contains(out, "queued run r1") ||
		m.bodies[path] != `{"kind":"check"}` {
		t.Fatalf("%d %q %q", code, out, m.bodies[path])
	}
	// --wait polls until the run has finished, and exits 0 for a verified check
	polls := 0
	m.mu.Lock()
	m.reply["GET /admin/v1/data-runs/r1"] = func(*http.Request) (int, string) {
		if polls++; polls < 2 {
			return 200, `{"id":"r1","kind":"check","state":"running"}`
		}
		return 200, verifiedRun
	}
	m.mu.Unlock()
	code, out, errs := runData(t, "run", "--app", "notes", "--tenant", "t1", "--wait")
	if code != 0 || polls != 2 || !strings.Contains(out, "public.notebook") || !strings.Contains(out, "result: verified") {
		t.Fatalf("%d %d %q %q", code, polls, out, errs)
	}
	// rows remain: exit 1, and the report says which table
	m.on("GET /admin/v1/data-runs/r2", 200, strings.ReplaceAll(strings.ReplaceAll(verifiedRun, `"id":"r1"`, `"id":"r2"`),
		`"result":"verified"`, `"result":"rows_remain"`))
	if code, out, _ = runData(t, "report", "--run", "r2"); code != 1 || !strings.Contains(out, "result: rows_remain") {
		t.Fatalf("%d %q", code, out)
	}
	if code, out, _ = runData(t, "report", "--run", "r2", "--json"); code != 1 || !strings.Contains(out, `"result": "rows_remain"`) {
		t.Fatalf("%d %q", code, out)
	}
	// a plan is not a verdict: exit 0
	m.on("GET /admin/v1/data-runs/r3", 200, `{"id":"r3","app":"notes","kind":"plan","state":"succeeded","result":"counted"}`)
	if code, out, _ = runData(t, "report", "--run", "r3"); code != 0 || !strings.Contains(out, "plan run r3") {
		t.Fatalf("%d %q", code, out)
	}
	m.on("GET /admin/v1/data-runs/nope", 404, `{"detail":"not found"}`)
	if code, _, errs = runData(t, "report", "--run", "nope"); code != 2 || !strings.Contains(errs, "404") {
		t.Fatalf("%d %q", code, errs)
	}
	// a check where the service has no login is maturad's no
	m.on(path, 409, `{"detail":"the service has no registered check login"}`)
	if code, _, errs = runData(t, "run", "--app", "notes", "--tenant", "t1"); code != 1 || !strings.Contains(errs, "no registered check login") {
		t.Fatalf("%d %q", code, errs)
	}
	if code, _, errs = runData(t, "run", "--app", "notes"); code != 2 || !strings.Contains(errs, "--app and --tenant") {
		t.Fatalf("%d %q", code, errs)
	}
	_ = datamap.ReportFormat
}

func TestDataRunsList(t *testing.T) {
	m := newMaturad(t)
	m.on("GET /admin/v1/tenants/t1/apps/notes/bindings/main/data-runs", 200,
		`{"items":[{"id":"r2","kind":"check","state":"succeeded","result":"rows_remain","counted":6,"remaining":6,"created_at":"2026-12-02T10:00:00Z"},
		{"id":"r1","kind":"claim","state":"succeeded","result":"claimed","created_at":"2026-12-02T09:00:00Z"}],"next_cursor":""}`)
	code, out, _ := runData(t, "runs", "--app", "notes", "--tenant", "t1")
	if code != 0 || !strings.Contains(out, "rows_remain") || !strings.Contains(out, "claimed") || !strings.Contains(out, "r2") {
		t.Fatalf("%d %q", code, out)
	}
	m.on("GET /admin/v1/data-runs?held=true", 200, `{"items":[],"next_cursor":""}`)
	if code, out, _ = runData(t, "runs", "--held"); code != 0 || !strings.HasPrefix(out, "WHEN") {
		t.Fatalf("%d %q", code, out)
	}
	if code, _, _ = runData(t, "runs"); code != 2 {
		t.Fatalf("%d", code)
	}
}

func TestDataIsolationAsksMaturad(t *testing.T) {
	m := newMaturad(t)
	passed := `{"id":"r1","kind":"isolation","state":"succeeded","result":"passed","report":{"format":"matura.data.report/v1",
		"kind":"isolation","result":"passed","app":"notes","service":"main","map":{"hash":"sha256:ab"},"isolation":{
		"protection":"rls","rls_tables":1,"app_tables":0,"organisations_sampled":2,"function_shown":true,"open_checked":true,
		"checks":[{"code":"rls-leak","result":"pass","findings":0}],"tables":[{"table":"public.notebook","protection":"rls",
		"rls":true,"forced":true,"policies":1,"function":"shown"}],"findings":[]}}}`
	evidence := func(result string) string {
		return `{"app":"notes","declared":true,"services":[{"service":"main","has_login":true,"current":true,"fresh":true,
			"database_enforced":true,"latest":{"id":"r1","result":"` + result + `","finished_at":"2026-12-01T10:00:00Z","report":` +
			`{"format":"matura.data.report/v1","kind":"isolation","result":"` + result + `","app":"notes","service":"main",` +
			`"map":{"hash":"sha256:ab"},"isolation":{"protection":"rls","checks":[],"tables":[],"findings":[]}}},"running":null},
			{"service":"reports","has_login":false,"latest":null,"running":null}]}`
	}
	m.on("GET /admin/v1/apps/notes/isolation", 200, evidence("passed"))
	code, out, errs := runData(t, "isolation", "--app", "notes", "--service", "main")
	if code != 0 || !strings.Contains(out, "result: passed") || !strings.Contains(out, "database-enforced: yes") ||
		strings.Contains(out, "reports") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	// every service when none is named: the one with no login says so, and the exit is not 0 (it has no pass)
	code, out, _ = runData(t, "isolation", "--app", "notes")
	if code != 1 || !strings.Contains(out, "service reports: no check login is registered") {
		t.Fatalf("%d %q", code, out)
	}
	m.on("GET /admin/v1/apps/notes/isolation", 200, evidence("findings"))
	if code, _, _ = runData(t, "isolation", "--app", "notes", "--service", "main"); code != 1 {
		t.Fatalf("findings: %d", code)
	}
	// a new check: queued, then waited for
	m.on("POST /admin/v1/apps/notes/data/main/isolation-runs", 202, `{"id":"r1","kind":"isolation","state":"queued"}`)
	code, out, _ = runData(t, "isolation", "--app", "notes", "--run")
	if code != 0 || !strings.Contains(out, "queued isolation check r1") {
		t.Fatalf("%d %q", code, out)
	}
	m.on("GET /admin/v1/data-runs/r1", 200, passed)
	code, out, _ = runData(t, "isolation", "--app", "notes", "--run", "--wait")
	if code != 0 || !strings.Contains(out, "result: passed") || !strings.Contains(out, "public.notebook") {
		t.Fatalf("%d %q", code, out)
	}
	// maturad says no: the service has no login
	m.on("POST /admin/v1/apps/notes/data/main/isolation-runs", 409, `{"detail":"no registered check login"}`)
	if code, _, errs = runData(t, "isolation", "--app", "notes", "--run"); code != 1 || !strings.Contains(errs, "no registered check login") {
		t.Fatalf("%d %q", code, errs)
	}
	// an app with no data map
	m.on("GET /admin/v1/apps/plain/isolation", 200, `{"app":"plain","declared":false,"services":[]}`)
	if code, _, errs = runData(t, "isolation", "--app", "plain"); code != 1 || !strings.Contains(errs, "no data map") {
		t.Fatalf("%d %q", code, errs)
	}
	if m.auth[0] != "Bearer mop_test_token" {
		t.Fatalf("auth %q", m.auth[0])
	}
}
