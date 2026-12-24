// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain keeps the tests away from the sign-ins of whoever runs them.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "matura-test-home-*")
	if err != nil {
		panic(err)
	}
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		_ = os.Setenv(v, dir)
	}
	openBrowser = func(string) error { panic("a test opened a browser") }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// installation is a maturad and the sign-in server it names, on one address. The server does what Keycloak does with
// the realm's client matura-cli: the code flow with PKCE (S256) for a redirect to 127.0.0.1, and refresh tokens that work
// once.
type installation struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	n         int
	challenge map[string]string // code → PKCE challenge
	redirect  map[string]string // code → redirect URI
	access    string            // the access token that works now
	refresh   string            // the refresh token that works now
	made      []string          // every secret handed out
	lifetime  int               // of access tokens, in seconds
	grants    []string          // the grant types asked for
	asked     url.Values        // the last authorisation request
	revoked   int
	deny      string // an error the authorisation endpoint answers with
	acr       string
	says      string         // the issuer discovery names, when it is not the realm's
	config    map[string]any // GET /portal/config.json
	me        map[string]any // GET /v1/me
	stats     map[string]any // GET /admin/v1/stats
	other     http.HandlerFunc
}

func newInstallation(t *testing.T) *installation {
	t.Helper()
	i := &installation{t: t, challenge: map[string]string{}, redirect: map[string]string{}, lifetime: 300, acr: "2",
		me:    map[string]any{"user": map[string]any{"email": "ana@example.test"}, "operator": true},
		stats: map[string]any{}}
	i.srv = httptest.NewServer(http.HandlerFunc(i.serve))
	t.Cleanup(i.srv.Close)
	i.config = map[string]any{"auth": "oidc", "issuer": i.srv.URL + "/realms/matura", "client_id": "matura-console"}
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("MATURA_URL", i.srv.URL)
	t.Setenv("MATURA_TOKEN", "")
	t.Setenv("MATURA_TOKEN_COMMAND", "")
	t.Setenv("MATURA_DEV_USER", "")
	return i
}

func (i *installation) serve(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	const realm = "/realms/matura"
	issuer := i.srv.URL + realm
	switch r.URL.Path {
	case "/healthz/ready":
		w.WriteHeader(http.StatusNoContent)
	case "/portal/config.json":
		answer(200, i.config)
	case realm + "/.well-known/openid-configuration":
		answer(200, map[string]any{"issuer": cmp.Or(i.says, issuer), "authorization_endpoint": issuer + "/auth",
			"token_endpoint": issuer + "/token", "revocation_endpoint": issuer + "/revoke"})
	case realm + "/auth":
		q := r.URL.Query()
		i.asked = q
		to, err := url.Parse(q.Get("redirect_uri"))
		if err != nil || to.Scheme != "http" || to.Hostname() != "127.0.0.1" || q.Get("client_id") != "matura-cli" ||
			q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		back := url.Values{"state": {q.Get("state")}, "iss": {issuer}}
		if i.deny != "" {
			back.Set("error", i.deny)
			back.Set("error_description", "no <b>way</b>\x1b[31m")
		} else {
			code := i.secret("code")
			i.challenge[code], i.redirect[code] = q.Get("code_challenge"), q.Get("redirect_uri")
			back.Set("code", code)
		}
		to.RawQuery = back.Encode()
		http.Redirect(w, r, to.String(), http.StatusFound)
	case realm + "/token":
		_ = r.ParseForm()
		i.grants = append(i.grants, r.PostForm.Get("grant_type"))
		refuse := func() { // as if the server repeated what it was sent
			answer(400, map[string]any{"error": "invalid_grant", "error_description": "not active: " +
				r.PostForm.Get("refresh_token") + r.PostForm.Get("code")})
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			code := r.PostForm.Get("code")
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if i.challenge[code] == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != i.challenge[code] ||
				r.PostForm.Get("redirect_uri") != i.redirect[code] {
				refuse()
				return
			}
			delete(i.challenge, code)
		case "refresh_token":
			if got := r.PostForm.Get("refresh_token"); got == "" || got != i.refresh {
				i.refresh = "" // Keycloak ends the session of a refresh token that is used twice
				refuse()
				return
			}
		default:
			refuse()
			return
		}
		i.access, i.refresh = i.secret("access"), i.secret("refresh")
		answer(200, map[string]any{"access_token": i.access, "refresh_token": i.refresh, "expires_in": i.lifetime,
			"token_type": "Bearer"})
	case realm + "/revoke":
		_ = r.ParseForm()
		if r.PostForm.Get("token") == i.refresh && r.PostForm.Get("client_id") == "matura-cli" {
			i.refresh = ""
			i.revoked++
		}
		w.WriteHeader(http.StatusOK)
	default:
		if i.other != nil && r.Header.Get("Authorization") != "Bearer "+i.access {
			i.other(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+i.access || i.access == "" {
			answer(401, map[string]any{"type": problemPrefix + "unauthenticated",
				"detail": "invalid access token " + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
			return
		}
		switch r.URL.Path {
		case "/v1/me":
			answer(200, i.me)
		case "/admin/v1/stats":
			answer(200, i.stats)
		case "/admin/v1/readiness":
			answer(200, fixedReport())
		default:
			http.NotFound(w, r)
		}
	}
}

// secret makes a token or a code. An access token looks like a JWT with the acr.
func (i *installation) secret(kind string) string {
	i.n++
	s := fmt.Sprintf("SECRET-%s-%d", kind, i.n)
	if kind == "access" {
		payload, _ := json.Marshal(map[string]any{"acr": i.acr, "jti": s})
		s = "SECRETheader." + base64.RawURLEncoding.EncodeToString(payload) + ".sig" + s
	}
	i.made = append(i.made, s)
	return s
}

// quiet fails the test when a text holds anything that was handed out.
func (i *installation) quiet(texts ...string) {
	i.t.Helper()
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, text := range texts {
		for _, s := range i.made {
			if strings.Contains(text, s) {
				i.t.Errorf("a secret was printed (%s):\n%s", s, text)
			}
		}
	}
}

// browse has the browser that login opens fetch the address and follow it back.
func browse(t *testing.T) (pages func() []string) {
	t.Helper()
	var got []string
	old := openBrowser
	var wg sync.WaitGroup
	openBrowser = func(address string) error {
		wg.Go(func() {
			res, err := http.Get(address)
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			got = append(got, fmt.Sprint(res.StatusCode, " ", res.Header.Get("Cache-Control"), " ", string(b)))
		})
		return nil
	}
	t.Cleanup(func() { wg.Wait(); openBrowser = old })
	return func() []string { wg.Wait(); return got }
}

func runMatura(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func (i *installation) signIn() string {
	i.t.Helper()
	browse(i.t)
	code, out, errs := runMatura("login")
	if code != 0 {
		i.t.Fatalf("login: exit %d\n%s%s", code, out, errs)
	}
	i.quiet(out, errs)
	path, _ := loginPath(i.srv.URL)
	return path
}

// TestLogin: the browser signs the operator in with PKCE, the tokens are kept for their owner only and shown to nobody,
// and the commands use them.
func TestLogin(t *testing.T) {
	i := newInstallation(t)
	pages := browse(t)
	code, out, errs := runMatura("login")
	if code != 0 || out != "signed in to "+i.srv.URL+" as ana@example.test\n" {
		t.Fatalf("login: exit %d\n%s%s", code, out, errs)
	}
	i.quiet(out, errs)
	if i.asked.Get("acr_values") != "2" || i.asked.Get("scope") != "openid" || len(i.asked.Get("state")) < 40 ||
		strings.Contains(i.asked.Get("scope"), "offline") {
		t.Errorf("asked for %v", i.asked)
	}
	path, _ := loginPath(i.srv.URL)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := os.Stat(filepath.Dir(path))
	if runtime.GOOS != "windows" && (info.Mode().Perm() != 0o600 || dir.Mode().Perm() != 0o700) {
		t.Errorf("modes: file %o, directory %o", info.Mode().Perm(), dir.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Errorf("left beside the sign-in: %v", entries)
	}

	if code, out, errs = runMatura("check", "--json"); code != 0 {
		t.Fatalf("check with the sign-in: %d %s", code, errs)
	}
	i.quiet(out, errs)

	// the environment wins
	t.Setenv("MATURA_TOKEN", "SECRET-from-the-environment")
	if code, out, errs = runMatura("check"); code != 2 || !strings.Contains(errs, "401") ||
		strings.Contains(out+errs, "SECRET-from-the-environment") {
		t.Errorf("MATURA_TOKEN before the sign-in: %d %s", code, errs)
	}
	t.Setenv("MATURA_TOKEN", "")

	// the page says nothing of what came with it
	if got := pages(); len(got) != 1 || !strings.HasPrefix(got[0], "200 no-store ") || strings.Contains(got[0], "SECRET") {
		t.Errorf("the page: %q", got)
	}
}

// TestLoginRenews: a token about to expire is renewed once, also by commands that run at the same time, and what the
// server refuses for good ends the sign-in.
func TestLoginRenews(t *testing.T) {
	i := newInstallation(t)
	i.lifetime = 30 // under the margin: every use renews
	path := i.signIn()
	i.grants = nil
	if code, _, errs := runMatura("check", "--json"); code != 0 || len(i.grants) != 1 || i.grants[0] != "refresh_token" {
		t.Fatalf("renewed: exit %d, %v\n%s", code, i.grants, errs)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the renewed sign-in: %v %v", info, err)
	}

	i.lifetime, i.grants = 300, nil
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			l, err := keptLogin(i.srv.URL)
			if err != nil || l == nil {
				t.Errorf("no sign-in: %v", err)
				return
			}
			if _, err := l.token(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(i.grants) != 1 {
		t.Errorf("eight commands renewed the sign-in %d times", len(i.grants))
	}

	// a lock a killed command left is taken over
	expire(t, path)
	lock := path + ".lock"
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleLock)
	_ = os.Chtimes(lock, old, old)
	if code, _, errs := runMatura("check", "--json"); code != 0 {
		t.Errorf("with a stale lock: %d %s", code, errs)
	}

	expire(t, path)
	i.refresh = "" // the session is over
	code, out, errs := runMatura("check")
	if code != 2 || !strings.Contains(errs, "run `matura login` again") {
		t.Errorf("ended: exit %d\n%s", code, errs)
	}
	i.quiet(out, errs)
	if _, err := os.Stat(path); err == nil {
		t.Error("a sign-in that is over is kept")
	}
}

func expire(t *testing.T, path string) {
	t.Helper()
	l, err := readLogin(path)
	if err != nil || l == nil {
		t.Fatalf("%v %v", l, err)
	}
	l.ExpiresAt = time.Now()
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
}

// TestLoginRenewalErrorsHoldNoSecret: a server that is down or repeats what it was sent.
func TestLoginRenewalErrorsHoldNoSecret(t *testing.T) {
	i := newInstallation(t)
	path := i.signIn()
	l, _ := readLogin(path)
	l.ExpiresAt, l.TokenEndpoint = time.Now(), "http://127.0.0.1:1/token"
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runMatura("check")
	if code != 2 || !strings.Contains(errs, "renewing your sign-in") {
		t.Errorf("exit %d %s", code, errs)
	}
	i.quiet(out, errs)
	if _, err := os.Stat(path); err != nil {
		t.Error("a server that is down ended the sign-in")
	}
	_, err := askToken(context.Background(), i.srv.URL+"/realms/matura/token", url.Values{"grant_type": {"refresh_token"},
		"refresh_token": {"SECRET-of-mine"}})
	if err == nil || strings.Contains(err.Error(), "SECRET-of-mine") || !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("the refusal: %v", err)
	}
}

// TestLoginGoesToItsOwnMaturadOnly: a kept sign-in is not sent to another address, nor used when others can read it.
func TestLoginGoesToItsOwnMaturadOnly(t *testing.T) {
	i := newInstallation(t)
	path := i.signIn()
	var sent []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	if code, _, errs := runMatura("check", "--url", other.URL); code != 2 || !strings.Contains(errs, "matura login") {
		t.Errorf("another address: %d %s", code, errs)
	}
	// the same file name, another address in it
	l, _ := readLogin(path)
	l.URL = strings.Replace(l.URL, "http://", "https://", 1)
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	if kept, err := keptLogin(i.srv.URL); kept != nil || err != nil {
		t.Errorf("the sign-in of %s is used for %s", l.URL, i.srv.URL)
	}
	if len(sent) != 1 || sent[0] != "" {
		t.Errorf("sent to another maturad: %q", sent)
	}
	if runtime.GOOS == "windows" {
		return
	}
	l.URL = i.srv.URL
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := runMatura("check"); code != 2 || !strings.Contains(errs, "can be read by others") {
		t.Errorf("a file others can read: %d %s%s", code, out, errs)
	}
	if code, _, _ := runMatura("logout"); code != 0 {
		t.Error("it cannot be signed out of")
	}
}

// TestLoginRefusals: what is not a sign-in keeps nothing.
func TestLoginRefusals(t *testing.T) {
	kept := func(i *installation) bool {
		path, _ := loginPath(i.srv.URL)
		_, err := os.Stat(path)
		return err == nil
	}
	t.Run("the person or the server says no", func(t *testing.T) {
		i := newInstallation(t)
		browse(t)
		i.deny = "access_denied"
		code, out, errs := runMatura("login")
		if code != 1 || !strings.Contains(errs, "access_denied") || strings.Contains(errs, "\x1b") || kept(i) {
			t.Errorf("exit %d %q %q", code, out, errs)
		}
	})
	t.Run("maturad does not take it", func(t *testing.T) {
		i := newInstallation(t)
		browse(t)
		i.other = nil
		inner := i.srv.Config.Handler
		i.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/me" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"not ` + r.Header.Get("Authorization") + `"}`))
				return
			}
			inner.ServeHTTP(w, r)
		})
		code, out, errs := runMatura("login")
		if code != 1 || !strings.Contains(errs, "maturad does not take it") || kept(i) || i.revoked != 1 {
			t.Errorf("exit %d, revoked %d: %s", code, i.revoked, errs)
		}
		i.quiet(out, errs)
	})
	t.Run("nobody signs in", func(t *testing.T) {
		i := newInstallation(t)
		code, out, errs := runMatura("login", "--no-browser", "--timeout", "300ms")
		if code != 1 || !strings.Contains(errs, "nobody signed in") || !strings.Contains(errs, "/realms/matura/auth?") || kept(i) {
			t.Errorf("exit %d %s%s", code, out, errs)
		}
	})
	t.Run("a development installation", func(t *testing.T) {
		i := newInstallation(t)
		i.config["auth"] = "dev"
		if code, _, errs := runMatura("login"); code != 2 || !strings.Contains(errs, "MATURA_DEV_USER") {
			t.Errorf("exit %d %s", code, errs)
		}
	})
	t.Run("another issuer than maturad names", func(t *testing.T) {
		i := newInstallation(t)
		i.says = "https://evil.example.test/realms/matura"
		if code, _, errs := runMatura("login"); code != 2 || !strings.Contains(errs, "says it is https://evil") {
			t.Errorf("exit %d %s", code, errs)
		}
	})
	t.Run("without TLS", func(t *testing.T) {
		i := newInstallation(t)
		if code, _, errs := runMatura("login", "--url", "http://id.example.test"); code != 2 || !strings.Contains(errs, "https") {
			t.Errorf("maturad: exit %d %s", code, errs)
		}
		i.config["issuer"] = "http://login.example.test/realms/matura"
		if code, _, errs := runMatura("login"); code != 2 || !strings.Contains(errs, "https") {
			t.Errorf("the sign-in server: exit %d %s", code, errs)
		}
	})
}

// TestCallback: only the answer with the state counts; a page elsewhere that calls the port neither signs anyone in nor
// ends the wait.
func TestCallback(t *testing.T) {
	got := make(chan signInResult, 1)
	srv := httptest.NewServer(callback("the-state", "https://id.example.test/realms/matura", got))
	defer srv.Close()
	get := func(path string) int {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for path, want := range map[string]int{"/callback?code=x": 400, "/callback?code=x&state=other": 400,
		"/callback?error=access_denied": 400, "/": 404, "/favicon.ico": 404,
		"/callback?code=x&state=the-state&iss=https://evil.example.test": 400} {
		if status := get(path); status != want {
			t.Errorf("%s: %d, want %d", path, status, want)
		}
	}
	if len(got) != 0 {
		t.Fatalf("taken: %+v", <-got)
	}
	if get("/callback?code=mine&state=the-state&iss=https://id.example.test/realms/matura") != 200 ||
		get("/callback?code=second&state=the-state") != 200 {
		t.Error("the answer was refused")
	}
	if res := <-got; res.code != "mine" || res.err != nil || len(got) != 0 {
		t.Errorf("got %+v", res)
	}
}

func TestLogout(t *testing.T) {
	i := newInstallation(t)
	path := i.signIn()
	code, out, errs := runMatura("logout")
	if code != 0 || i.revoked != 1 || !strings.Contains(out, "signed out of "+i.srv.URL) {
		t.Fatalf("exit %d, revoked %d: %s%s", code, i.revoked, out, errs)
	}
	i.quiet(out, errs)
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 0 {
		t.Errorf("left: %v", entries)
	}
	if code, out, _ = runMatura("logout"); code != 0 || !strings.Contains(out, "not signed in") {
		t.Errorf("again: %d %s", code, out)
	}
	if code, _, errs = runMatura("check"); code != 2 || !strings.Contains(errs, "matura login") ||
		!strings.Contains(errs, "MATURA_DEV_USER") {
		t.Errorf("signed out: %d %s", code, errs)
	}

	// Keycloak does not answer: the sign-in is gone here all the same
	path = i.signIn()
	l, _ := readLogin(path)
	l.Revocation = "http://127.0.0.1:1/revoke"
	_ = l.save()
	code, out, errs = runMatura("logout")
	if _, err := os.Stat(path); code != 1 || err == nil {
		t.Errorf("exit %d, %v: %s", code, err, errs)
	}
	i.quiet(out, errs)
}

// TestImportWithTheKeptSignIn: an import renews the sign-in of matura login as it goes, and one that is over is exit 3.
func TestImportWithTheKeptSignIn(t *testing.T) {
	i := newInstallation(t)
	i.lifetime = 30
	i.signIn()
	inner := i.srv.Config.Handler
	var tokens []string
	i.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/v1/users:import" {
			inner.ServeHTTP(w, r)
			return
		}
		i.mu.Lock()
		defer i.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+i.access {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tokens = append(tokens, i.access)
		_, _ = w.Write([]byte(`{"created":1,"existing":0,"failed":0,"results":[]}`))
	})
	users := writeFile(t, "users.json", `[{"email":"a@x.test"},{"email":"b@x.test"}]`)
	code, out, errs := runMatura("import", "auth0", "--users", users, "--batch", "1")
	if code != 0 || len(tokens) != 2 || tokens[0] == tokens[1] {
		t.Fatalf("exit %d, %d tokens\n%s%s", code, len(tokens), out, errs)
	}
	i.quiet(out, errs)
	i.refresh = ""
	if code, _, errs = runMatura("import", "auth0", "--users", users); code != exitSignedOut || !strings.Contains(errs, "matura login") {
		t.Errorf("over: exit %d %s", code, errs)
	}
}
