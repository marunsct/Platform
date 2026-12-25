// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturatest"
)

const (
	acme   = "0192b7a4-6000-7000-8000-00000000000a"
	globex = "0192b7a4-6000-7000-8000-00000000000b"
	person = "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11"
)

var slugs = map[string]string{acme: "acme", globex: "globex"}

// plan is how the fake realm answers from now on.
type plan struct {
	life      time.Duration  // of access tokens from a code; refreshed ones live 5 minutes unless short
	short     bool           // refreshed ones live as long as the first
	org       string         // default acme; "-" none
	claims    map[string]any // more claims
	audience  string
	stranger  bool   // signed by another key
	iss       string // of the authorisation answer; "-" none
	refuse    string // authorisation answers and refreshes are refused: access_denied with this description
	refusals  int    // only the first so many authorisation requests are; 0 all
	status    int    // of every token answer, with body
	body      string
	atRefresh func(token string) // called before a refresh is answered, outside the lock
	noLogout  bool
}

// fakeRealm is the realm and maturad for one app.
type fakeRealm struct {
	*httptest.Server
	t      *testing.T
	tokens *maturatest.Issuer
	other  *maturatest.Issuer
	issuer string

	mu        sync.Mutex
	plan      plan
	codes     map[string]url.Values // the authorisation request of each code
	good      map[string]string     // refresh token → sid
	used      map[string]int        // how often each refresh token came
	requests  []url.Values
	refreshes []url.Values
	logouts   []url.Values
	revoked   []url.Values
	n         int
}

func newRealm(t *testing.T) *fakeRealm {
	f := &fakeRealm{t: t, codes: map[string]url.Values{}, good: map[string]string{}, used: map[string]int{}}
	mux := http.NewServeMux()
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	f.setIssuer(f.URL + "/realms/matura")
	const at = "/realms/matura/"
	mux.HandleFunc("GET "+at+".well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": f.issuer, "authorization_endpoint": f.issuer + "/auth",
			"token_endpoint": f.issuer + "/token", "jwks_uri": f.issuer + "/certs", "revocation_endpoint": f.issuer + "/revoke",
			"end_session_endpoint": f.issuer + "/logout", "authorization_response_iss_parameter_supported": true})
	})
	mux.HandleFunc("GET "+at+"certs", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(f.tokens.JWKS()) })
	mux.HandleFunc("GET "+at+"auth", f.authorize)
	mux.HandleFunc("POST "+at+"token", f.token)
	mux.HandleFunc("POST "+at+"logout", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = r.ParseForm()
		f.logouts = append(f.logouts, r.PostForm)
		if f.plan.noLogout {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delete(f.good, r.PostForm.Get("refresh_token"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST "+at+"revoke", func(_ http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = r.ParseForm()
		f.revoked = append(f.revoked, r.PostForm)
	})
	mux.HandleFunc("GET /v1/me/tenants", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"items":[{"id":%q,"slug":"acme","name":"Acme","selectable":true},
			{"id":%q,"slug":"globex","name":"Globex","selectable":false,"reason":"suspended","requires_mfa":true}]}`, acme, globex)
	})
	return f
}

// signers are two keys, made once: the realm's and a stranger's.
var signers = sync.OnceValue(func() (two [2]*maturatest.Issuer) {
	for i := range two {
		var err error
		if two[i], err = maturatest.NewIssuer("", "notes"); err != nil {
			panic(err)
		}
	}
	return two
})

func (f *fakeRealm) setIssuer(issuer string) {
	own, other := *signers()[0], *signers()[1]
	own.Issuer, other.Issuer = issuer, issuer
	f.tokens, f.other, f.issuer = &own, &other, issuer
}

func (f *fakeRealm) next(p plan) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plan = p
}

func (f *fakeRealm) authorize(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	f.requests = append(f.requests, q)
	a := url.Values{"state": {q.Get("state")}, "iss": {f.issuer}}
	if f.plan.iss == "-" {
		a.Del("iss")
	} else if f.plan.iss != "" {
		a.Set("iss", f.plan.iss)
	}
	if f.plan.refuse != "" {
		a.Set("error", "access_denied")
		a.Set("error_description", f.plan.refuse)
		if f.plan.refusals--; f.plan.refusals == 0 {
			f.plan.refuse = ""
		}
	} else {
		f.n++
		code := fmt.Sprintf("code-%d", f.n)
		f.codes[code] = q
		a.Set("code", code)
	}
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+a.Encode(), http.StatusFound)
}

func (f *fakeRealm) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := r.PostForm
	token := form.Get("refresh_token")
	f.mu.Lock()
	if token != "" {
		f.refreshes = append(f.refreshes, form)
		f.used[token]++
	}
	wait := f.plan.atRefresh
	f.mu.Unlock()
	if token != "" && wait != nil {
		wait(token)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	refuse := func(status int, code, description string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
	}
	p := f.plan
	if form.Get("client_id") != "notes" || form.Get("client_secret") != "app-secret" {
		refuse(401, "invalid_client", "")
		return
	}
	if p.status != 0 {
		w.WriteHeader(p.status)
		_, _ = io.WriteString(w, p.body)
		return
	}
	org, life, sid, claims := p.org, p.life, "", map[string]any{"acr": "1"}
	if org == "" {
		org = acme
	}
	if life == 0 {
		life = 5 * time.Minute
	}
	switch form.Get("grant_type") {
	case "authorization_code":
		q := f.codes[form.Get("code")]
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if q == nil || b64.EncodeToString(sum[:]) != q.Get("code_challenge") || form.Get("redirect_uri") != q.Get("redirect_uri") {
			refuse(400, "invalid_grant", "Code not valid")
			return
		}
		delete(f.codes, form.Get("code"))
		if q.Get("acr_values") == "2" {
			claims["acr"] = "2"
		}
		if slugs[q.Get("matura_tenant")] != "" {
			org = q.Get("matura_tenant")
		}
		f.n++
		sid = fmt.Sprintf("sid-%d", f.n)
	default:
		if sid = f.good[token]; sid == "" {
			refuse(400, "invalid_grant", "Token is not active")
			return
		}
		if p.refuse != "" {
			refuse(403, "access_denied", p.refuse)
			return
		}
		org = ""
		for id, slug := range slugs {
			if asked := form.Get("matura_tenant"); asked == id || asked == slug {
				org = id
			}
		}
		if org == "" {
			refuse(403, "access_denied", "not_a_member")
			return
		}
		delete(f.good, token)
		if !p.short {
			life = 5 * time.Minute
		}
	}
	claims["sid"] = sid
	maps.Copy(claims, p.claims)
	if org == "-" {
		org = ""
	}
	by := f.tokens
	if p.stranger {
		by = f.other
	}
	access, err := by.Token(maturatest.TokenOptions{UserID: person, TenantID: org, Tenant: slugs[org], Perms: []string{"note.read"},
		Roles: []string{"reader"}, Email: "ada@example.test", Name: "Ada", TTL: life, Audience: p.audience, Extra: claims})
	if err != nil {
		f.t.Error(err)
	}
	f.n++
	refresh := fmt.Sprintf("refresh-token-%d", f.n)
	f.good[refresh] = sid
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "refresh_token": refresh, "refresh_expires_in": 1800})
}

func (f *fakeRealm) count(of *[]url.Values) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(*of)
}

func (f *fakeRealm) lastOf(of *[]url.Values) url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(*of) == 0 {
		return url.Values{}
	}
	return (*of)[len(*of)-1]
}

// spentTwice says whether any refresh token was used twice.
func (f *fakeRealm) spentTwice() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(slices.Collect(maps.Values(f.used)), func(n int) bool { return n > 1 })
}

// testApp is an app that uses the kit, on a server of its own.
type testApp struct {
	*httptest.Server
	t     *testing.T
	realm *fakeRealm
	kit   *Kit
	errs  func() string
}

var testSecret = []byte("0123456789abcdef0123456789abcdef")

func newApp(t *testing.T, change func(*Options)) *testApp { return newAppAt(t, newRealm(t), change) }

func newAppAt(t *testing.T, f *fakeRealm, change func(*Options)) *testApp {
	t.Helper()
	mux := http.NewServeMux()
	a := &testApp{Server: httptest.NewServer(mux), t: t, realm: f}
	t.Cleanup(a.Close)
	var mu sync.Mutex
	var said strings.Builder
	a.errs = func() string { mu.Lock(); defer mu.Unlock(); return said.String() }
	o := Options{Issuer: f.issuer, ClientID: "notes", ClientSecret: "app-secret", AppURL: a.URL,
		SessionSecrets: [][]byte{testSecret}, MaturaURL: f.URL,
		OnError: func(_ *http.Request, err error) { mu.Lock(); defer mu.Unlock(); fmt.Fprintln(&said, err) }}
	if change != nil {
		change(&o)
	}
	var err error
	if a.kit, err = New(o); err != nil {
		t.Fatal(err)
	}
	show := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := SessionFrom(r.Context())
		p, _ := matura.PrincipalFrom(r.Context())
		fmt.Fprintf(w, "%s in %s", p.Email, s.Principal.TenantSlug)
	})
	mux.Handle(a.kit.Prefix()+"/", a.kit.Handler())
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "start") })
	mux.Handle("/notes", a.kit.Require(show))
	mux.Handle("GET /admin", a.kit.Require(show, WithPermission("note.read"), WithPermission("note.write")))
	mux.Handle("GET /secret", a.kit.Require(show, WithStepUp()))
	mux.Handle("GET /both", a.kit.Require(show, WithPermission("note.write"), WithStepUp()))
	mux.Handle("/api/notes", a.kit.Require(show, WithBearer(), WithPermission("note.read")))
	mux.Handle("GET /api/secret", a.kit.Require(show, WithBearer(), WithStepUp()))
	mux.Handle("GET /cached", a.kit.Require(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		fmt.Fprint(w, "one")
		w.(http.Flusher).Flush()
	})))
	return a
}

// answer is one answer with its body read.
type answer struct {
	*http.Response
	body string
}

func (a answer) to() string { return a.Header.Get("Location") }

func (a answer) String() string {
	return fmt.Sprintf("%s %s: %d %s %s", a.Request.Method, a.Request.URL.Path, a.StatusCode, a.to(), a.body)
}

type tab struct {
	app *testApp
	jar http.CookieJar
}

func (a *testApp) browser() *tab {
	jar, _ := cookiejar.New(nil)
	return &tab{a, jar}
}

// copied is a browser with the same cookies at this moment.
func (b *tab) copied() *tab {
	n := b.app.browser()
	u, _ := url.Parse(b.app.URL)
	n.jar.SetCookies(u, b.jar.Cookies(u))
	return n
}

func (b *tab) cookie(name string) string {
	u, _ := url.Parse(b.app.URL)
	for _, c := range b.jar.Cookies(u) {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

func (b *tab) session() string { return b.cookie(b.app.kit.names.session) }

func (b *tab) set(name, value string) {
	u, _ := url.Parse(b.app.URL)
	b.jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: "/"}})
}

var (
	page = []string{"Accept", "text/html", "Sec-Fetch-Mode", "navigate"}
	data = []string{"Accept", "application/json"}
)

func (b *tab) do(method, address string, form url.Values, headers ...string) answer {
	b.app.t.Helper()
	if strings.HasPrefix(address, "/") {
		address = b.app.URL + address
	}
	req, err := http.NewRequest(method, address, strings.NewReader(form.Encode()))
	if err != nil {
		b.app.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	c := http.Client{Jar: b.jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		b.app.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return answer{res, string(raw)}
}

func (b *tab) get(path string) answer  { b.app.t.Helper(); return b.do("GET", path, nil, page...) }
func (b *tab) json(path string) answer { b.app.t.Helper(); return b.do("GET", path, nil, data...) }

// post sends a form as the app's own page does; as is page or data.
func (b *tab) post(path string, form url.Values, as []string) answer {
	b.app.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	return b.do("POST", path, form, append(slices.Clone(as), "Origin", b.app.URL)...)
}

// follow goes where redirects lead, to the last answer.
func (b *tab) follow(a answer) answer {
	b.app.t.Helper()
	for range 12 {
		if a.to() == "" {
			return a
		}
		at, err := a.Request.URL.Parse(a.to())
		if err != nil {
			b.app.t.Fatal(err)
		}
		a = b.get(at.String())
	}
	b.app.t.Fatalf("the redirects do not end: %s", a)
	return a
}

func (b *tab) open(path string) answer { b.app.t.Helper(); return b.follow(b.get(path)) }

// land signs in as p says and stops at the callback's answer, with no page opened.
func (b *tab) land(p plan) answer {
	b.app.t.Helper()
	b.app.realm.next(p)
	a := b.get("/auth/sign-in?return_to=/notes")
	return b.get(b.get(a.to()).to())
}

func (a *testApp) signedIn(p plan) *tab {
	a.t.Helper()
	b := a.browser()
	if got := b.land(p); got.StatusCode != 303 || b.session() == "" {
		a.t.Fatalf("could not sign in: %s\n%s", got, a.errs())
	}
	return b
}

func (a answer) want(t *testing.T, status int, code string) {
	t.Helper()
	if a.StatusCode != status || a.Header.Get("Matura-Error") != code {
		t.Errorf("%s (%s), want %d %s", a, a.Header.Get("Matura-Error"), status, code)
	}
}

func (a answer) wantTo(t *testing.T, to string) {
	t.Helper()
	if a.StatusCode != 303 || a.to() != to {
		t.Errorf("%s, want 303 %s", a, to)
	}
}

func (a answer) wantBody(t *testing.T, body string) {
	t.Helper()
	if a.StatusCode != 200 || strings.TrimSpace(a.body) != body {
		t.Errorf("%s, want 200 %s", a, body)
	}
}
