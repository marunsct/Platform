// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// The checker of the sign-in kit (contract §13): it plays the realm and maturad for a running app, and drives the app as
// a browser would, over HTTP with cookies.

// SignInConfig is what a SignInChecker needs.
type SignInConfig struct {
	App      string // the app's origin, e.g. http://localhost:8000
	Issuer   *Issuer
	ClientID string // the app's client; default "app"
	Prefix   string // where the app mounts the kit; default /auth
	Page     string // a protected page that shows the signed-in address; default /notes
	// The routes below are optional: without them their checks are skipped or do less.
	Forbidden string // a page that needs a permission
	StepUp    string // a page that needs a second factor
	API       string // an address that accepts a bearer token
	// SessionSecrets is the value for MATURA_SESSION_SECRET: two secrets, separated by a comma. Default: fresh ones.
	SessionSecrets string
	Timeout        time.Duration // for each request to the app; default 20 s
}

// SignInResult is one check's outcome.
type SignInResult struct {
	ID     string `json:"id"` // S1 to S20
	Title  string `json:"title"`
	Status string `json:"status"`           // pass, fail or skip
	Reason string `json:"reason,omitempty"` // what was seen, or why it was skipped
	Fix    string `json:"fix,omitempty"`    // for a failed check
}

// SignInReport is the outcome of a run. OK is true when no check failed.
type SignInReport struct {
	App      string         `json:"app"`
	Issuer   string         `json:"issuer"`
	ClientID string         `json:"client_id"`
	OK       bool           `json:"ok"`
	Passed   int            `json:"passed"`
	Failed   int            `json:"failed"`
	Skipped  int            `json:"skipped"`
	Checks   []SignInResult `json:"checks"`
}

// Failures lists the ids of the failed checks.
func (r SignInReport) Failures() []string {
	var out []string
	for _, c := range r.Checks {
		if c.Status == Fail {
			out = append(out, c.ID)
		}
	}
	return out
}

// WriteText prints a line per check, with the fix under a failed one, and a summary.
func (r SignInReport) WriteText(w io.Writer) {
	for _, c := range r.Checks {
		switch c.Status {
		case Pass:
			fmt.Fprintf(w, "%-3s  ok      %s\n", c.ID, c.Title)
		case Skip:
			fmt.Fprintf(w, "%-3s  -       %s\n     not tested: %s\n", c.ID, c.Title, c.Reason)
		default:
			fmt.Fprintf(w, "%-3s  FAILED  %s\n     %s\n     fix: %s\n", c.ID, c.Title, c.Reason, c.Fix)
		}
	}
	fmt.Fprintf(w, "\n%d of %d checks passed", r.Passed, len(r.Checks))
	if r.Failed > 0 {
		fmt.Fprintf(w, ", %d failed", r.Failed)
	}
	if r.Skipped > 0 {
		fmt.Fprintf(w, ", %d not tested", r.Skipped)
	}
	fmt.Fprintln(w)
}

// SignInChecker runs the checks S1 to S20.
type SignInChecker struct {
	cfg      SignInConfig
	app      *url.URL
	names    cookieNames
	realm    *signInRealm
	secret   string // client secret
	keys     []sealKey
	a, b, c  testOrg // the person is in a and b, not in c
	http     *http.Client
	pageMark string // a query added to the page, to see that it survives the sign-in
}

// NewSignInChecker makes the test issuer sign people in for the app. Make it before the app starts, and start the app with
// Env.
func NewSignInChecker(cfg SignInConfig) (*SignInChecker, error) {
	app, err := appOrigin(cfg.App)
	if err != nil {
		return nil, err
	}
	if cfg.Issuer == nil {
		return nil, errors.New("conformance: a sign-in check needs an issuer")
	}
	for _, d := range []struct {
		to    *string
		value string
	}{{&cfg.ClientID, "app"}, {&cfg.Prefix, "/auth"}, {&cfg.Page, "/notes"}} {
		if *d.to == "" {
			*d.to = d.value
		}
	}
	cfg.Prefix = strings.TrimRight(cfg.Prefix, "/")
	for _, p := range []string{cfg.Prefix, cfg.Page, cfg.Forbidden, cfg.StepUp, cfg.API} {
		if p != "" && !strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("%q must be a path of the app, starting with /", p)
		}
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 20 * time.Second
	}
	if cfg.SessionSecrets == "" {
		cfg.SessionSecrets = newSessionSecret() + "," + newSessionSecret()
	}
	c := &SignInChecker{cfg: cfg, app: app, names: signInCookieNames(app), secret: randomHex(16), pageMark: "matura_check=1"}
	for s := range strings.SplitSeq(cfg.SessionSecrets, ",") {
		k, err := newSealKey(s, sessionInfo)
		if err != nil {
			return nil, err
		}
		c.keys = append(c.keys, k)
	}
	if len(c.keys) != 2 || c.keys[0].id == c.keys[1].id {
		return nil, errors.New("give two different session secrets, separated by a comma: S17 tests their rotation")
	}
	org := func(label string) testOrg {
		return testOrg{uuid.NewString(), "conformance-" + label + "-" + randomHex(4), "Conformance " + strings.ToUpper(label)}
	}
	c.a, c.b, c.c = org("a"), org("b"), org("c")
	person := principal{userID: uuid.NewString(), wid: uuid.NewString(), name: "Conformance Person",
		email: "person-" + randomHex(4) + "@conformance.test"}
	c.realm = cfg.Issuer.startRealm(cfg.ClientID, c.secret, app.String()+cfg.Prefix+"/callback", person, []testOrg{c.a, c.b})
	c.http = &http.Client{Timeout: cfg.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c, nil
}

func newSessionSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// Env are the settings to start the app with.
func (c *SignInChecker) Env() []string {
	return []string{"MATURA_ISSUER=" + c.cfg.Issuer.URL(), "MATURA_CLIENT_ID=" + c.cfg.ClientID, "MATURA_CLIENT_SECRET=" + c.secret,
		"MATURA_APP_URL=" + c.app.String(), "MATURA_SESSION_SECRET=" + c.cfg.SessionSecrets, "MATURA_URL=" + c.cfg.Issuer.Base()}
}

// errNotTested is why a check was not made.
type errNotTested string

func (e errNotTested) Error() string { return string(e) }

type signInCheck struct {
	title, fix string
	run        func(context.Context) error
}

func (c *SignInChecker) checks() []signInCheck {
	return []signInCheck{
		{"a page without a session goes to sign-in and comes back to the page, signed in",
			"mount the kit under " + c.cfg.Prefix + ", protect " + c.cfg.Page + " with require, and show the person's address on it (--page names another page)", c.s1},
		{"the session cookie is HttpOnly and SameSite=Lax and shows no token",
			"set HttpOnly, SameSite=Lax and Path=/ (and Secure on https) on every cookie of the kit, and seal the contents", c.s2},
		{"/me names the person and the organisation and holds no token",
			"answer the fields of contract §13.2 from the verified token, and nothing else", c.s3},
		{"a callback with an unknown, foreign or used state is refused",
			"accept only a state that is pending in this browser's sign-in cookie, and remove it when it is used", c.s4},
		{"return_to never leads out of the app",
			"accept only a path of the app: one / first, then neither / nor \\ (contract §13.2)", c.s5},
		{"an answer that names another issuer, or none, is refused",
			"compare iss of the callback with the issuer setting; it is required when discovery announces it", c.s6},
		{"a token for another app, from an unknown key, or an ID token starts no session; one whose aud is a list with the app does",
			"check the access token of the code exchange with the SDK's verifier, with the client id as audience; aud may be a list that holds it", c.s7},
		{"an ending access token is refreshed for its organisation, and the page answers",
			"refresh when fewer than 30 seconds are left, with matura_tenant=<the token's tid>, and set the new session on the answer", c.s8},
		{"two requests at once refresh one time",
			"keep a lock per session around the refresh, and the result for 15 seconds for requests with the old cookie; several processes need sticky sessions or a store", c.s9},
		{"a session the realm has ended leads to sign-in, or to 401 for programs",
			"on session_expired send a navigation to sign-in for the same organisation, and answer other requests 401 with JSON", c.s10},
		{"/switch moves to another organisation, and a refused switch keeps the old one",
			"refresh with matura_tenant=<the organisation asked for>; on a refusal show the error page (403) and leave the cookies alone", c.s11},
		{"a switch that needs a second factor asks for it",
			"on mfa_required start a sign-in with acr_values=2 for the organisation asked for", c.s12},
		{"step-up asks for a second factor and counts only when the token has it",
			"send acr_values=2, and look at acr of the new token: refuse the sign-in, and the route, when it is not 2", c.s13},
		{"/sign-out ends the realm's session and clears the cookies",
			"POST client_id and refresh_token to the realm's end_session_endpoint and clear every cookie of the session; when that fails, send the browser to that address (sign_out must be \"everywhere\")", c.s14},
		{"/sign-out and /switch from another site are refused",
			"require Origin to be the app's own origin, or Sec-Fetch-Site: same-origin when Origin is absent or null", c.s15},
		{"a changed or cut session cookie is signed out, without saying why",
			"treat a cookie that does not open exactly like no cookie", c.s16},
		{"a session under the older secret opens and is sealed again with the first",
			"give the kit the whole MATURA_SESSION_SECRET printed above; open with every secret, seal with the first", c.s17},
		{"a permission the person lacks gives 403",
			"give the route's permission to require", c.s18},
		{"a bearer token is checked on its own, without a cookie",
			"allow bearer on that route; with an Authorization header ignore the cookie", c.s19},
		{"a session too large for the cookies is refused, with none of it set",
			"when the sealed value needs more than three cookies, answer the session_too_large page and set no part", c.s20},
	}
}

// Run makes every check, in order.
func (c *SignInChecker) Run(ctx context.Context) SignInReport {
	rep := SignInReport{App: c.app.String(), Issuer: c.cfg.Issuer.URL(), ClientID: c.cfg.ClientID}
	for i, k := range c.checks() {
		c.realm.next(signInPlan{org: c.a, perms: []string{"*"}})
		at := c.realm.mark()
		err := k.run(ctx)
		res := SignInResult{ID: fmt.Sprintf("S%d", i+1), Title: k.title, Status: Pass}
		var skipped errNotTested
		switch {
		case err == nil:
			rep.Passed++
		case errors.As(err, &skipped):
			res.Status, res.Reason = Skip, skipped.Error()
			rep.Skipped++
		default:
			res.Status, res.Reason, res.Fix = Fail, err.Error(), k.fix
			if said := c.realm.complaintsSince(at); said != "" {
				res.Reason += " (the test issuer: " + said + ")"
			}
			rep.Failed++
		}
		rep.Checks = append(rep.Checks, res)
	}
	rep.OK = rep.Failed == 0
	return rep
}

// --- a browser ---

type browser struct {
	c       *SignInChecker
	cookies map[string]string
}

func (c *SignInChecker) browser() *browser { return &browser{c: c, cookies: map[string]string{}} }

func (b *browser) clone() *browser { return &browser{c: b.c, cookies: maps.Clone(b.cookies)} }

// answer is one answer; set are the cookies it sets or clears.
type answer struct {
	status int
	header http.Header
	body   string
	url    *url.URL
	set    []*http.Cookie
}

func (a answer) String() string {
	s := fmt.Sprintf("%s answered %d", a.url.Path, a.status)
	if l := a.header.Get("Location"); l != "" {
		s += " → " + shortened(l)
	}
	if code := a.header.Get("Matura-Error"); code != "" {
		s += " (" + code + ")"
	}
	return s
}

func shortened(s string) string {
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

func (a answer) location() *url.URL {
	if a.status < 300 || a.status > 399 || a.header.Get("Location") == "" {
		return nil
	}
	u, err := a.url.Parse(a.header.Get("Location"))
	if err != nil {
		return nil
	}
	return u
}

var (
	asPage = http.Header{"Accept": {"text/html,application/xhtml+xml,*/*;q=0.8"}, "Sec-Fetch-Mode": {"navigate"}}
	asData = http.Header{"Accept": {"application/json"}, "Sec-Fetch-Mode": {"cors"}, "Sec-Fetch-Site": {"same-origin"}}
)

func with(h http.Header, pairs ...string) http.Header {
	out := h.Clone()
	for i := 0; i < len(pairs); i += 2 {
		out.Set(pairs[i], pairs[i+1])
	}
	return out
}

func (b *browser) inApp(u *url.URL) bool { return u.Scheme == b.c.app.Scheme && u.Host == b.c.app.Host }

// send makes one request, without following a redirect. Cookies go to the app only.
func (b *browser) send(ctx context.Context, method string, u *url.URL, h http.Header, form url.Values) (answer, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return answer{}, err
	}
	req.Header = h.Clone()
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if b.inApp(u) {
		pairs := []string{}
		for _, name := range slices.Sorted(maps.Keys(b.cookies)) {
			pairs = append(pairs, name+"="+b.cookies[name])
		}
		if len(pairs) > 0 {
			req.Header.Set("Cookie", strings.Join(pairs, "; "))
		}
	}
	resp, err := b.c.http.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return answer{}, err
	}
	a := answer{status: resp.StatusCode, header: resp.Header, body: string(raw), url: u}
	if b.inApp(u) {
		a.set = resp.Cookies()
		for _, k := range a.set {
			if k.MaxAge < 0 || k.Value == "" || (!k.Expires.IsZero() && k.Expires.Before(time.Now())) {
				delete(b.cookies, k.Name)
			} else {
				b.cookies[k.Name] = k.Value
			}
		}
	}
	return a, nil
}

func (b *browser) address(path string) *url.URL {
	u, err := b.c.app.Parse(path)
	if err != nil {
		return b.c.app
	}
	return u
}

func (b *browser) get(ctx context.Context, path string, h http.Header) (answer, error) {
	return b.send(ctx, http.MethodGet, b.address(path), h, nil)
}

// post sends a form of the app's own page.
func (b *browser) post(ctx context.Context, path string, form url.Values) (answer, error) {
	return b.send(ctx, http.MethodPost, b.address(path), with(asPage, "Origin", b.c.app.String(), "Sec-Fetch-Site", "same-origin"), form)
}

const maxHops = 15

// follow goes where a's redirects lead, inside the app and the realm, and returns every answer, a first.
func (b *browser) follow(ctx context.Context, a answer) ([]answer, error) {
	trail := []answer{a}
	for {
		next := trail[len(trail)-1].location()
		if next == nil {
			return trail, nil
		}
		if !b.inApp(next) && next.Host != strings.TrimPrefix(b.c.cfg.Issuer.Base(), "http://") {
			return trail, fmt.Errorf("%s leads out of the app, to %s", trail[len(trail)-1].url.Path, next.Host)
		}
		if len(trail) > maxHops {
			return trail, fmt.Errorf("the redirects do not end: %s", trail[len(trail)-1])
		}
		n, err := b.send(ctx, http.MethodGet, next, asPage, nil)
		if err != nil {
			return trail, err
		}
		trail = append(trail, n)
	}
}

// open goes to an address of the app as a person does, and returns the last answer.
func (b *browser) open(ctx context.Context, path string) (answer, error) {
	a, err := b.get(ctx, path, asPage)
	if err != nil {
		return a, err
	}
	trail, err := b.follow(ctx, a)
	return trail[len(trail)-1], err
}

func (b *browser) session() string { return joinSession(b.c.names.session, b.cookies) }

func (b *browser) signedIn() bool { return b.session() != "" }

// setSession puts value in place of the session cookie.
func (b *browser) setSession(value string) {
	for name := range b.cookies {
		if b.c.names.isSession(name) {
			delete(b.cookies, name)
		}
	}
	maps.Copy(b.cookies, splitSession(b.c.names.session, value))
}

// setsSession says whether an answer gives the browser a session cookie or a part of one.
func (c *SignInChecker) setsSession(a answer) bool {
	return slices.ContainsFunc(a.set, func(k *http.Cookie) bool {
		return c.names.isSession(k.Name) && k.Value != "" && k.MaxAge >= 0
	})
}

func (c *SignInChecker) route(name string) string { return c.cfg.Prefix + name }

// signIn opens the kit's sign-in address, with the realm answering as p says.
func (c *SignInChecker) signIn(ctx context.Context, p signInPlan) (*browser, error) {
	if p.org.id == "" {
		p.org = c.a
	}
	if p.perms == nil {
		p.perms = []string{"*"}
	}
	c.realm.next(p)
	b := c.browser()
	last, err := b.open(ctx, c.route("/sign-in"))
	if err != nil {
		return nil, fmt.Errorf("could not sign in: %w", err)
	}
	if !b.signedIn() {
		return nil, fmt.Errorf("could not sign in: no session cookie %s after %s", c.names.session, last)
	}
	return b, nil
}

// landing starts a sign-in at the app and stops where the realm sends the browser back: the callback's address.
func (b *browser) landing(ctx context.Context) (*url.URL, error) {
	a, err := b.get(ctx, b.c.route("/sign-in"), asPage)
	if err != nil {
		return nil, err
	}
	at := a.location()
	if at == nil || b.inApp(at) {
		return nil, fmt.Errorf("%s, want a redirect to the realm", a)
	}
	if a, err = b.send(ctx, http.MethodGet, at, asPage, nil); err != nil {
		return nil, err
	}
	if at = a.location(); at == nil {
		return nil, fmt.Errorf("the realm refused the authorisation request: %s", strings.TrimSpace(a.body))
	}
	return at, nil
}

// me is the answer of /me.
type me struct {
	User struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	} `json:"user"`
	Organisation struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	} `json:"organisation"`
	OrganisationRoles []string        `json:"organisation_roles"`
	Roles             []string        `json:"roles"`
	Permissions       []string        `json:"permissions"`
	StepUp            *bool           `json:"step_up"`
	Allowed           map[string]bool `json:"allowed"`
	Error             string          `json:"error"`
	SignInURL         string          `json:"sign_in_url"`
}

func (b *browser) me(ctx context.Context, query string) (me, answer, error) {
	var out me
	a, err := b.get(ctx, b.c.route("/me")+query, asData)
	if err != nil {
		return out, a, err
	}
	if err := json.Unmarshal([]byte(a.body), &out); err != nil {
		return out, a, fmt.Errorf("%s, and not with JSON of contract §13.2", a)
	}
	return out, a, nil
}

// in checks that the browser is signed in for org.
func (b *browser) in(ctx context.Context, org testOrg) error {
	m, a, err := b.me(ctx, "")
	if err != nil {
		return err
	}
	if a.status != http.StatusOK || m.Organisation.ID != org.id {
		return fmt.Errorf("%s with organisation %q, want 200 and %s (%s)", a, m.Organisation.Slug, org.slug, org.id)
	}
	return nil
}

// signedOutJSON checks the answer to a request that is no navigation and has no session.
func signedOutJSON(a answer) error {
	var out me
	if a.status != http.StatusUnauthorized || json.Unmarshal([]byte(a.body), &out) != nil || out.Error != "signed_out" ||
		out.SignInURL == "" {
		return fmt.Errorf(`%s for a request that is not a navigation, want 401 with {"error": "signed_out", "sign_in_url": …}`, a)
	}
	return nil
}

// refusedSignIn checks that a callback was refused and gave no session.
func (c *SignInChecker) refusedSignIn(what string, a answer) error {
	if c.setsSession(a) {
		return fmt.Errorf("%s: %s and set a session cookie, want a refusal", what, a)
	}
	if a.status < 400 {
		return fmt.Errorf("%s: %s, want an error page (400 or more)", what, a)
	}
	return nil
}

func namesOrg(q url.Values, o testOrg) bool { return o.is(q.Get("matura_tenant")) }

func (c *SignInChecker) page() string {
	if strings.Contains(c.cfg.Page, "?") {
		return c.cfg.Page + "&" + c.pageMark
	}
	return c.cfg.Page + "?" + c.pageMark
}

// showsPage checks that a is the protected page with the person's address.
func (c *SignInChecker) showsPage(a answer) error {
	if a.status != http.StatusOK || a.url.Path != c.address(c.cfg.Page).Path {
		return fmt.Errorf("%s, want the page %s with 200", a, c.cfg.Page)
	}
	if !strings.Contains(a.body, c.realm.person.email) {
		return fmt.Errorf("%s does not show the signed-in address %s", c.cfg.Page, c.realm.person.email)
	}
	return nil
}

func (c *SignInChecker) address(path string) *url.URL { return c.browser().address(path) }

// --- the checks ---

func (c *SignInChecker) s1(ctx context.Context) error {
	b, at := c.browser(), c.realm.mark()
	first, err := b.get(ctx, c.page(), asPage)
	if err != nil {
		return err
	}
	if first.location() == nil {
		return fmt.Errorf("%s without a session, want a redirect to sign-in", first)
	}
	trail, err := b.follow(ctx, first)
	if err != nil {
		return err
	}
	if len(c.realm.requestsSince(at)) == 0 {
		return fmt.Errorf("the redirects ended at %s without an authorisation request at the realm", trail[len(trail)-1])
	}
	last := trail[len(trail)-1]
	if err := c.showsPage(last); err != nil {
		return err
	}
	if last.url.RawQuery != c.address(c.page()).RawQuery {
		return fmt.Errorf("came back to %s, want the whole address %s", last.url.RequestURI(), c.page())
	}
	if !b.signedIn() {
		return fmt.Errorf("no session cookie %s", c.names.session)
	}
	return nil
}

var looksLikeJWT = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.`)

func (c *SignInChecker) s2(ctx context.Context) error {
	b := c.browser()
	a, err := b.get(ctx, c.route("/sign-in"), asPage)
	if err != nil {
		return err
	}
	trail, err := b.follow(ctx, a)
	if err != nil {
		return err
	}
	if !b.signedIn() {
		return fmt.Errorf("no session cookie %s after %s", c.names.session, trail[len(trail)-1])
	}
	tokens := c.realm.tokens()
	for _, a := range trail {
		for _, k := range a.set {
			mine := k.Value != "" && (c.names.isSession(k.Name) || k.Name == c.names.pending || k.Name == c.names.retry)
			switch {
			case mine && !k.HttpOnly:
				return fmt.Errorf("the cookie %s is not HttpOnly", k.Name)
			case mine && k.SameSite != http.SameSiteLaxMode:
				return fmt.Errorf("the cookie %s is not SameSite=Lax", k.Name)
			case mine && (k.Path != "/" || k.Domain != ""):
				return fmt.Errorf("the cookie %s must have Path=/ and no Domain", k.Name)
			case mine && k.Secure != c.names.secure:
				return fmt.Errorf("the cookie %s has Secure=%v, want %v", k.Name, k.Secure, c.names.secure)
			}
			if showsToken(k.Value, tokens) {
				return fmt.Errorf("the cookie %s holds a token anybody can read", k.Name)
			}
		}
	}
	if showsToken(b.session(), tokens) {
		return errors.New("the session cookie holds a token anybody can read")
	}
	return nil
}

// showsToken looks for a token in text, as it is and in base64 parts of it.
func showsToken(text string, tokens []string) bool {
	seen := []string{text}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(".|:~%", r) }) {
		if raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(part), "=")); err == nil {
			seen = append(seen, string(raw))
		}
	}
	return slices.ContainsFunc(seen, func(s string) bool {
		return looksLikeJWT.MatchString(s) || slices.ContainsFunc(tokens, func(t string) bool { return strings.Contains(s, t) })
	})
}

func (c *SignInChecker) s3(ctx context.Context) error {
	_, a, err := c.browser().me(ctx, "")
	if err != nil {
		return err
	}
	if err := signedOutJSON(a); err != nil {
		return err
	}
	b, err := c.signIn(ctx, signInPlan{perms: []string{"conformance.read"}})
	if err != nil {
		return err
	}
	m, a, err := b.me(ctx, "?permission=conformance.read&permission=conformance.write")
	if err != nil {
		return err
	}
	who := c.realm.person
	switch {
	case a.status != http.StatusOK:
		return fmt.Errorf("%s, want 200", a)
	case showsToken(a.body, c.realm.tokens()):
		return errors.New("/me shows a token")
	case m.User.ID != who.userID || m.User.Email != who.email || m.User.Name != who.name:
		return fmt.Errorf("/me has user %+v, want %s, %s, %s", m.User, who.userID, who.email, who.name)
	case m.Organisation.ID != c.a.id || m.Organisation.Slug != c.a.slug:
		return fmt.Errorf("/me has organisation %+v, want %s, %s", m.Organisation, c.a.id, c.a.slug)
	case !slices.Equal(m.OrganisationRoles, []string{"member"}) || !slices.Equal(m.Roles, []string{"conformance"}) ||
		!slices.Equal(m.Permissions, []string{"conformance.read"}):
		return fmt.Errorf("/me has organisation_roles %v, roles %v, permissions %v, want [member], [conformance], [conformance.read]",
			m.OrganisationRoles, m.Roles, m.Permissions)
	case m.StepUp == nil || *m.StepUp:
		return errors.New("/me must have step_up false for a sign-in without a second factor")
	case len(m.Allowed) != 2 || !m.Allowed["conformance.read"] || m.Allowed["conformance.write"]:
		return fmt.Errorf("/me?permission=… has allowed %v, want conformance.read true and conformance.write false", m.Allowed)
	case !strings.Contains(a.header.Get("Cache-Control"), "no-store"):
		return errors.New("/me must be Cache-Control: no-store")
	}
	return nil
}

func (c *SignInChecker) s4(ctx context.Context) error {
	c.realm.next(signInPlan{org: c.a, perms: []string{"*"}, anyCode: true})
	ana, eve := c.browser(), c.browser()
	at, err := ana.landing(ctx)
	if err != nil {
		return err
	}
	try := func(b *browser, what, address string) error {
		u, err := url.Parse(address)
		if err != nil {
			return err
		}
		a, err := b.send(ctx, http.MethodGet, u, asPage, nil)
		if err != nil {
			return err
		}
		return c.refusedSignIn(what, a)
	}
	if err := try(eve, "a callback in a browser that started no sign-in", c.realm.freshCode(at)); err != nil {
		return err
	}
	if _, err := eve.landing(ctx); err != nil {
		return err
	}
	if err := try(eve, "another browser's state", c.realm.freshCode(at)); err != nil {
		return err
	}
	for _, state := range []string{b64([]byte(randomHex(16))), ""} {
		u, _ := url.Parse(c.realm.freshCode(at))
		q := u.Query()
		q.Set("state", state)
		u.RawQuery = q.Encode()
		if err := try(ana, fmt.Sprintf("the state %q nobody started", state), u.String()); err != nil {
			return err
		}
	}
	if len(ana.cookies) == 0 {
		return errors.New("a refused callback with an unknown state must leave the browser's own pending sign-in")
	}
	again := c.realm.freshCode(at)
	a, err := ana.send(ctx, http.MethodGet, at, asPage, nil)
	if err != nil {
		return err
	}
	if !ana.signedIn() {
		return fmt.Errorf("the browser's own sign-in did not finish: %s", a)
	}
	return try(ana, "a state used a second time", again)
}

func (c *SignInChecker) s5(ctx context.Context) error {
	for _, to := range []string{"//other.example", "https://other.example", `/\other.example`, "/\t/other.example"} {
		b := c.browser()
		c.realm.next(signInPlan{org: c.a, perms: []string{"*"}})
		if _, err := b.open(ctx, c.route("/sign-in")+"?return_to="+url.QueryEscape(to)); err != nil {
			return fmt.Errorf("return_to=%q: %w", to, err)
		}
		if !b.signedIn() {
			return fmt.Errorf("return_to=%q: the sign-in did not finish on the app's start page", to)
		}
	}
	return nil
}

// refusedLanding signs in with the realm answering as p says, and expects the callback to be refused.
func (c *SignInChecker) refusedLanding(ctx context.Context, what string, p signInPlan) error {
	p.org, p.perms = c.a, []string{"*"}
	c.realm.next(p)
	b := c.browser()
	at, err := b.landing(ctx)
	if err != nil {
		return err
	}
	a, err := b.send(ctx, http.MethodGet, at, asPage, nil)
	if err != nil {
		return err
	}
	return c.refusedSignIn(what, a)
}

func (c *SignInChecker) s6(ctx context.Context) error {
	if err := c.refusedLanding(ctx, "an answer whose iss is another issuer", signInPlan{iss: "https://other.example/realms/matura"}); err != nil {
		return err
	}
	return c.refusedLanding(ctx, "an answer without iss, which discovery announces", signInPlan{iss: "-"})
}

func (c *SignInChecker) s7(ctx context.Context) error {
	return firstError(
		func() error {
			return c.refusedLanding(ctx, "a token for another audience", signInPlan{audience: "another-app"})
		},
		func() error {
			return c.refusedLanding(ctx, "a token whose aud is a list without the app", signInPlan{audience: audienceList("another-app")})
		},
		func() error {
			if _, err := c.signIn(ctx, signInPlan{audience: audienceList(c.cfg.ClientID)}); err != nil {
				return fmt.Errorf("a token whose aud is a list that holds the app: %w", err)
			}
			return nil
		},
		func() error {
			return c.refusedLanding(ctx, "a token signed by an unknown key", signInPlan{strangerKey: true})
		},
		func() error {
			return c.refusedLanding(ctx, "an ID token in the access token's place", signInPlan{idToken: true})
		})
}

func firstError(steps ...func() error) error {
	for _, f := range steps {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

// ending is the life of an access token that is due for a refresh as soon as it is issued.
const ending = 20 * time.Second

func (c *SignInChecker) s8(ctx context.Context) error {
	b, err := c.signIn(ctx, signInPlan{life: ending})
	if err != nil {
		return err
	}
	// signing in may have opened a page that refreshed already; the asking is what counts
	for range 2 {
		a, err := b.get(ctx, c.page(), asPage)
		if err != nil {
			return err
		}
		if err := c.showsPage(a); err != nil {
			return err
		}
		if c.setsSession(a) && !strings.Contains(a.header.Get("Cache-Control"), "no-store") {
			return errors.New("an answer that sets the session must be Cache-Control: no-store")
		}
	}
	s := c.realm.latest()
	if len(s.asked) == 0 {
		return errors.New("the access token had 20 seconds left and the realm saw no refresh")
	}
	if len(s.asked) > 1 {
		return fmt.Errorf("the realm saw %d refreshes, want one: the new session was not kept", len(s.asked))
	}
	if !c.a.is(s.asked[0]) {
		return fmt.Errorf("the refresh had matura_tenant=%q, want the session's organisation %s", s.asked[0], c.a.id)
	}
	return nil
}

func (c *SignInChecker) s9(ctx context.Context) error {
	b, err := c.quietSignIn(ctx, signInPlan{life: ending, delay: 200 * time.Millisecond})
	if err != nil {
		return err
	}
	token := c.realm.latest().last
	tabs := []*browser{b.clone(), b.clone()}
	answers, errs := make([]answer, len(tabs)), make([]error, len(tabs))
	var wg sync.WaitGroup
	for i, tab := range tabs {
		wg.Go(func() { answers[i], errs[i] = tab.get(ctx, c.page(), asPage) })
	}
	wg.Wait()
	for i := range tabs {
		if errs[i] != nil {
			return errs[i]
		}
		if err := c.showsPage(answers[i]); err != nil {
			return fmt.Errorf("one of two requests at once: %w", err)
		}
	}
	late, err := b.clone().get(ctx, c.page(), asPage)
	if err != nil {
		return err
	}
	if err := c.showsPage(late); err != nil {
		return fmt.Errorf("a request just after them, with the old cookie: %w", err)
	}
	if n := c.realm.latest().used[token]; n != 1 {
		return fmt.Errorf("the realm saw the refresh token %d times, want once", n)
	}
	return nil
}

// quietSignIn signs in and stops at the callback's answer, so that no page has used the session yet.
func (c *SignInChecker) quietSignIn(ctx context.Context, p signInPlan) (*browser, error) {
	p.org, p.perms = c.a, []string{"*"}
	c.realm.next(p)
	b := c.browser()
	at, err := b.landing(ctx)
	if err != nil {
		return nil, err
	}
	a, err := b.send(ctx, http.MethodGet, at, asPage, nil)
	if err != nil {
		return nil, err
	}
	if !b.signedIn() {
		return nil, fmt.Errorf("could not sign in: %s", a)
	}
	return b, nil
}

func (c *SignInChecker) s10(ctx context.Context) error {
	gone := signInPlan{life: ending, refuse: "session_expired"}
	b, err := c.quietSignIn(ctx, gone)
	if err != nil {
		return err
	}
	a, err := b.get(ctx, c.page(), asData)
	if err != nil {
		return err
	}
	if err := signedOutJSON(a); err != nil {
		return err
	}
	if b, err = c.quietSignIn(ctx, gone); err != nil {
		return err
	}
	c.realm.next(signInPlan{org: c.b, perms: []string{"*"}})
	at := c.realm.mark()
	last, err := b.open(ctx, c.page())
	if err != nil {
		return err
	}
	asked := c.realm.requestsSince(at)
	if len(asked) == 0 {
		return fmt.Errorf("a navigation ended at %s without a new sign-in", last)
	}
	if !namesOrg(asked[0], c.a) {
		return fmt.Errorf("the new sign-in had matura_tenant=%q, want the session's organisation %s", asked[0].Get("matura_tenant"), c.a.id)
	}
	return c.showsPage(last)
}

func (c *SignInChecker) s11(ctx context.Context) error {
	b, err := c.signIn(ctx, signInPlan{})
	if err != nil {
		return err
	}
	a, err := b.post(ctx, c.route("/switch"), url.Values{"organisation": {c.b.slug}})
	if err != nil {
		return err
	}
	if a.status != http.StatusSeeOther {
		return fmt.Errorf("%s, want a 303 into the app", a)
	}
	if err := b.in(ctx, c.b); err != nil {
		return fmt.Errorf("after the switch: %w", err)
	}
	before := b.session()
	if a, err = b.post(ctx, c.route("/switch"), url.Values{"organisation": {c.c.slug}}); err != nil {
		return err
	}
	if a.status != http.StatusForbidden {
		return fmt.Errorf("a switch to an organisation the person is not in: %s, want the error page with 403", a)
	}
	if b.session() != before {
		return errors.New("the refused switch changed the session cookie")
	}
	if err := b.in(ctx, c.b); err != nil {
		return fmt.Errorf("after the refused switch: %w", err)
	}
	return c.organisations(ctx, b)
}

// organisations checks /organisations for a person signed in to b.
func (c *SignInChecker) organisations(ctx context.Context, b *browser) error {
	a, err := b.get(ctx, c.route("/organisations"), asData)
	if err != nil {
		return err
	}
	var out struct {
		Organisations []struct {
			ID         string `json:"id"`
			Slug       string `json:"slug"`
			Selectable bool   `json:"selectable"`
			Current    bool   `json:"current"`
		} `json:"organisations"`
	}
	if a.status != http.StatusOK || json.Unmarshal([]byte(a.body), &out) != nil || len(out.Organisations) != 2 {
		return fmt.Errorf(`%s, want 200 and {"organisations": […]} with the person's two (MATURA_URL is %s)`, a, c.cfg.Issuer.Base())
	}
	for _, o := range out.Organisations {
		if (o.ID != c.a.id && o.ID != c.b.id) || !o.Selectable || o.Current != (o.ID == c.b.id) {
			return fmt.Errorf("/organisations has %+v; want both of the person's, selectable, with %s current", o, c.b.slug)
		}
	}
	return nil
}

func (c *SignInChecker) s12(ctx context.Context) error {
	b, err := c.signIn(ctx, signInPlan{needMFA: map[string]bool{c.b.id: true}})
	if err != nil {
		return err
	}
	c.realm.next(signInPlan{org: c.a, perms: []string{"*"}, stepUp: true, needMFA: map[string]bool{c.b.id: true}})
	at := c.realm.mark()
	a, err := b.post(ctx, c.route("/switch"), url.Values{"organisation": {c.b.slug}})
	if err != nil {
		return err
	}
	trail, err := b.follow(ctx, a)
	if err != nil {
		return err
	}
	asked := c.realm.requestsSince(at)
	if len(asked) == 0 {
		return fmt.Errorf("the switch ended at %s without an authorisation request", trail[len(trail)-1])
	}
	if asked[0].Get("acr_values") != "2" || !namesOrg(asked[0], c.b) {
		return fmt.Errorf("the authorisation request had acr_values=%q and matura_tenant=%q, want 2 and %s",
			asked[0].Get("acr_values"), asked[0].Get("matura_tenant"), c.b.slug)
	}
	return b.in(ctx, c.b)
}

func (c *SignInChecker) s13(ctx context.Context) error {
	b, at := c.browser(), c.realm.mark()
	a, err := b.get(ctx, c.route("/sign-in")+"?step_up=1", asPage)
	if err != nil {
		return err
	}
	trail, err := b.follow(ctx, a)
	if err != nil {
		return err
	}
	if asked := c.realm.requestsSince(at); len(asked) == 0 || asked[0].Get("acr_values") != "2" {
		return errors.New("/sign-in?step_up=1 made no authorisation request with acr_values=2")
	}
	if b.signedIn() || trail[len(trail)-1].status < 400 {
		return errors.New("a sign-in with step_up whose token has acr 1 was accepted")
	}
	if c.cfg.StepUp == "" {
		return nil
	}
	if b, err = c.signIn(ctx, signInPlan{}); err != nil {
		return err
	}
	if a, err = b.get(ctx, c.cfg.StepUp, asData); err != nil {
		return err
	}
	if a.status != http.StatusUnauthorized || !strings.Contains(a.body, "step_up_required") {
		return fmt.Errorf("%s without a second factor, want 401 step_up_required for a request that is not a navigation", a)
	}
	at = c.realm.mark()
	last, err := b.open(ctx, c.cfg.StepUp)
	if err != nil {
		return err
	}
	if last.status < 400 {
		return fmt.Errorf("%s although the token still has acr 1", last)
	}
	if asked := c.realm.requestsSince(at); len(asked) == 0 || asked[0].Get("acr_values") != "2" || !namesOrg(asked[0], c.a) {
		return fmt.Errorf("%s made no authorisation request with acr_values=2 and the session's organisation", c.cfg.StepUp)
	}
	c.realm.next(signInPlan{org: c.a, perms: []string{"*"}, stepUp: true})
	if last, err = b.open(ctx, c.cfg.StepUp); err != nil {
		return err
	}
	if last.status != http.StatusOK || last.url.Path != c.address(c.cfg.StepUp).Path {
		return fmt.Errorf("%s with a second factor, want %s with 200", last, c.cfg.StepUp)
	}
	return nil
}

func (c *SignInChecker) s14(ctx context.Context) error {
	b, err := c.signIn(ctx, signInPlan{})
	if err != nil {
		return err
	}
	token, at := c.realm.latest().last, c.realm.mark()
	a, err := b.post(ctx, c.route("/sign-out"), url.Values{})
	if err != nil {
		return err
	}
	calls := c.realm.logoutsSince(at)
	switch {
	case len(calls) != 1 || calls[0].Get("refresh_token") != token:
		return fmt.Errorf("%s, and the realm's logout was not called with the session's refresh token", a)
	case b.signedIn():
		return errors.New("a session cookie is left after the sign-out")
	case a.location() == nil || !b.inApp(a.location()):
		return fmt.Errorf("%s, want a redirect to a page of the app", a)
	}
	if a, err = b.get(ctx, c.page(), asPage); err != nil {
		return err
	}
	if a.location() == nil {
		return fmt.Errorf("%s after the sign-out, want a redirect to sign-in", a)
	}

	// the realm does not take the call: the browser goes there itself
	if b, err = c.signIn(ctx, signInPlan{}); err != nil {
		return err
	}
	c.realm.mu.Lock()
	c.realm.failLogout = true
	c.realm.mu.Unlock()
	if a, err = b.post(ctx, c.route("/sign-out"), url.Values{}); err != nil {
		return err
	}
	to := a.location()
	if b.signedIn() {
		return errors.New("a session cookie is left after a sign-out the realm refused")
	}
	if to == nil || !strings.HasPrefix(to.String(), c.cfg.Issuer.URL()+oidcPath+"/logout?") || to.Query().Get("client_id") != c.cfg.ClientID ||
		!strings.HasPrefix(to.Query().Get("post_logout_redirect_uri"), c.app.String()+"/") {
		return fmt.Errorf("%s when the realm refused the logout call, want a redirect to its end-session address with client_id and post_logout_redirect_uri", a)
	}
	return nil
}

func (c *SignInChecker) s15(ctx context.Context) error {
	b, err := c.signIn(ctx, signInPlan{})
	if err != nil {
		return err
	}
	before, at := b.session(), c.realm.mark()
	for _, h := range []http.Header{
		with(asPage, "Origin", "https://other.example", "Sec-Fetch-Site", "cross-site"),
		with(asPage, "Origin", "null", "Sec-Fetch-Site", "cross-site"),
		with(asPage),
	} {
		for route, form := range map[string]url.Values{"/sign-out": {}, "/switch": {"organisation": {c.b.slug}}} {
			a, err := b.send(ctx, http.MethodPost, b.address(c.route(route)), h, form)
			if err != nil {
				return err
			}
			if a.status != http.StatusForbidden {
				return fmt.Errorf("%s to a post with Origin %q and Sec-Fetch-Site %q, want 403", a, h.Get("Origin"), h.Get("Sec-Fetch-Site"))
			}
		}
	}
	if b.session() != before || c.realm.endedSince(at) > 0 {
		return errors.New("a refused post changed the session")
	}
	return b.in(ctx, c.a)
}

func (c *SignInChecker) s16(ctx context.Context) error {
	b, err := c.signIn(ctx, signInPlan{})
	if err != nil {
		return err
	}
	_, none, err := c.browser().me(ctx, "")
	if err != nil {
		return err
	}
	good := b.session()
	middle := len(good) * 2 / 3
	other := byte('A')
	if good[middle] == other {
		other = 'B'
	}
	for what, value := range map[string]string{
		"one changed character": good[:middle] + string(other) + good[middle+1:],
		"cut short":             good[:middle],
		"nonsense":              "nonsense",
	} {
		for _, page := range []bool{true, false} {
			try := b.clone()
			try.setSession(value)
			if page {
				a, err := try.get(ctx, c.page(), asPage)
				if err != nil {
					return err
				}
				if a.location() == nil {
					return fmt.Errorf("a session cookie with %s: %s, want a redirect to sign-in", what, a)
				}
				continue
			}
			a, err := try.get(ctx, c.route("/me"), asData)
			if err != nil {
				return err
			}
			if a.status != none.status || a.body != none.body {
				return fmt.Errorf("a session cookie with %s: %s, want exactly the answer without a cookie", what, a)
			}
			if try.signedIn() {
				return fmt.Errorf("a session cookie with %s is not cleared", what)
			}
		}
	}
	return nil
}

const inStore = "the app keeps its sessions in a store"

func stored(value string) bool { return strings.HasPrefix(value, "v1.s.") }

func (c *SignInChecker) s17(ctx context.Context) error {
	b, err := c.quietSignIn(ctx, signInPlan{life: ending})
	if err != nil {
		return err
	}
	if stored(b.session()) {
		return errNotTested(inStore)
	}
	text, used, err := openSealed(c.keys, c.names.session, b.session())
	if err != nil {
		return errors.New("the session cookie does not open with MATURA_SESSION_SECRET as contract §13.3 says")
	}
	if used.id != c.keys[0].id {
		return errors.New("a new session is not sealed with the first secret")
	}
	old, err := c.keys[1].seal(c.names.session, text)
	if err != nil {
		return err
	}
	b.setSession(old)
	a, err := b.get(ctx, c.page(), asPage)
	if err != nil {
		return err
	}
	if err := c.showsPage(a); err != nil {
		return fmt.Errorf("with a session sealed under the second secret: %w", err)
	}
	if _, used, err = openSealed(c.keys, c.names.session, b.session()); err != nil || used.id != c.keys[0].id {
		return errors.New("after a refresh the session is not sealed with the first secret")
	}
	return nil
}

func (c *SignInChecker) s18(ctx context.Context) error {
	if c.cfg.Forbidden == "" {
		return errNotTested("give --forbidden a page that needs a permission")
	}
	b, err := c.signIn(ctx, signInPlan{perms: []string{}})
	if err != nil {
		return err
	}
	for _, h := range []http.Header{asPage, asData} {
		a, err := b.get(ctx, c.cfg.Forbidden, h)
		if err != nil {
			return err
		}
		if a.status != http.StatusForbidden {
			return fmt.Errorf("%s for a person without permissions, want 403", a)
		}
	}
	return nil
}

func (c *SignInChecker) s19(ctx context.Context) error {
	if c.cfg.API == "" {
		return errNotTested("give --api an address that accepts a bearer token")
	}
	b, err := c.signIn(ctx, signInPlan{})
	if err != nil {
		return err
	}
	claims := func(changes jwt.MapClaims) jwt.MapClaims {
		now := time.Now()
		out := jwt.MapClaims{"typ": "Bearer", "iss": c.cfg.Issuer.URL(), "aud": c.cfg.ClientID, "azp": "agent-conformance",
			"sub": uuid.NewString(), "kind": "agent", "client_id": "agent-conformance", "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
			"tid": c.a.id, "tenant": c.a.slug, "wid": uuid.NewString(), "troles": []string{}, "roles": []string{}, "perms": []string{"*"},
			"pmode": "shared", "ver": map[string]int{"u": 1, "m": 1, "t": 1}}
		maps.Copy(out, changes)
		return out
	}
	for _, t := range []struct {
		what    string
		browser *browser
		changes jwt.MapClaims
		status  int
	}{
		{"a bearer token and no cookie", c.browser(), nil, http.StatusOK},
		{"a bearer token for another app", c.browser(), jwt.MapClaims{"aud": "another-app"}, http.StatusUnauthorized},
		{"a bearer token whose aud is a list that holds the app", c.browser(), jwt.MapClaims{"aud": audienceList(c.cfg.ClientID)}, http.StatusOK},
		{"a bearer token whose aud is a list without the app", c.browser(), jwt.MapClaims{"aud": audienceList("another-app")}, http.StatusUnauthorized},
		{"an ended bearer token beside a good session cookie", b, jwt.MapClaims{"exp": time.Now().Add(-time.Hour).Unix()}, http.StatusUnauthorized},
	} {
		token, err := c.cfg.Issuer.Sign(claims(t.changes))
		if err != nil {
			return err
		}
		a, err := t.browser.get(ctx, c.cfg.API, http.Header{"Accept": {"application/json"}, "Authorization": {"Bearer " + token}})
		if err != nil {
			return err
		}
		if a.status != t.status {
			return fmt.Errorf("%s: %s, want %d", t.what, a, t.status)
		}
	}
	return nil
}

func (c *SignInChecker) s20(ctx context.Context) error {
	c.realm.next(signInPlan{org: c.a, perms: []string{"*"}, pad: 12000})
	b := c.browser()
	at, err := b.landing(ctx)
	if err != nil {
		return err
	}
	a, err := b.send(ctx, http.MethodGet, at, asPage, nil)
	if err != nil {
		return err
	}
	if stored(b.session()) {
		return errNotTested(inStore)
	}
	if err := c.refusedSignIn("a token of 16,000 characters", a); err != nil {
		return err
	}
	if code := a.header.Get("Matura-Error"); code != "session_too_large" {
		return fmt.Errorf("%s with Matura-Error %q, want session_too_large", a, code)
	}
	return nil
}
