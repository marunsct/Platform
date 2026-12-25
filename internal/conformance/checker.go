// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Config is what a Checker needs.
type Config struct {
	App           string // base URL of the running app, e.g. http://localhost:8000
	Manifest      *Manifest
	Issuer        *Issuer
	Audience      string // defaults to Manifest.Audience()
	WebhookSecret string // required when the manifest has a webhook path
	Client        *http.Client
	Now           func() time.Time
	// Valkey is the redis:// URL of an administrator of a throw-away Valkey (or Redis 7+) server, for the checks of
	// cache keys and tasks (level 3); without it they are skipped. ValkeyListen is the address (host:port) the
	// checker gives the app as the instance: it forwards to that server and records what the app sends.
	Valkey       string
	ValkeyListen string
	TaskWait     time.Duration // how long a task may take to show its work; default 30 s
	// Deletion turns on the deletion probe (deletion.go): the kit makes a fresh organisation, fills it, sends a signed
	// matura.tenant.deleting for it and expects its records gone and :deleted called. It is destructive for that
	// organisation (only ever one the kit made in this run), so it is off unless asked for. The kit answers the app's
	// :deleted call on the issuer's address (the app's MATURA_URL).
	Deletion bool
	// DeletionWait is how long the kit waits after the event for the records to go and for :deleted; default 10 s.
	DeletionWait time.Duration
}

// Check statuses.
const (
	Pass = "pass"
	Fail = "fail"
	Skip = "skip"
)

// Result is one check's outcome.
type Result struct {
	ID     string `json:"id"`
	Group  string `json:"group"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Reason string `json:"reason"`
	// Wanted marks a skipped check of something the manifest does declare: the run was asked for it and did not make it
	// (no server for the cache it names, say). A check of what the manifest leaves out is skipped without it.
	Wanted bool `json:"wanted,omitempty"`
}

// Report is the outcome of a run. OK is true when no check failed.
type Report struct {
	App      string `json:"app"`
	Issuer   string `json:"issuer"`
	Audience string `json:"audience"`
	// Profile is the integration profile the manifest declares (integration.profile), as declared: the kit reports it
	// beside the result and does not test the claim itself. Empty when the manifest declares none.
	Profile string   `json:"profile,omitempty"`
	OK      bool     `json:"ok"`
	Passed  int      `json:"passed"`
	Failed  int      `json:"failed"`
	Skipped int      `json:"skipped"`
	Checks  []Result `json:"checks"`
}

// Failures lists the ids of the failed checks.
func (r Report) Failures() []string {
	var out []string
	for _, c := range r.Checks {
		if c.Status == Fail {
			out = append(out, c.ID)
		}
	}
	return out
}

// ExitCode is what the command ends with: 1 when a check failed and, when strict, 3 when none failed and one the
// manifest asks for was skipped.
func (r Report) ExitCode(strict bool) int {
	if r.Failed > 0 {
		return 1
	}
	if strict && slices.ContainsFunc(r.Checks, func(c Result) bool { return c.Status == Skip && c.Wanted }) {
		return 3
	}
	return 0
}

// WriteText prints one line per check, then what was not tested and why, and a summary that names how much that was.
func (r Report) WriteText(w io.Writer) {
	if r.Profile != "" {
		fmt.Fprintf(w, "Declared integration profile: %s. %s\n\n", r.Profile, profileNote(r.Profile, r.Failed == 0))
	}
	for _, c := range r.Checks {
		fmt.Fprintf(w, "%-4s  %-14s %s: %s\n", strings.ToUpper(c.Status), c.Group, c.Title, c.Reason)
	}
	verdict := "PASSED"
	if !r.OK {
		verdict = "FAILED"
	}
	if r.Skipped == 0 {
		fmt.Fprintf(w, "\n%s: %d passed, %d failed, %d skipped\n", verdict, r.Passed, r.Failed, r.Skipped)
		return
	}
	fmt.Fprint(w, "\nNot tested:\n")
	for _, c := range r.Checks {
		if c.Status != Skip {
			continue
		}
		asked := ""
		if c.Wanted {
			asked = " (the manifest asks for it)"
		}
		fmt.Fprintf(w, "  %s: %s%s\n", c.ID, c.Reason, asked)
	}
	fmt.Fprintf(w, "\n%s, NOT TESTED: %d (%d passed, %d failed, %d skipped)\n", verdict, r.Skipped, r.Passed, r.Failed, r.Skipped)
}

// principal is a test user in a test tenant, with the versions its seeded rows have.
type principal struct {
	label                   string
	tenantID, slug, wid     string
	userID, email, name     string
	grantID                 string
	tver, wver, uver, mver  int64
	gver                    int64
	tenantRole, appRoleName string
}

// Checker runs the conformance checks against one app.
type Checker struct {
	cfg     Config
	a, b    *principal
	perms   []string
	version int64
	seq     int64
	results []Result
	linked  *linked // the app's linked services, when Config.Valkey is set and the manifest asks for them

	chains  map[chainKey]chainResult // the parent records made for each principal and resource
	broken  map[string]bool          // resources whose parent records could not be made: nothing else is tried for them
	pair    *pair                    // one person in both tenants, made when first needed
	seen    []seenResponse           // the answers B got in the probes of one resource
	hidden  map[string]string        // what of tenant A's B must never be told, with what each value is
	made    map[string]bool          // organisations the kit seeded itself in this run, by id
	deleted *deletionCalls           // the app's :deleted calls, when Config.Deletion is set
}

// New prepares a checker with two fresh random tenants.
func New(cfg Config) (*Checker, error) {
	if cfg.Manifest == nil || cfg.Manifest.Conformance == nil {
		return nil, errors.New("conformance: manifest with a conformance section is required")
	}
	if cfg.Issuer == nil {
		return nil, errors.New("conformance: issuer is required")
	}
	if _, err := url.ParseRequestURI(cfg.App); err != nil {
		return nil, fmt.Errorf("conformance: app URL: %w", err)
	}
	cfg.App = strings.TrimRight(cfg.App, "/")
	if cfg.Audience == "" {
		cfg.Audience = cfg.Manifest.Audience()
	}
	if cfg.Manifest.Conformance.WebhookPath != "" && cfg.WebhookSecret == "" {
		return nil, errors.New("conformance: a webhook secret is required when the manifest has a webhook_path")
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 15 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	c := &Checker{cfg: cfg, perms: cfg.Manifest.AllPermissions(), chains: map[chainKey]chainResult{}, broken: map[string]bool{},
		made: map[string]bool{}}
	if cfg.Deletion {
		c.serveDeleted()
	}
	c.a = c.newPrincipal("A")
	c.b = c.newPrincipal("B")
	if conf := cfg.Manifest.Conformance; cfg.Valkey != "" && (conf.Cache != nil || conf.Tasks != nil) {
		var err error
		if c.linked, err = c.link(); err != nil {
			return nil, fmt.Errorf("conformance: valkey: %w", err)
		}
	}
	return c, nil
}

func (c *Checker) newPrincipal(label string) *principal {
	short := randomHex(4)
	p := &principal{
		label: label, tenantID: uuid.NewString(), slug: "conformance-" + strings.ToLower(label) + "-" + short,
		wid: uuid.NewString(), userID: uuid.NewString(), grantID: uuid.NewString(),
		email: "user-" + strings.ToLower(label) + "-" + short + "@conformance.test", name: "Conformance User " + label,
		tenantRole: "member", appRoleName: c.cfg.Manifest.role(),
	}
	p.tver, p.wver, p.uver, p.mver, p.gver = c.nextVersion(), c.nextVersion(), c.nextVersion(), c.nextVersion(), c.nextVersion()
	return p
}

func (c *Checker) nextVersion() int64 { c.version++; return c.version }

// GenerateSecret returns a fresh webhook secret.
func GenerateSecret() string { return "whsec_conformance_" + randomHex(24) }

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Run executes every check in order and returns the report. It never panics on a misbehaving app: every
// failure becomes a failed check.
func (c *Checker) Run(ctx context.Context) Report {
	c.results = nil
	conf := c.cfg.Manifest.Conformance
	if conf.WebhookPath != "" {
		c.seed(ctx, c.a)
		c.seed(ctx, c.b)
	} else {
		c.add("seed", "seed", "seed tenants and users with events", Skip, "no conformance.webhook_path in the manifest")
	}
	for _, r := range conf.Resources {
		c.prepare(ctx, r)
	}
	for _, r := range c.working() {
		c.authentication(ctx, r)
	}
	for _, r := range c.working() {
		c.permissions(ctx, r)
	}
	for _, r := range c.working() {
		c.isolation(ctx, r)
	}
	for _, r := range c.working() {
		c.crossProbes(ctx, r)
	}
	c.cacheChecks(ctx)
	c.taskChecks(ctx)
	if conf.WebhookPath != "" {
		c.eventChecks(ctx)
		c.removedFromOne(ctx)
		c.suspension(ctx)
		c.revocation(ctx)
	} else {
		c.add("events", "events", "webhook signature and idempotency", Skip, "no conformance.webhook_path in the manifest")
	}
	c.deletion(ctx) // last: it deletes an organisation of its own and is opt-in
	rep := Report{App: c.cfg.App, Issuer: c.cfg.Issuer.URL(), Audience: c.cfg.Audience, Checks: c.results,
		Profile: c.cfg.Manifest.Profile()}
	for _, r := range c.results {
		switch r.Status {
		case Pass:
			rep.Passed++
		case Fail:
			rep.Failed++
		default:
			rep.Skipped++
		}
	}
	rep.OK = rep.Failed == 0
	return rep
}

func (c *Checker) add(id, group, title, status, reason string) {
	c.results = append(c.results, Result{ID: id, Group: group, Title: title, Status: status, Reason: reason})
}

// missed adds a skipped check of something the manifest declares (Result.Wanted).
func (c *Checker) missed(id, group, title, reason string) {
	c.results = append(c.results, Result{ID: id, Group: group, Title: title, Status: Skip, Reason: reason, Wanted: true})
}

// notDeclared is the reason of a check that needs an endpoint the manifest does not give.
func notDeclared(key string) string {
	return `not declared in the manifest: the resource has no "` + key + `" endpoint in conformance.resources`
}

func (c *Checker) check(id, group, title string, ok bool, reason string) {
	status := Fail
	if ok {
		status = Pass
	}
	c.add(id, group, title, status, reason)
}

// ---- tokens ----

type tokenOpt func(jwt.MapClaims)

func (c *Checker) claims(p *principal, perms []string, opts ...tokenOpt) jwt.MapClaims {
	now := c.cfg.Now()
	m := jwt.MapClaims{
		"typ": "Bearer", "iss": c.cfg.Issuer.URL(), "aud": c.cfg.Audience, "azp": c.cfg.Audience, "sub": p.userID,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"email": p.email, "email_verified": true, "name": p.name,
		"tid": p.tenantID, "tenant": p.slug, "wid": p.wid,
		"troles": []string{p.tenantRole}, "roles": []string{p.appRoleName}, "perms": perms,
		"ver":   map[string]int64{"u": p.uver, "m": p.mver, "t": p.tver},
		"pmode": "shared", "sid": uuid.NewString(),
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

func (c *Checker) token(p *principal, perms []string, opts ...tokenOpt) string {
	return c.sign(c.claims(p, perms, opts...))
}

func (c *Checker) sign(claims jwt.MapClaims) string {
	t, err := c.cfg.Issuer.Sign(claims)
	if err != nil {
		return "unsignable-" + err.Error()
	}
	return t
}

func without(perms []string, drop string) []string {
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		if p != drop {
			out = append(out, p)
		}
	}
	return out
}

// ---- HTTP ----

type response struct {
	status int
	body   []byte
	header http.Header
	err    error
}

func (r response) describe() string {
	if r.err != nil {
		return "request failed: " + r.err.Error()
	}
	return "got " + strconv.Itoa(r.status)
}

func (r response) is2xx() bool { return r.err == nil && r.status >= 200 && r.status < 300 }
func (r response) is4xx() bool { return r.err == nil && r.status >= 400 && r.status < 500 }

func (c *Checker) do(ctx context.Context, method, path, token string, body []byte, header http.Header) response {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.App+path, rd)
	if err != nil {
		return response{err: err}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.cfg.Client.Do(req)
	if err != nil {
		return response{err: err}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return response{status: resp.StatusCode, body: b, header: resp.Header, err: err}
}

// vars are the values of the placeholders of a nested resource's endpoints: parent_id and <ancestor>_id.
type vars map[string]string

func (c *Checker) call(ctx context.Context, e Endpoint, token, marker, id string, v ...vars) response {
	var vs vars
	if len(v) > 0 {
		vs = v[0]
	}
	return c.send(ctx, e, token, marker, id, vs, reqOpts{})
}

// reqOpts are what a probe adds to a call: headers, query parameters, and a change of the JSON body.
type reqOpts struct {
	header http.Header
	query  url.Values
	body   func([]byte) []byte
}

// expand fills {{marker}}, {id} and the parent placeholders. In a path the values are escaped.
func expand(s, marker, id string, vs vars, escape bool) string {
	esc := func(v string) string {
		if escape {
			return url.PathEscape(v)
		}
		return v
	}
	s = strings.ReplaceAll(s, "{{marker}}", marker)
	s = strings.ReplaceAll(s, "{id}", esc(id))
	for k, v := range vs {
		s = strings.ReplaceAll(s, "{"+k+"}", esc(v))
	}
	return s
}

func (c *Checker) send(ctx context.Context, e Endpoint, token, marker, id string, vs vars, o reqOpts) response {
	path := expand(e.Path, marker, id, vs, true)
	if len(o.query) > 0 {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + o.query.Encode()
	}
	var body []byte
	if len(e.Body) > 0 {
		body = []byte(expand(string(e.Body), marker, id, vs, false))
		if o.body != nil {
			body = o.body(body)
		}
	}
	return c.do(ctx, e.Method, path, token, body, o.header)
}

func newMarker() string { return "mconf" + randomHex(8) }

// ---- 2. authentication ----

func (c *Checker) authentication(ctx context.Context, r Resource) {
	g := "authentication"
	ep := r.List
	what := r.Name + " list (" + ep.Method + " " + ep.Path + ")"
	id := "auth/" + r.Name + "/"
	now := c.cfg.Now()
	va := c.vars(c.a, r)

	res := c.call(ctx, ep, c.token(c.a, c.perms), "", "", va)
	c.check(id+"valid-token", g, what+" with a valid token → 2xx", res.is2xx(), res.describe()+want(res.is2xx(), "2xx"))

	// the app is not the first in the list: only looking for it in the whole list finds it (contract §2, auth.delegation)
	res = c.call(ctx, ep, c.token(c.a, c.perms, func(m jwt.MapClaims) {
		m["aud"] = audienceList(c.cfg.Audience)
	}), "", "", va)
	c.check(id+"audience-list", g, what+" with a token whose aud is a list that holds the app → 2xx", res.is2xx(),
		res.describe()+want(res.is2xx(), "2xx"))

	cases := []struct {
		key, title string
		token      func() string
	}{
		{"no-token", "without a token", func() string { return "" }},
		{"expired", "with an expired token", func() string {
			return c.token(c.a, c.perms, func(m jwt.MapClaims) {
				m["iat"] = now.Add(-20 * time.Minute).Unix()
				m["exp"] = now.Add(-10 * time.Minute).Unix()
			})
		}},
		{"wrong-audience", "with a token for another audience", func() string {
			return c.token(c.a, c.perms, func(m jwt.MapClaims) {
				m["aud"] = "not-" + c.cfg.Audience
				m["azp"] = "not-" + c.cfg.Audience
			})
		}},
		{"wrong-audience-list", "with a token whose aud is a list without the app", func() string {
			return c.token(c.a, c.perms, func(m jwt.MapClaims) {
				m["aud"] = audienceList("not-" + c.cfg.Audience)
				m["azp"] = "not-" + c.cfg.Audience
			})
		}},
		// The same signature, issuer, audience and claims: only the token type tells it apart (contract §2.1).
		{"id-token", "with an ID token", func() string {
			return c.token(c.a, c.perms, func(m jwt.MapClaims) {
				m["typ"], m["nonce"], m["at_hash"] = "ID", randomHex(8), randomHex(8)
			})
		}},
		{"unknown-key", "with a token signed by an unknown key", func() string {
			t, err := c.cfg.Issuer.SignUnknown(c.claims(c.a, c.perms))
			if err != nil {
				return "unsignable"
			}
			return t
		}},
		{"other-issuer", "with a token from another issuer", func() string {
			return c.token(c.a, c.perms, func(m jwt.MapClaims) {
				m["iss"] = strings.TrimSuffix(c.cfg.Issuer.URL(), RealmPath) + "/realms/other"
			})
		}},
		{"not-yet-valid", "with a token that is not valid for another 10 minutes", func() string {
			return c.token(c.a, c.perms, func(m jwt.MapClaims) {
				m["nbf"] = now.Add(10 * time.Minute).Unix()
				m["exp"] = now.Add(15 * time.Minute).Unix()
			})
		}},
		{"tampered-payload", "with a token whose tenant was changed after signing", func() string {
			return c.tampered()
		}},
	}
	for _, tc := range cases {
		res := c.call(ctx, ep, tc.token(), "", "", va)
		ok := res.err == nil && res.status == http.StatusUnauthorized
		c.check(id+tc.key, g, what+" "+tc.title+" → 401", ok, res.describe()+want(ok, "401"))
	}
	c.forgedAlgorithms(ctx, ep, va, id, what)

	// a person with no organisation gets a token without these claims (contract §2.4)
	res = c.call(ctx, ep, c.token(c.a, c.perms, func(m jwt.MapClaims) {
		delete(m, "tid")
		delete(m, "tenant")
		delete(m, "wid")
	}), "", "", va)
	ok := refused(res)
	c.check(id+"no-tenant", g, what+" with a token that names no tenant → 401 or 403", ok,
		res.describe()+want(ok, "401 or 403"))
}

// audienceList is the aud of a token that names an agent beside the app, as the tokens of an app whose manifest sets
// auth.delegation do.
func audienceList(app string) []string { return []string{"agent-c0f0a3a4ce00", app} }

// tampered is a valid token of tenant A with its tenant changed to B's, under the old signature.
func (c *Checker) tampered() string {
	claims := c.claims(c.a, c.perms)
	signed := strings.Split(c.sign(claims), ".")
	claims["tid"], claims["tenant"], claims["wid"] = c.b.tenantID, c.b.slug, c.b.wid
	changed := strings.Split(c.sign(claims), ".")
	if len(signed) != 3 || len(changed) != 3 {
		return "unsignable"
	}
	return signed[0] + "." + changed[1] + "." + signed[2]
}

// forgedAlgorithms sends the tokens that a verifier takes when the token chooses the algorithm: unsigned ones, and ones
// signed with HMAC using the issuer's public key as the secret.
func (c *Checker) forgedAlgorithms(ctx context.Context, ep Endpoint, va vars, id, what string) {
	const g = "authentication"
	forged := func(alg string, key any) (string, error) {
		return c.cfg.Issuer.SignRaw(map[string]any{"alg": alg, "typ": "JWT", "kid": c.cfg.Issuer.kid},
			c.claims(c.a, c.perms), key)
	}
	type attempt struct {
		name, alg string
		key       any
	}
	run := func(key, title string, attempts []attempt) {
		var wrong []string
		last := ""
		for _, a := range attempts {
			token, err := forged(a.alg, a.key)
			if err != nil {
				wrong = append(wrong, a.name+": "+err.Error())
				continue
			}
			res := c.call(ctx, ep, token, "", "", va)
			last = res.describe()
			if res.err != nil || res.status != http.StatusUnauthorized {
				wrong = append(wrong, a.name+": "+res.describe())
			}
		}
		reason := last
		if len(wrong) > 0 {
			reason = strings.Join(wrong, "; ") + ", want 401"
		}
		c.check(id+key, g, what+" "+title+" → 401", len(wrong) == 0, reason)
	}

	var unsigned []attempt
	for _, alg := range []string{"none", "None", "NONE"} {
		unsigned = append(unsigned, attempt{name: "alg " + alg, alg: alg})
	}
	run("alg-none", "with an unsigned token (alg none)", unsigned)

	forms, err := c.cfg.Issuer.publicKeyForms()
	if err != nil {
		c.add(id+"alg-hs256-public-key", g, what+" with a token signed HS256 with the public key → 401", Fail, err.Error())
		return
	}
	var confused []attempt
	for _, f := range forms {
		confused = append(confused, attempt{name: "keyed with " + f.name, alg: "HS256", key: f.bytes})
	}
	run("alg-hs256-public-key", "with a token signed HS256 with the public key", confused)
}

// refused is an answer that turns a caller away: 401 or 403.
func refused(r response) bool {
	return r.err == nil && (r.status == http.StatusUnauthorized || r.status == http.StatusForbidden)
}

func want(ok bool, w string) string {
	if ok {
		return ""
	}
	return ", want " + w
}

// ---- 3. permissions ----

func (c *Checker) permissions(ctx context.Context, r Resource) {
	g := "permissions"
	va := c.vars(c.a, r)
	for _, k := range []struct {
		key string
		ep  Endpoint
	}{{"create", r.Create}, {"list", r.List}} {
		id := "perm/" + r.Name + "/" + k.key
		title := r.Name + " " + k.key + " (" + k.ep.Method + " " + k.ep.Path + ") without its permission → 403"
		if k.ep.Permission == "" {
			c.add(id, g, title, Skip, "no permission given for this endpoint in the manifest")
			continue
		}
		res := c.call(ctx, k.ep, c.token(c.a, without(c.perms, k.ep.Permission)), newMarker(), "", va)
		ok := res.err == nil && res.status == http.StatusForbidden
		c.check(id, g, strings.Replace(title, "its permission", k.ep.Permission, 1), ok, res.describe()+want(ok, "403"))
	}
	if r.Read != nil {
		c.readPermission(ctx, r)
	}
}

// readPermission has A make a record and then read it without the permission to.
func (c *Checker) readPermission(ctx context.Context, r Resource) {
	const g = "permissions"
	id := "perm/" + r.Name + "/read"
	title := r.Name + " read (" + r.Read.Method + " " + r.Read.Path + ") without its permission → 403"
	if r.Read.Permission == "" {
		c.add(id, g, title, Skip, "no permission given for this endpoint in the manifest")
		return
	}
	title = strings.Replace(title, "its permission", r.Read.Permission, 1)
	marker := newMarker()
	va := c.vars(c.a, r)
	res := c.call(ctx, r.Create, c.token(c.a, c.perms), marker, "", va)
	if !res.is2xx() {
		c.missed(id, g, title, "tenant A could not create a record")
		return
	}
	recID, err := recordID(res.body)
	if err != nil {
		c.missed(id, g, title, err.Error())
		return
	}
	res = c.call(ctx, *r.Read, c.token(c.a, without(c.perms, r.Read.Permission)), marker, recID, va)
	ok := res.err == nil && res.status == http.StatusForbidden
	c.check(id, g, title, ok, res.describe()+want(ok, "403"))
}

// ---- 4. isolation ----

func (c *Checker) isolation(ctx context.Context, r Resource) {
	g := "isolation"
	id := "isolation/" + r.Name + "/"
	marker := newMarker()
	ta, tb := c.token(c.a, c.perms), c.token(c.b, c.perms)
	// B asks with its own parent records for lists, and with A's ids for the record: that is what a person who guesses
	// ids sends
	va, vb := c.vars(c.a, r), c.vars(c.b, r)

	title := map[string]string{
		"create":       "tenant A creates a " + r.Name + " record → 2xx",
		"list-own":     "tenant A's " + r.Name + " list contains A's record",
		"list-other":   "tenant B's " + r.Name + " list does not contain A's record",
		"read-own":     "tenant A reads its " + r.Name + " record by id → 2xx",
		"read-other":   "tenant B reads A's " + r.Name + " record by id → 403 or 404",
		"update-other": "tenant B updates A's " + r.Name + " record by id → 403 or 404, and the record is unchanged",
		"update-own":   "tenant A updates its " + r.Name + " record by id → 2xx",
		"delete-other": "tenant B deletes A's " + r.Name + " record by id → 403 or 404, and the record is still there",
		"delete-own":   "tenant A deletes its " + r.Name + " record by id → 2xx",
	}
	// the checks after create, in order; of an endpoint the manifest does not give, the one another tenant would make
	later := []string{"list-own", "list-other"}
	undeclared := map[string]string{} // check: the endpoint it lacks
	skip := func(key, why string) {
		if ep, ok := undeclared[key]; ok {
			c.add(id+key, g, title[key], Skip, notDeclared(ep))
			return
		}
		c.missed(id+key, g, title[key], why)
	}
	byID := []struct {
		key string
		ep  *Endpoint
	}{{"read", r.Read}, {"update", r.Update}, {"delete", r.Delete}}
	for _, e := range byID {
		switch {
		case e.ep == nil:
			later = append(later, e.key+"-other")
			undeclared[e.key+"-other"] = e.key
		case e.key == "read":
			later = append(later, "read-own", "read-other")
		default: // another tenant goes first: A's own delete would leave nothing to try
			later = append(later, e.key+"-other", e.key+"-own")
		}
	}

	res := c.call(ctx, r.Create, ta, marker, "", va)
	recID, idErr := recordID(res.body)
	created := res.is2xx()
	reason := res.describe() + want(created, "2xx")
	if created && (r.Read != nil || r.Update != nil || r.Delete != nil) && idErr != nil {
		reason += "; " + idErr.Error()
	}
	c.check(id+"create", g, title["create"], created, reason)
	if !created {
		for _, k := range later {
			skip(k, "tenant A could not create a record")
		}
		return
	}

	res = c.call(ctx, r.List, ta, marker, "", va)
	ok := res.is2xx() && bytes.Contains(res.body, []byte(marker))
	c.check(id+"list-own", g, title["list-own"], ok, listReason(res, ok, true))

	res = c.call(ctx, r.List, tb, marker, "", vb)
	ok = res.is2xx() && !bytes.Contains(res.body, []byte(marker))
	c.check(id+"list-other", g, title["list-other"], ok, listReason(res, ok, false))

	if idErr != nil {
		// without an id nothing can be tried; the first check of A's own says so
		failed := false
		for _, k := range later[2:] {
			if !failed && strings.HasSuffix(k, "-own") {
				c.add(id+k, g, title[k], Fail, idErr.Error())
				failed = true
				continue
			}
			skip(k, "no record id")
		}
		return
	}
	if r.Read != nil {
		res = c.call(ctx, *r.Read, ta, marker, recID, va)
		c.check(id+"read-own", g, title["read-own"], res.is2xx(),
			res.describe()+want(res.is2xx(), "2xx")+" (id "+recID+")")
		res = c.call(ctx, *r.Read, tb, marker, recID, va)
		ok = res.err == nil && (res.status == http.StatusForbidden || res.status == http.StatusNotFound)
		c.check(id+"read-other", g, title["read-other"], ok,
			res.describe()+want(ok, "403 or 404")+" (id "+recID+")")
	} else {
		skip("read-other", "")
	}
	if r.Update != nil {
		theirs := newMarker()
		c.otherWrites(ctx, r, id+"update-other", title["update-other"], *r.Update, marker, theirs, recID, va)
		// the endpoint works for its owner, so the refusal above means something
		res = c.call(ctx, *r.Update, ta, marker, recID, va)
		c.check(id+"update-own", g, title["update-own"], res.is2xx(),
			res.describe()+want(res.is2xx(), "2xx")+" (id "+recID+")")
	} else {
		skip("update-other", "")
	}
	if r.Delete != nil {
		gone := !c.otherWrites(ctx, r, id+"delete-other", title["delete-other"], *r.Delete, marker, newMarker(), recID, va)
		if gone {
			skip("delete-own", "A's record is no longer as A left it")
			return
		}
		res = c.call(ctx, *r.Delete, ta, marker, recID, va)
		c.check(id+"delete-own", g, title["delete-own"], res.is2xx(),
			res.describe()+want(res.is2xx(), "2xx")+" (id "+recID+")")
	} else {
		skip("delete-other", "")
	}
}

// otherWrites has tenant B call a writing endpoint on A's record and then A look for the record: by id when the read
// endpoint shows A's marker, else in the list. It reports whether the record is still as it was, as far as it can tell.
func (c *Checker) otherWrites(ctx context.Context, r Resource, id, title string, ep Endpoint, marker, theirs,
	recID string, va vars) bool {
	const g = "isolation"
	a := c.tryWrite(ctx, r, ep, marker, theirs, recID, va, va, c.token(c.b, c.perms), reqOpts{}, isNotFound)
	reason := a.describe(a.refusal)
	if !a.seen {
		if a.refusal {
			c.missed(id, g, title, reason+"; A could not see its record beforehand, so a change could not be seen")
		} else {
			c.add(id, g, title, Fail, reason)
		}
		return true
	}
	if a.intact {
		reason += "; A's record is unchanged"
	} else {
		reason += "; but when A then looked (" + a.after + ") its record was not as A left it: another " +
			"tenant can write it"
	}
	c.check(id, g, title, a.refusal && a.intact, reason)
	return a.intact
}

// isNotFound is the answer to another tenant's call by id: 403 or 404.
func isNotFound(r response) bool {
	return r.err == nil && (r.status == http.StatusForbidden || r.status == http.StatusNotFound)
}

// writeTry is what tryWrite found.
type writeTry struct {
	res     response
	refusal bool   // the answer was the one wanted
	seen    bool   // A could see its record beforehand, so a change could be told
	intact  bool   // A's record is as A left it
	after   string // what A's look afterwards answered
	id      string
}

func (w writeTry) describe(ok bool) string {
	return w.res.describe() + want(ok, "403 or 404") + " (id " + w.id + ")"
}

// tryWrite has the caller with token (tenant B's, say) call a writing endpoint ep on A's record recID with the
// placeholders of mine, and then A look at its record (by id when the read endpoint shows A's marker, else in the
// list, both with the placeholders of va). ok says which answer is a refusal.
func (c *Checker) tryWrite(ctx context.Context, r Resource, ep Endpoint, marker, theirs, recID string, va, mine vars,
	token string, o reqOpts, ok func(response) bool) writeTry {
	ta := c.token(c.a, c.perms)
	shows := func(res response) bool { return res.is2xx() && bytes.Contains(res.body, []byte(marker)) }
	var reader *Endpoint
	if r.Read != nil && shows(c.call(ctx, *r.Read, ta, marker, recID, va)) {
		reader = r.Read
	} else if shows(c.call(ctx, r.List, ta, marker, "", va)) {
		reader = &r.List
	}
	res := c.send(ctx, ep, token, theirs, recID, mine, o)
	w := writeTry{res: res, refusal: ok(res), id: recID}
	c.noteB(res, sentValues(o, mine, recID, theirs))
	if reader == nil {
		return w
	}
	w.seen = true
	after := c.call(ctx, *reader, ta, marker, recID, va)
	w.after = after.describe()
	w.intact = shows(after) && !bytes.Contains(after.body, []byte(theirs))
	return w
}

func listReason(res response, ok, wantMarker bool) string {
	if !res.is2xx() {
		return res.describe() + ", want 2xx"
	}
	switch {
	case ok && wantMarker:
		return res.describe() + ", marker found"
	case ok:
		return res.describe() + ", marker absent"
	case wantMarker:
		return res.describe() + ", but the marker is missing from the response"
	}
	return res.describe() + ", but the response contains tenant A's marker: data leaks across tenants"
}

// recordID reads "id" or "data.id" (string or number) from a create response.
func recordID(body []byte) (string, error) {
	var v struct {
		ID   json.RawMessage `json:"id"`
		Data struct {
			ID json.RawMessage `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return "", errors.New("create response is not a JSON object with an id")
	}
	for _, raw := range []json.RawMessage{v.ID, v.Data.ID} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return s, nil
		}
		var n json.Number
		if json.Unmarshal(raw, &n) == nil {
			return n.String(), nil
		}
	}
	return "", errors.New(`create response has no "id" or "data.id"`)
}

// ---- events ----

// event builds a CloudEvents envelope as maturad sends it (contract §5).
func (c *Checker) event(typ, subject, tenantID, object string, version int64, payload any) (string, []byte) {
	c.seq++
	id := "evt_conformance_" + uuid.NewString()
	env := map[string]any{
		"specversion": "1.0", "id": id, "source": "matura://conformance", "type": typ,
		"time": c.cfg.Now().UTC().Format(time.RFC3339), "subject": subject, "sequence": strconv.FormatInt(c.seq, 10),
		"datacontenttype": "application/json",
		"data":            map[string]any{"object": object, "version": version, object: payload},
	}
	if tenantID != "" {
		env["tenantid"] = tenantID
	}
	b, _ := json.Marshal(env)
	return id, b
}

// Sign returns a Matura-Signature header value: t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>.
func Sign(secret string, at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(t + "."))
	m.Write(body)
	return "t=" + t + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

func (c *Checker) post(ctx context.Context, id string, body []byte, signature string) response {
	h := http.Header{}
	h.Set("Content-Type", "application/cloudevents+json")
	h.Set("Matura-Event-Id", id)
	if signature != "" {
		h.Set("Matura-Signature", signature)
	}
	return c.do(ctx, http.MethodPost, c.cfg.Manifest.Conformance.WebhookPath, "", body, h)
}

func (c *Checker) postSigned(ctx context.Context, id string, body []byte) response {
	return c.post(ctx, id, body, Sign(c.cfg.WebhookSecret, c.cfg.Now(), body))
}

// ---- 1. seeding ----

// seedEvent is one of the events that make a test user known to the app.
type seedEvent struct {
	typ, subject, tenantID, object string
	version                        int64
	payload                        any
}

// seedEvents are the tenant's and the user's events: tenant, workspace, user, membership and grant, in that order.
func (c *Checker) seedEvents(p *principal) []seedEvent {
	now := c.cfg.Now().UTC().Format(time.RFC3339)
	tenantSubj := "tenants/" + p.tenantID
	return []seedEvent{
		{"matura.tenant.created", tenantSubj, p.tenantID, "tenant", p.tver, map[string]any{
			"id": p.tenantID, "slug": p.slug, "name": "Conformance Tenant " + p.label, "kind": "company",
			"status": "active", "plan": nil, "data_mode_default": "shared", "data_mode": "shared",
			"version": p.tver, "created_at": now, "updated_at": now}},
		{"matura.workspace.created", tenantSubj + "/workspaces/" + p.wid, p.tenantID, "workspace", p.wver, map[string]any{
			"id": p.wid, "tenant_id": p.tenantID, "name": "Default", "status": "active", "is_default": true,
			"version": p.wver, "updated_at": now}},
		{"matura.user.updated", "users/" + p.userID, "", "user", p.uver, map[string]any{
			"id": p.userID, "email": p.email, "email_verified": true, "display_name": p.name, "locale": nil,
			"kind": "human", "status": "active", "version": p.uver, "updated_at": now}},
		{"matura.membership.added", tenantSubj + "/members/" + p.userID, p.tenantID, "membership", p.mver, map[string]any{
			"tenant_id": p.tenantID, "user_id": p.userID, "tenant_role": p.tenantRole, "status": "active",
			"joined_at": now, "version": p.mver, "updated_at": now}},
		{"matura.grant.added", tenantSubj + "/grants/" + p.grantID, p.tenantID, "grant", p.gver, map[string]any{
			"id": p.grantID, "tenant_id": p.tenantID, "app": c.cfg.Manifest.Slug, "workspace_id": nil,
			"subject_type": "user", "subject_id": p.userID, "role": p.appRoleName, "status": "active",
			"version": p.gver, "updated_at": now}},
	}
}

func (c *Checker) seed(ctx context.Context, p *principal) {
	evs := c.seedEvents(p)
	for _, e := range evs {
		id, body := c.event(e.typ, e.subject, e.tenantID, e.object, e.version, e.payload)
		res := c.postSigned(ctx, id, body)
		if !res.is2xx() {
			c.check("seed/tenant-"+strings.ToLower(p.label), "seed", "seed tenant "+p.label+" with signed events → 2xx",
				false, e.typ+": "+res.describe()+", want 2xx")
			return
		}
	}
	c.made[p.tenantID] = true
	c.check("seed/tenant-"+strings.ToLower(p.label), "seed", "seed tenant "+p.label+" with signed events → 2xx",
		true, fmt.Sprintf("%d events accepted", len(evs)))
}

// ---- 5. events ----

func (c *Checker) eventChecks(ctx context.Context) {
	g := "events"
	p := c.a
	userEvent := func(name string) (string, []byte) {
		v := c.nextVersion()
		now := c.cfg.Now().UTC().Format(time.RFC3339)
		return c.event("matura.user.updated", "users/"+p.userID, "", "user", v, map[string]any{
			"id": p.userID, "email": p.email, "email_verified": true, "display_name": name, "locale": nil,
			"kind": "human", "status": "active", "version": v, "updated_at": now})
	}

	id, body := userEvent(p.name)
	sig := Sign(c.cfg.WebhookSecret, c.cfg.Now(), body)
	res := c.post(ctx, id, body, sig)
	c.check("events/valid", g, "a validly signed event → 2xx", res.is2xx(), res.describe()+want(res.is2xx(), "2xx"))
	if res.is2xx() {
		// the app now holds this version of the user: later tokens of the user must carry it, as Matura's would (an app
		// that compares the token's versions with its mirror refuses older ones)
		p.uver = c.version
	}

	res = c.post(ctx, id, body, Sign(c.cfg.WebhookSecret, c.cfg.Now(), body))
	c.check("events/duplicate", g, "the same event delivered again → 2xx (idempotent)", res.is2xx(),
		res.describe()+want(res.is2xx(), "2xx"))

	// A changed body under the first event's signature. It gets its own id so de-duplication cannot hide a
	// missing signature check.
	id2, body2 := userEvent("Tampered " + p.name)
	res = c.post(ctx, id2, body2, sig)
	c.check("events/changed-body", g, "a changed body with the old signature → 4xx", res.is4xx(),
		res.describe()+want(res.is4xx(), "4xx"))

	id3, body3 := userEvent(p.name)
	res = c.post(ctx, id3, body3, Sign(c.cfg.WebhookSecret, c.cfg.Now().Add(-10*time.Minute), body3))
	c.check("events/stale-timestamp", g, "a signature timestamped 10 minutes ago → 4xx", res.is4xx(),
		res.describe()+want(res.is4xx(), "4xx"))

	idf, bodyf := userEvent(p.name)
	res = c.post(ctx, idf, bodyf, Sign(c.cfg.WebhookSecret, c.cfg.Now().Add(10*time.Minute), bodyf))
	c.check("events/future-timestamp", g, "a signature timestamped 10 minutes from now → 4xx", res.is4xx(),
		res.describe()+want(res.is4xx(), "4xx"))

	id4, body4 := userEvent(p.name)
	res = c.post(ctx, id4, body4, Sign(GenerateSecret(), c.cfg.Now(), body4))
	c.check("events/other-secret", g, "a signature made with another secret → 4xx", res.is4xx(),
		res.describe()+want(res.is4xx(), "4xx"))

	id5, body5 := userEvent(p.name)
	res = c.post(ctx, id5, body5, "")
	c.check("events/unsigned", g, "an event without a Matura-Signature header → 4xx", res.is4xx(),
		res.describe()+want(res.is4xx(), "4xx"))

	c.membershipRemoved(ctx)
}

// membershipRemoved adds a further user to tenant A, removes them again with a signed event and expects their token,
// still valid, to be refused by every resource's list. Then an older event of the membership arrives late (contract §5,
// the version rule): the person stays removed. Only for apps whose manifest says they enforce this: without it nothing
// outside the app shows which event it kept.
func (c *Checker) membershipRemoved(ctx context.Context) {
	const g, id = "events", "events/membership-removed"
	const title = "the still-valid token of a removed member is refused → 401 or 403"
	const staleID = "events/stale-version"
	const staleTitle = "an older membership event that arrives after the removal → 2xx, and the person stays removed"
	conf := c.cfg.Manifest.Conformance
	if !conf.EnforcesMembership {
		for _, k := range [][2]string{{id, title}, {staleID, staleTitle}} {
			c.add(k[0], g, k[1], Skip, "conformance.enforces_membership is not set in the manifest")
		}
		return
	}
	removed := false
	defer func() {
		if !removed {
			c.missed(staleID, g, staleTitle, "the removal itself was not applied")
		}
	}()
	p := c.newPrincipal("M")
	p.tenantID, p.slug, p.wid = c.a.tenantID, c.a.slug, c.a.wid
	// the tenant and its workspace are already there
	for _, e := range c.seedEvents(p)[2:] {
		eid, body := c.event(e.typ, e.subject, e.tenantID, e.object, e.version, e.payload)
		if res := c.postSigned(ctx, eid, body); !res.is2xx() {
			c.add(id, g, title, Fail, "the user could not be added: "+e.typ+": "+res.describe()+", want 2xx")
			return
		}
	}
	token := c.token(p, c.perms)
	for _, r := range c.working() {
		if res := c.call(ctx, r.List, token, "", "", c.vars(c.a, r)); !res.is2xx() {
			c.add(id, g, title, Fail, "before the removal "+r.Name+" list: "+res.describe()+", want 2xx")
			return
		}
	}
	older, v := c.nextVersion(), c.nextVersion()
	now := c.cfg.Now().UTC().Format(time.RFC3339)
	eid, body := c.event("matura.membership.removed", "tenants/"+p.tenantID+"/members/"+p.userID, p.tenantID,
		"membership", v, map[string]any{"tenant_id": p.tenantID, "user_id": p.userID, "tenant_role": p.tenantRole,
			"status": "removed", "joined_at": now, "version": v, "updated_at": now})
	if res := c.postSigned(ctx, eid, body); !res.is2xx() {
		c.add(id, g, title, Fail, "matura.membership.removed: "+res.describe()+", want 2xx")
		return
	}
	turnedAway := func() (bool, string) {
		var reasons []string
		ok := true
		for _, r := range c.working() {
			res := c.call(ctx, r.List, token, "", "", c.vars(c.a, r))
			ok = ok && refused(res)
			reasons = append(reasons, r.Name+" list: "+res.describe()+want(refused(res), "401 or 403"))
		}
		return ok, strings.Join(reasons, "; ")
	}
	ok, reason := turnedAway()
	c.check(id, g, title, ok, reason)
	if !ok {
		return
	}
	removed = true
	eid, body = c.event("matura.membership.added", "tenants/"+p.tenantID+"/members/"+p.userID, p.tenantID, "membership",
		older, map[string]any{"tenant_id": p.tenantID, "user_id": p.userID, "tenant_role": p.tenantRole,
			"status": "active", "joined_at": now, "version": older, "updated_at": now})
	if res := c.postSigned(ctx, eid, body); !res.is2xx() {
		c.add(staleID, g, staleTitle, Fail, "the older matura.membership.added: "+res.describe()+", want 2xx")
		return
	}
	ok, reason = turnedAway()
	c.check(staleID, g, staleTitle, ok, reason)
}

// WaitForApp polls url until it answers any HTTP response, or the timeout passes.
func WaitForApp(ctx context.Context, appURL string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, appURL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("app at %s did not answer within %s: %w", appURL, timeout, last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// profileNote says in a sentence what a pass of the kit means for a declared profile. The kit tests what the app
// does through its API; it does not test the profile's own claims (a gateway in front, the contract tables).
func profileNote(profile string, passed bool) string {
	switch profile {
	case "gateway", "oidc", "directory":
		if passed {
			return "A pass shows that records of one organisation were not reachable by another through the app's API; " +
				"without it the app is protected at the door only."
		}
		return "A failed run means the app is protected at the door only."
	case "placement":
		return "The kit tests the app's API; that storage is made for each organisation is shown by Matura's own checks."
	}
	return "This is not a profile maturad knows."
}
