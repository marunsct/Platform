// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/marunsct/Platform/sdk/go/maturasignin"
	"github.com/marunsct/Platform/sdk/go/maturatest"
)

const (
	acme = "0192b7a4-6000-7000-8000-00000000000a"
	beta = "0192b7a4-6000-7000-8000-00000000000b"
)

var organisations = map[string]string{"acme": acme, "beta": beta, acme: acme, beta: beta}

// realm is Keycloak and maturad for one app: whoever comes is Ada, signed in at once.
type realm struct {
	*httptest.Server
	issuer *maturatest.Issuer

	mu     sync.Mutex // guards the fields below
	perms  []string
	noList bool   // maturad does not list the organisations; set before the first request
	org    string // of the session
	acr    string
}

// grant gives Ada a permission, from the next token on.
func (f *realm) grant(permission string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.perms = append(f.perms, permission)
}

// signedInWith is the level of the last sign-in: "2" with a second factor.
func (f *realm) signedInWith() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.acr
}

func (f *realm) token(t *testing.T, org, acr string) string {
	slug := "acme"
	if org == beta {
		slug = "beta"
	}
	token, err := f.issuer.Token(maturatest.TokenOptions{TenantID: org, Tenant: slug, Perms: f.perms, UserID: "ada",
		Email: "ada@example.test", Extra: map[string]any{"acr": acr, "sid": "s"}})
	if err != nil {
		t.Error(err)
	}
	return token
}

// start runs the app against a realm of its own, and returns a browser that has not signed in.
func start(t *testing.T) (*realm, *browser) {
	t.Helper()
	mux := http.NewServeMux()
	f := &realm{Server: httptest.NewServer(mux), perms: []string{"note.read"}, org: acme, acr: "1"}
	t.Cleanup(f.Close)
	var err error
	if f.issuer, err = maturatest.NewIssuer(f.URL, "notes-go"); err != nil {
		t.Fatal(err)
	}
	answer := func(w http.ResponseWriter, body any) { _ = json.NewEncoder(w).Encode(body) }
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"issuer": f.URL, "authorization_endpoint": f.URL + "/auth", "token_endpoint": f.URL + "/token",
			"jwks_uri": f.URL + "/certs", "revocation_endpoint": f.URL + "/revoke", "end_session_endpoint": f.URL + "/logout"})
	})
	mux.HandleFunc("GET /certs", func(w http.ResponseWriter, _ *http.Request) { answer(w, f.issuer.JWKS()) })
	mux.HandleFunc("GET /auth", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		q := r.URL.Query()
		f.acr = max(q.Get("acr_values"), "1")
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"state": {q.Get("state")}, "iss": {f.URL}, "code": {"c"}}.Encode(),
			http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if org := organisations[r.FormValue("matura_tenant")]; org != "" {
			f.org = org
		}
		answer(w, map[string]any{"access_token": f.token(t, f.org, f.acr), "refresh_token": "r", "refresh_expires_in": 1800})
	})
	mux.HandleFunc("POST /logout", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /v1/me/tenants", func(w http.ResponseWriter, _ *http.Request) {
		if f.mu.Lock(); f.noList {
			w.WriteHeader(http.StatusBadGateway)
		}
		f.mu.Unlock()
		answer(w, map[string]any{"items": []map[string]any{{"id": acme, "slug": "acme", "name": "Acme", "selectable": true},
			{"id": beta, "slug": "beta", "name": "Beta <Ltd>", "selectable": true}}})
	})

	var app http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { app.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	if app, err = newApp(maturasignin.Options{Issuer: f.URL, ClientID: "notes-go", AppURL: srv.URL, MaturaURL: f.URL,
		SessionSecrets: [][]byte{[]byte(strings.Repeat("s", 32))}}); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	return f, &browser{t, srv.URL, &http.Client{Jar: jar}}
}

// browser follows redirects, as people's do.
type browser struct {
	t    *testing.T
	app  string
	http *http.Client
}

func (b *browser) send(r *http.Request) (status int, path, body string) {
	b.t.Helper()
	a, err := b.http.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	defer a.Body.Close()
	raw, _ := io.ReadAll(a.Body)
	return a.StatusCode, a.Request.URL.Path, string(raw)
}

func (b *browser) open(path string) (status int, at, body string) {
	b.t.Helper()
	r, _ := http.NewRequest(http.MethodGet, b.app+path, nil)
	r.Header.Set("Accept", "text/html")
	return b.send(r)
}

func (b *browser) post(origin, path string, form url.Values) (status int, at, body string) {
	b.t.Helper()
	r, _ := http.NewRequest(http.MethodPost, b.app+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", "text/html")
	r.Header.Set("Origin", origin)
	return b.send(r)
}

func shows(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(body, text) {
			t.Errorf("%q is not in %s", text, body)
		}
	}
}

func TestAMemberSignsInAndReads(t *testing.T) {
	_, b := start(t)
	_, _, body := b.open("/")
	shows(t, body, "<h1>Notes</h1>", ">Sign in</a>")
	status, at, body := b.open("/auth/sign-in")
	if status != http.StatusOK || at != "/notes" {
		t.Fatalf("%d at %s", status, at)
	}
	shows(t, body, "<h1>Notes of Acme</h1>", "Signed in as ada@example.test", "Switch to Beta &lt;Ltd&gt;", "No notes yet.",
		"Your role lets you read notes.")
	if strings.Contains(body, "Switch to Acme") || strings.Contains(body, "New note") {
		t.Error(body)
	}
	if status, _, _ := b.post(b.app, "/notes", url.Values{"text": {"x"}}); status != http.StatusForbidden {
		t.Errorf("a reader's note: %d", status)
	}
	_, at, _ = b.post(b.app, "/auth/sign-out", nil)
	if status, _, body := b.open("/healthz"); at != "/" || status != http.StatusOK {
		t.Errorf("signed out to %s; %d %s", at, status, body)
	}
	r, _ := http.NewRequest(http.MethodGet, b.app+"/api/notes", nil)
	if status, _, body := b.send(r); status != http.StatusUnauthorized {
		t.Errorf("signed out: %d %s", status, body)
	}
}

func TestNotesStayInTheirOrganisation(t *testing.T) {
	f, b := start(t)
	f.grant("note.write")
	b.open("/notes")
	_, at, body := b.post(b.app, "/notes", url.Values{"text": {"<b>plan</b>"}})
	if at != "/notes" {
		t.Error(at)
	}
	shows(t, body, "<li>&lt;b&gt;plan&lt;/b&gt;</li>", "New note")
	_, _, body = b.post(b.app, "/auth/switch", url.Values{"organisation": {"beta"}})
	shows(t, body, "Notes of Beta &lt;Ltd&gt;", "No notes yet.")

	// an agent's token, without a cookie
	r, _ := http.NewRequest(http.MethodGet, b.app+"/api/notes", nil)
	r.Header.Set("Authorization", "Bearer "+f.token(t, acme, "1"))
	if _, _, body = b.send(r); strings.TrimSpace(body) != `{"items":["\u003cb\u003eplan\u003c/b\u003e"],"organisation":"`+acme+`"}` {
		t.Error(body)
	}
	if status, _, _ := b.post("https://other.example", "/notes", url.Values{"text": {"x"}}); status != http.StatusForbidden {
		t.Errorf("another site's form: %d", status)
	}
	if status, _, _ := b.post(b.app, "/notes", url.Values{"text": {strings.Repeat("x", 20_000)}}); status != http.StatusRequestEntityTooLarge {
		t.Errorf("a large form: %d", status)
	}
}

func TestDeletingTakesThePermissionAndASecondFactor(t *testing.T) {
	f, b := start(t)
	if status, _, _ := b.open("/admin"); status != http.StatusForbidden {
		t.Errorf("a reader: %d", status)
	}
	f.grant("note.write")
	b.open("/auth/sign-in")
	b.post(b.app, "/notes", url.Values{"text": {"plan"}})
	if status, _, _ := b.post(b.app, "/admin", nil); status != http.StatusUnauthorized {
		t.Errorf("without a second factor: %d", status)
	}
	_, at, body := b.open("/admin") // by way of the realm
	if at != "/admin" || f.signedInWith() != "2" {
		t.Errorf("at %s with acr %s", at, f.signedInWith())
	}
	shows(t, body, "Delete all notes")
	_, _, body = b.post(b.app, "/admin", nil)
	shows(t, body, "No notes yet.")
}

func TestThePageWorksWithoutTheListOfOrganisations(t *testing.T) {
	f, b := start(t)
	f.noList = true
	status, _, body := b.open("/notes")
	if status != http.StatusOK || strings.Contains(body, "Switch to") {
		t.Errorf("%d %s", status, body)
	}
	shows(t, body, "Notes of acme")
}

func TestDoesNotStartWithoutASessionSecret(t *testing.T) {
	t.Setenv("MATURA_SESSION_SECRET", "")
	if err := run(); err == nil || !strings.Contains(err.Error(), "MATURA_SESSION_SECRET") {
		t.Fatal(err)
	}
}

// TestTheTwentyChecks needs matura-conformance: MATURA_CONFORMANCE_BIN, or bin/matura-conformance of this repository.
func TestTheTwentyChecks(t *testing.T) {
	bin := os.Getenv("MATURA_CONFORMANCE_BIN")
	if bin == "" {
		bin = "../../bin/matura-conformance"
		if _, err := os.Stat(bin); err != nil {
			if os.Getenv("CI") == "true" {
				t.Fatal("matura-conformance is not built")
			}
			t.Skip("matura-conformance is not built")
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := fmt.Sprintf("http://localhost:%d", l.Addr().(*net.TCPAddr).Port)
	cmd := exec.CommandContext(t.Context(), bin, "signin", "--app", origin, "--issuer-addr", "127.0.0.1:0", "--client-id", "notes-go",
		"--page", "/notes", "--forbidden", "/admin", "--step-up", "/admin", "--api", "/api/notes")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	said := bufio.NewReader(out)
	for line := ""; !strings.Contains(line, "MATURA_ISSUER="); {
		if line, err = said.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		for _, setting := range strings.Fields(line) {
			if name, value, ok := strings.Cut(setting, "="); ok {
				t.Setenv(name, value)
			}
		}
	}
	o, err := maturasignin.OptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	app, err := newApp(o)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(app)
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	report, _ := io.ReadAll(said)
	if _ = cmd.Wait(); !strings.Contains(string(report), "20 of 20 checks passed") {
		t.Errorf("%s", report)
	}
}
