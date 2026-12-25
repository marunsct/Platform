// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// refApp is the sign-in kit of contract §13 written once, for the tests of the checker and of the vectors only. broken
// names the one thing it does wrong ("" nothing). It is one process with cookies, or with a store when stored is set.
type refApp struct {
	issuer, clientID, secret, prefix string
	origin                           *url.URL
	maturaURL                        string
	names                            cookieNames
	keys, pendingKeys                []sealKey
	broken                           string
	http                             *http.Client

	mu     sync.Mutex
	disc   map[string]any
	locks  map[string]*sync.Mutex
	done   map[string]refreshed // by the SHA-256 of the refresh token used
	stored bool
	store  map[string]string
}

type refreshed struct {
	s  *session // nil: signed out, or refused as spent
	at time.Time
}

type session struct {
	V    int    `json:"v"`
	ID   string `json:"id"`
	Iat  int64  `json:"iat"`
	End  int64  `json:"end"`
	Exp  int64  `json:"exp"`
	AT   string `json:"at"`
	RT   string `json:"rt"`
	Rexp int64  `json:"rexp"`
	SID  string `json:"sid"`
	H    string `json:"h,omitempty"`
}

type pendingSignIn struct {
	State    string `json:"s"`
	Verifier string `json:"c"`
	ReturnTo string `json:"r"`
	Org      string `json:"o"`
	StepUp   bool   `json:"u"`
	Attempt  int    `json:"n"`
	Time     int64  `json:"t"`
}

type pendingList struct {
	V int             `json:"v"`
	P []pendingSignIn `json:"p"`
}

type refClaims struct {
	jwt.RegisteredClaims
	Typ, Email, Name, Tid, Tenant, Acr, Sid string
	Troles, Roles, Perms                    []string
}

func (c *refClaims) has(p string) bool {
	return slices.Contains(c.Perms, "*") || slices.Contains(c.Perms, p)
}

func newRefApp(env []string, broken string) (*refApp, error) {
	get := func(name string) string {
		for _, e := range env {
			if v, ok := strings.CutPrefix(e, name+"="); ok {
				return v
			}
		}
		return ""
	}
	a := &refApp{issuer: get("MATURA_ISSUER"), clientID: get("MATURA_CLIENT_ID"), secret: get("MATURA_CLIENT_SECRET"),
		maturaURL: get("MATURA_URL"), prefix: "/auth", broken: broken, http: &http.Client{Timeout: 10 * time.Second},
		locks: map[string]*sync.Mutex{}, done: map[string]refreshed{}, store: map[string]string{}}
	var err error
	if a.origin, err = appOrigin(get("MATURA_APP_URL")); err != nil {
		return nil, err
	}
	a.names = signInCookieNames(a.origin)
	a.keys, a.pendingKeys, err = sessionKeys(get("MATURA_SESSION_SECRET"))
	return a, err
}

func sessionKeys(setting string) (sessions, pending []sealKey, err error) {
	for s := range strings.SplitSeq(setting, ",") {
		k, err := newSealKey(s, sessionInfo)
		if err != nil {
			return nil, nil, err
		}
		p, err := newSealKey(s, "matura-signin-v1")
		if err != nil {
			return nil, nil, err
		}
		sessions, pending = append(sessions, k), append(pending, p)
	}
	return sessions, pending, nil
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b64(b)
}

func hashed(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func compactJSON(v any) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// --- rules the vectors hold ---

var returnToRule = regexp.MustCompile(`^/([!-.0-\[\]-~][!-~]*)?$`)

func returnToOK(s string) bool { return len(s) <= 2000 && returnToRule.MatchString(s) }

var organisationRule = regexp.MustCompile(`^([a-z0-9-]{1,63}|@choose|@last)$`)

func sameSite(origin string, h http.Header) bool {
	o := h.Get("Origin")
	return o == origin || (o == "" || o == "null") && h.Get("Sec-Fetch-Site") == "same-origin"
}

// wantsPage says whether a refusal of this request is a page; navigation, whether it is also redirected.
func wantsPage(method string, h http.Header) (page, navigation bool) {
	mode := h.Get("Sec-Fetch-Mode")
	html := strings.Contains(strings.ToLower(h.Get("Accept")), "text/html") && (mode == "" || mode == "navigate")
	return html && (method == http.MethodGet || method == http.MethodPost), html && method == http.MethodGet
}

func backendAddress(found, issuer, internal string) string {
	if rest, ok := strings.CutPrefix(found, issuer+"/"); ok && internal != "" {
		return internal + "/" + rest
	}
	return found
}

func browserAddress(found, issuer, internal string) string {
	if rest, ok := strings.CutPrefix(found, internal+"/"); ok && internal != "" {
		return issuer + "/" + rest
	}
	return found
}

func authorizationParameters(clientID, origin, prefix string, p pendingSignIn) url.Values {
	sum := sha256.Sum256([]byte(p.Verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {origin + prefix + "/callback"},
		"scope": {"openid"}, "state": {p.State}, "code_challenge": {b64(sum[:])}, "code_challenge_method": {"S256"}}
	if p.Org != "" {
		q.Set("matura_tenant", p.Org)
	}
	if p.StepUp {
		q.Set("acr_values", "2")
	}
	return q
}

func (l pendingList) fresh(now int64) pendingList {
	l.V = 1
	l.P = slices.DeleteFunc(slices.Clone(l.P), func(p pendingSignIn) bool { return now-p.Time > 600 })
	return l
}

func (l pendingList) add(p pendingSignIn, now int64) pendingList {
	l = l.fresh(now)
	l.P = append(l.P, p)
	l.P = l.P[max(0, len(l.P)-3):]
	for len(l.P) > 1 && len("v1.00000000.")+base64.RawURLEncoding.EncodedLen(12+len(compactJSON(l))+16) > partLength {
		l.P = l.P[1:]
	}
	return l
}

func (l pendingList) take(state string, now int64) (*pendingSignIn, pendingList) {
	l = l.fresh(now)
	for i, p := range l.P {
		if state != "" && subtle.ConstantTimeCompare([]byte(p.State), []byte(state)) == 1 {
			l.P = slices.Delete(l.P, i, i+1)
			return &p, l
		}
	}
	return nil, l
}

var tenantRefusals = []string{"not_a_member", "app_not_enabled", "tenant_suspended", "tenant_pending_deletion"}

// callbackError is the outcome of an error at the callback, or of a token request's access_denied.
func callbackError(code, description string, again bool) string {
	switch code {
	case "access_denied":
		switch {
		case slices.Contains(tenantRefusals, description):
			return description
		case description == "mfa_required" && again:
			return "step_up_failed"
		case description == "mfa_required":
			return "again_with_step_up"
		case description == "session_expired" && !again:
			return "again"
		}
		return "access_denied"
	case "temporarily_unavailable", "server_error":
		return "unavailable"
	}
	return "sign_in_failed"
}

// tokenError is what a refused token request (status 0: no answer) means at a code exchange and at a refresh.
func tokenError(status int, body []byte, again bool) (exchange, refresh string) {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	switch {
	case status == 0 || status == http.StatusTooManyRequests || status >= 500 || e.Error == "temporarily_unavailable":
		return "unavailable", "unavailable"
	case e.Error == "access_denied":
		refresh = callbackError(e.Error, e.Description, true)
		switch e.Description {
		case "mfa_required":
			refresh = "step_up_required"
		case "session_expired":
			refresh = "session_expired"
		}
		return callbackError(e.Error, e.Description, again), refresh
	case e.Error == "invalid_grant":
		return "sign_in_failed", "spent"
	}
	return "sign_in_failed", "unavailable"
}

var errorTexts = map[string]struct {
	status int
	text   string
}{
	"state":                   {400, "This sign-in was started somewhere else or took too long. Start again."},
	"not_a_member":            {403, "You are not a member of this organisation."},
	"app_not_enabled":         {403, "This organisation does not use this app."},
	"tenant_suspended":        {403, "This organisation is suspended."},
	"tenant_pending_deletion": {403, "This organisation is being deleted."},
	"no_organisation":         {403, "You do not belong to an organisation yet."},
	"access_denied":           {403, "Sign-in was refused."},
	"step_up_failed":          {403, "This needs your second factor, and the sign-in did not include it."},
	"forbidden":               {403, "You do not have the permission this needs. Ask an administrator of your organisation."},
	"sign_in_failed":          {500, "Sign-in did not work. Try again."},
	"session_too_large":       {500, "This sign-in is too large for a cookie. Give the sign-in kit a session store."},
	"unavailable":             {503, "Sign-in is not available right now. Try again in a moment."},
}

// logoutToken verifies a back-channel logout token at now and returns its sid.
func logoutToken(token string, key any, issuer, clientID string, now time.Time) (string, error) {
	c := jwt.MapClaims{}
	t, err := jwt.ParseWithClaims(token, c, func(*jwt.Token) (any, error) { return key, nil },
		jwt.WithValidMethods([]string{"RS256", "ES256"}), jwt.WithIssuer(issuer), jwt.WithAudience(clientID),
		jwt.WithLeeway(30*time.Second), jwt.WithIssuedAt(), jwt.WithTimeFunc(func() time.Time { return now }))
	if err != nil {
		return "", err
	}
	if h, ok := t.Header["typ"].(string); ok && !slices.Contains([]string{"logout+jwt", "jwt"}, strings.ToLower(h)) {
		return "", errors.New("header typ")
	}
	if typ, ok := c["typ"]; ok && typ != "Logout" {
		return "", errors.New("typ")
	}
	events, _ := c["events"].(map[string]any)
	if _, ok := events["http://schemas.openid.net/event/backchannel-logout"].(map[string]any); !ok {
		return "", errors.New("events")
	}
	if _, ok := c["nonce"]; ok {
		return "", errors.New("nonce")
	}
	iat, _ := c.GetIssuedAt()
	if iat == nil {
		return "", errors.New("iat")
	}
	if _, ok := c["exp"]; !ok && now.Sub(iat.Time) > 330*time.Second {
		return "", errors.New("too old")
	}
	sid, _ := c["sid"].(string)
	if sid == "" {
		return "", errors.New("sid")
	}
	return sid, nil
}

// --- the realm ---

func (a *refApp) discovery() (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disc != nil {
		return a.disc, nil
	}
	res, err := a.http.Get(a.issuer + "/.well-known/openid-configuration")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var d map[string]any
	if err := json.NewDecoder(res.Body).Decode(&d); err != nil || d["issuer"] != a.issuer {
		return nil, errors.New("discovery is not the issuer's")
	}
	a.disc = d
	return d, nil
}

func (a *refApp) endpoint(name string) string {
	d, err := a.discovery()
	if err != nil {
		return ""
	}
	s, _ := d[name].(string)
	return s
}

func (a *refApp) callRealm(endpoint string, form url.Values) (int, []byte) {
	form.Set("client_id", a.clientID)
	form.Set("client_secret", a.secret)
	res, err := a.http.PostForm(a.endpoint(endpoint), form)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	var raw json.RawMessage
	_ = json.NewDecoder(res.Body).Decode(&raw)
	return res.StatusCode, raw
}

func (a *refApp) verify(token string, audience bool) (*refClaims, error) {
	var c refClaims
	opts := []jwt.ParserOption{jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(a.issuer), jwt.WithExpirationRequired()}
	if audience {
		opts = append(opts, jwt.WithAudience(a.clientID))
	}
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) {
		res, err := a.http.Get(a.endpoint("jwks_uri"))
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		var set struct{ Keys []struct{ N, E string } }
		if err := json.NewDecoder(res.Body).Decode(&set); err != nil || len(set.Keys) == 0 {
			return nil, fmt.Errorf("no key: %v", err)
		}
		n, _ := base64.RawURLEncoding.DecodeString(set.Keys[0].N)
		e, _ := base64.RawURLEncoding.DecodeString(set.Keys[0].E)
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	}, opts...)
	if err == nil && c.Typ != "Bearer" {
		err = errors.New("not an access token")
	}
	return &c, err
}

// verifyAs is verify with the mistakes an app can make about an aud that is a list, at the step named: "text" refuses
// every list, "list" takes any.
func (a *refApp) verifyAs(step, token string, audience bool) (*refClaims, error) {
	var said refClaims
	if _, _, err := jwt.NewParser().ParseUnverified(token, &said); err == nil && len(said.Audience) > 1 {
		if a.broken == step+" text" {
			return nil, errors.New("aud is not a string")
		}
		audience = audience && a.broken != step+" list"
	}
	return a.verify(token, audience)
}

// sessionFrom reads a token answer into the session s (its id, start and end stay).
func (a *refApp) sessionFrom(raw []byte, s session, audience bool) (*session, *refClaims, bool) {
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Rexp    int64  `json:"refresh_expires_in"`
	}
	if json.Unmarshal(raw, &t) != nil || t.Refresh == "" {
		return nil, nil, false
	}
	c, err := a.verifyAs("S7", t.Access, audience)
	if err != nil {
		return nil, nil, false
	}
	s.V, s.AT, s.Exp, s.RT, s.Rexp, s.SID = 1, t.Access, c.ExpiresAt.Unix(), t.Refresh, 0, c.Sid
	if t.Rexp > 0 {
		s.Rexp = time.Now().Unix() + t.Rexp
	}
	return &s, c, true
}

// --- cookies ---

func cookieMap(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, c := range r.Cookies() {
		if _, seen := out[c.Name]; !seen {
			out[c.Name] = c.Value
		}
	}
	return out
}

func (a *refApp) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, Secure: a.names.secure,
		HttpOnly: a.broken != "S2", SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
}

// clearSession clears the session cookies the request had, but for those in keep.
func (a *refApp) clearSession(w http.ResponseWriter, r *http.Request, keep map[string]string) {
	for name := range cookieMap(r) {
		if _, kept := keep[name]; a.names.isSession(name) && !kept {
			a.setCookie(w, name, "", -1)
		}
	}
}

// readable says whether a request's session cookies are few enough characters to be read.
func readable(names cookieNames, cookies map[string]string) bool {
	n := 0
	for name, v := range cookies {
		if names.isSession(name) {
			n += len(v)
		}
	}
	return n <= 12000
}

// load reads the request's session; used is the key it was sealed with.
func (a *refApp) load(r *http.Request) (*session, sealKey, error) {
	cookies := cookieMap(r)
	value := joinSession(a.names.session, cookies)
	if value == "" || !readable(a.names, cookies) {
		return nil, sealKey{}, errors.New("no session")
	}
	associated, half := a.names.session, ""
	if a.stored {
		parts := strings.Split(value, ".")
		if len(parts) != 4 || parts[0] != "v1" || parts[1] != "s" {
			return nil, sealKey{}, errSealed
		}
		a.mu.Lock()
		value = a.store[parts[2]]
		a.mu.Unlock()
		associated, half = "matura-store:"+parts[2], parts[3]
	}
	text, used, err := openSealed(a.keys, associated, value)
	if err != nil {
		return nil, used, err
	}
	var s session
	now := time.Now().Unix()
	if json.Unmarshal([]byte(text), &s) != nil || s.V != 1 || now >= s.End || (now >= s.Exp && s.Rexp != 0 && now >= s.Rexp) {
		return nil, used, errors.New("over")
	}
	if a.stored && subtle.ConstantTimeCompare([]byte(s.H), []byte(hashed(half))) != 1 {
		return nil, used, errSealed
	}
	return &s, used, nil
}

// save writes the session with key; false when it is too large. half is the second part of a new stored session's cookie.
func (a *refApp) save(w http.ResponseWriter, r *http.Request, s *session, key sealKey, half string) bool {
	age := int(s.End - time.Now().Unix())
	if a.stored {
		if half != "" {
			s.H = hashed(half)
			a.setCookie(w, a.names.session, "v1.s."+s.ID+"."+half, age)
			a.clearSession(w, r, map[string]string{a.names.session: ""})
		}
		v, _ := key.seal("matura-store:"+s.ID, compactJSON(s))
		a.mu.Lock()
		a.store[s.ID] = v
		a.mu.Unlock()
		return true
	}
	v, err := key.seal(a.names.session, compactJSON(s))
	if err != nil {
		return false
	}
	parts := splitSession(a.names.session, v)
	if parts == nil {
		if a.broken == "S20" {
			for name, part := range splitSession(a.names.session, v[:partLength*sessionParts]) {
				a.setCookie(w, name, part, age)
			}
		}
		return false
	}
	a.clearSession(w, r, parts)
	for name, part := range parts {
		a.setCookie(w, name, part, age)
	}
	return true
}

func (a *refApp) pending(r *http.Request) pendingList {
	var l pendingList
	if text, _, err := openSealed(a.pendingKeys, a.names.pending, cookieMap(r)[a.names.pending]); err == nil {
		_ = json.Unmarshal([]byte(text), &l)
	}
	return l
}

func (a *refApp) setPending(w http.ResponseWriter, l pendingList) {
	if len(l.P) == 0 {
		a.setCookie(w, a.names.pending, "", -1)
		return
	}
	v, _ := a.pendingKeys[0].seal(a.names.pending, compactJSON(l))
	a.setCookie(w, a.names.pending, v, 600)
}

// --- answers ---

func (a *refApp) refuse(w http.ResponseWriter, r *http.Request, code string, extra map[string]any) {
	w.Header().Set("Matura-Error", code)
	w.Header().Set("Cache-Control", "no-store")
	e, known := errorTexts[code]
	if code == "unavailable" {
		w.Header().Set("Retry-After", "5")
	}
	page, _ := wantsPage(r.Method, r.Header)
	page = page || r.URL.Path == a.prefix+"/callback" || r.URL.Path == a.prefix+"/sign-in"
	if known && page {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		w.WriteHeader(e.status)
		fmt.Fprintf(w, `<!doctype html><title>Sign-in</title><p>%s</p><a href="%s/sign-in?organisation=@choose">Choose another organisation</a> <a href="%s/sign-in">Sign in again</a>`,
			html.EscapeString(e.text), a.prefix, a.prefix)
		return
	}
	status := map[string]int{"signed_out": 401, "step_up_required": 401, "invalid_token": 401, "cross_site": 403,
		"too_many_permissions": 400}[code]
	if known {
		status = e.status
	}
	body := map[string]any{"error": code}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (a *refApp) signInURL(q url.Values) string {
	if len(q) == 0 {
		return a.prefix + "/sign-in"
	}
	return a.prefix + "/sign-in?" + q.Encode()
}

// toSignIn sends a page to sign-in, and tells anything else to go there.
func (a *refApp) toSignIn(w http.ResponseWriter, r *http.Request, code string, q url.Values, returnTo string) {
	if page, _ := wantsPage(r.Method, r.Header); page {
		if returnTo != "" {
			q.Set("return_to", returnTo)
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, a.signInURL(q), http.StatusSeeOther)
		return
	}
	a.refuse(w, r, code, map[string]any{"sign_in_url": a.signInURL(q)})
}

// --- refreshing ---

func (a *refApp) lock(id string) func() {
	if a.broken == "S9" {
		return func() {}
	}
	a.mu.Lock()
	l := a.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		a.locks[id] = l
	}
	a.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// recent is the result kept for a refresh token, if it was used in the last 15 seconds.
func (a *refApp) recent(token string) (refreshed, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	d, ok := a.done[hashed(token)]
	return d, ok && time.Since(d.at) < 15*time.Second && a.broken != "S9"
}

func (a *refApp) keep(token string, s *session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done[hashed(token)] = refreshed{s, time.Now()}
}

// refresh gets new tokens for organisation org; outcome is "" or a refresh outcome of the contract.
func (a *refApp) refresh(s *session, org string) (*session, *refClaims, string) {
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.RT}, "matura_tenant": {org}}
	if org == "" {
		form.Del("matura_tenant")
	}
	status, body := a.callRealm("token_endpoint", form)
	if status != http.StatusOK {
		_, outcome := tokenError(status, body, false)
		if outcome == "spent" {
			a.keep(s.RT, nil)
		}
		return nil, nil, outcome
	}
	old, _ := a.verify(s.AT, true)
	n, c, ok := a.sessionFrom(body, *s, true)
	if !ok || (old.Subject != "" && c.Subject != old.Subject) || (org != "" && c.Tid != org && c.Tenant != org) {
		return nil, nil, "signed_out"
	}
	if !a.stored {
		a.keep(s.RT, n)
	}
	return n, c, ""
}

// authenticate is steps 3 and 4 of require: the session, refreshed when it is due. Nil: it has answered.
func (a *refApp) authenticate(w http.ResponseWriter, r *http.Request) (*session, *refClaims) {
	here := r.URL.RequestURI()
	if !returnToOK(here) {
		here = "/"
	}
	out := func(q url.Values) (*session, *refClaims) {
		a.clearSession(w, r, nil)
		a.toSignIn(w, r, "signed_out", q, here)
		return nil, nil
	}
	s, used, err := a.load(r)
	if err != nil {
		if errors.Is(err, errSealed) && a.broken == "S16" {
			http.Error(w, "the session cookie was changed", http.StatusBadRequest)
			return nil, nil
		}
		return out(url.Values{})
	}
	c, err := a.verify(s.AT, true)
	if err == nil && time.Until(time.Unix(s.Exp, 0)) >= 30*time.Second {
		return s, c
	}
	old, unlock := c, a.lock(s.ID)
	defer unlock()
	key := a.keys[0]
	if a.broken == "S17" {
		key = used
	}
	if a.stored {
		if s, _, err = a.load(r); err != nil {
			return out(url.Values{})
		}
		if c, err = a.verify(s.AT, true); err == nil && time.Until(time.Unix(s.Exp, 0)) >= 30*time.Second {
			return s, c
		}
	}
	n, outcome := (*session)(nil), ""
	if d, ok := a.recent(s.RT); ok {
		if n = d.s; n == nil {
			outcome = "spent"
		} else if c, err = a.verify(n.AT, true); err != nil || c.Tid != old.Tid {
			outcome = "spent"
		}
	} else {
		org := old.Tid
		if a.broken == "S8" {
			org = ""
		}
		n, c, outcome = a.refresh(s, org)
	}
	if outcome == "" {
		if !a.save(w, r, n, key, "") {
			a.clearSession(w, r, nil)
			a.refuse(w, r, "session_too_large", nil)
			return nil, nil
		}
		return n, c
	}
	_, navigation := wantsPage(r.Method, r.Header)
	switch outcome {
	case "spent":
		if a.stored {
			return out(url.Values{})
		}
		if !navigation {
			a.toSignIn(w, r, "signed_out", url.Values{}, "") // the cookies stay: another request may have been first
			return nil, nil
		}
		if _, again := cookieMap(r)[a.names.retry]; again {
			return out(url.Values{})
		}
		a.setCookie(w, a.names.retry, "1", 5)
		http.Redirect(w, r, here, http.StatusSeeOther)
	case "session_expired":
		if a.broken == "S10" {
			a.refuse(w, r, "access_denied", nil)
			return nil, nil
		}
		return out(url.Values{"organisation": {old.Tid}})
	case "signed_out":
		return out(url.Values{})
	case "step_up_required":
		a.toSignIn(w, r, outcome, url.Values{"organisation": {old.Tid}, "step_up": {"1"}}, here)
	case "unavailable":
		if time.Now().Unix() < s.Exp {
			return s, old
		}
		a.refuse(w, r, outcome, nil)
	default:
		a.refuse(w, r, outcome, nil)
	}
	return nil, nil
}

type needs struct {
	permission     string
	stepUp, bearer bool
}

func (a *refApp) require(n needs, h func(http.ResponseWriter, *http.Request, *refClaims)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var c *refClaims
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && n.bearer && a.broken != "S19" {
			var err error
			if c, err = a.verifyAs("S19", token, true); err != nil {
				a.refuse(w, r, "invalid_token", nil)
				return
			}
		} else {
			if !slices.Contains([]string{"GET", "HEAD", "OPTIONS"}, r.Method) && !sameSite(a.origin.String(), r.Header) {
				a.refuse(w, r, "cross_site", nil)
				return
			}
			if _, c = a.authenticate(w, r); c == nil {
				return
			}
		}
		if n.permission != "" && !c.has(n.permission) && a.broken != "S18" {
			a.refuse(w, r, "forbidden", map[string]any{"permission": n.permission})
			return
		}
		if n.stepUp && c.Acr != "2" && a.broken != "S13" {
			a.toSignIn(w, r, "step_up_required", url.Values{"organisation": {c.Tid}, "step_up": {"1"}}, r.URL.RequestURI())
			return
		}
		h(w, r, c)
	}
}

// --- routes ---

func (a *refApp) authorize(w http.ResponseWriter, r *http.Request, l pendingList, p pendingSignIn) {
	to := a.endpoint("authorization_endpoint")
	if to == "" {
		a.refuse(w, r, "unavailable", nil)
		return
	}
	now := time.Now().Unix()
	p.State, p.Verifier, p.Time = random(32), random(48), now
	a.setPending(w, l.add(p, now))
	http.Redirect(w, r, to+"?"+authorizationParameters(a.clientID, a.origin.String(), a.prefix, p).Encode(), http.StatusSeeOther)
}

func (a *refApp) signIn(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := pendingSignIn{ReturnTo: q.Get("return_to"), Org: q.Get("organisation"), StepUp: q.Get("step_up") == "1"}
	if !returnToOK(p.ReturnTo) && (a.broken != "S5" || p.ReturnTo == "") {
		p.ReturnTo = "/"
	}
	if p.Org != "" && !organisationRule.MatchString(p.Org) {
		a.refuse(w, r, "not_a_member", nil)
		return
	}
	a.authorize(w, r, a.pending(r), p)
}

func (a *refApp) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list := a.pending(r)
	p, rest := list.take(q.Get("state"), time.Now().Unix())
	if p == nil && a.broken == "S4" && len(list.P) > 0 {
		p, rest = &list.P[len(list.P)-1], pendingList{}
	}
	if p == nil {
		a.refuse(w, r, "state", nil)
		return
	}
	if a.broken == "S4 used" {
		rest = list
	}
	announced := false
	if d, err := a.discovery(); err == nil {
		announced = d["authorization_response_iss_parameter_supported"] == true && a.broken != "S6 none"
	}
	outcome := ""
	switch iss, sent := q["iss"]; {
	case (sent && iss[0] != a.issuer || !sent && announced) && a.broken != "S6":
		outcome = "state"
	case q.Get("error") != "":
		outcome = callbackError(q.Get("error"), q.Get("error_description"), p.Attempt > 0)
	}
	var s *session
	var c *refClaims
	if outcome == "" {
		status, body := a.callRealm("token_endpoint", url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")},
			"redirect_uri": {a.origin.String() + a.prefix + "/callback"}, "code_verifier": {p.Verifier}})
		if status != http.StatusOK {
			outcome, _ = tokenError(status, body, p.Attempt > 0)
		} else {
			now := time.Now().Unix()
			var ok bool
			s, c, ok = a.sessionFrom(body, session{ID: random(16), Iat: now, End: now + 43200}, a.broken != "S7")
			switch {
			case !ok:
				outcome = "sign_in_failed"
			case c.Tid == "":
				outcome = "no_organisation"
			case p.StepUp && c.Acr != "2" && a.broken != "S13":
				outcome = "step_up_failed"
			}
		}
	}
	if outcome == "again" || outcome == "again_with_step_up" {
		org := p.Org
		if org == "@choose" {
			org = ""
		}
		a.authorize(w, r, rest, pendingSignIn{ReturnTo: p.ReturnTo, Org: org, StepUp: p.StepUp || outcome != "again", Attempt: 1})
		return
	}
	a.setPending(w, rest)
	if outcome == "" {
		half := ""
		if a.stored {
			half = random(32)
			if before, _, err := a.load(r); err == nil {
				a.mu.Lock()
				delete(a.store, before.ID)
				a.mu.Unlock()
			}
		}
		if !a.save(w, r, s, a.keys[0], half) {
			outcome = "session_too_large"
		}
	}
	if outcome != "" {
		a.refuse(w, r, outcome, nil)
		return
	}
	http.Redirect(w, r, p.ReturnTo, http.StatusSeeOther)
}

func (a *refApp) crossSite(w http.ResponseWriter, r *http.Request) bool {
	if sameSite(a.origin.String(), r.Header) || a.broken == "S15" || a.broken == "S15 null" && r.Header.Get("Origin") == "null" {
		return false
	}
	a.refuse(w, r, "cross_site", nil)
	return true
}

func (a *refApp) finished(w http.ResponseWriter, r *http.Request, to string, body any) {
	w.Header().Set("Cache-Control", "no-store")
	if page, _ := wantsPage(r.Method, r.Header); page {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	writeJSON(w, body)
}

func (a *refApp) switchTo(w http.ResponseWriter, r *http.Request) {
	if a.crossSite(w, r) {
		return
	}
	org, to := r.PostFormValue("organisation"), r.PostFormValue("return_to")
	if !returnToOK(to) {
		to = "/"
	}
	if !organisationRule.MatchString(org) {
		a.refuse(w, r, "not_a_member", nil)
		return
	}
	if strings.HasPrefix(org, "@") {
		at := a.signInURL(url.Values{"organisation": {org}, "return_to": {to}})
		a.finished(w, r, at, map[string]string{"redirect": at})
		return
	}
	named := url.Values{"organisation": {org}}
	s, _, err := a.load(r)
	if err != nil {
		a.clearSession(w, r, nil)
		a.toSignIn(w, r, "signed_out", named, to)
		return
	}
	defer a.lock(s.ID)()
	if s = a.newest(r, s); s == nil {
		a.toSignIn(w, r, "signed_out", named, to)
		return
	}
	n, c, outcome := a.refresh(s, org)
	switch outcome {
	case "":
		if !a.save(w, r, n, a.keys[0], "") {
			a.clearSession(w, r, nil)
			a.refuse(w, r, "session_too_large", nil)
			return
		}
		a.finished(w, r, to, map[string]any{"organisation": map[string]string{"id": c.Tid, "slug": c.Tenant}})
	case "step_up_required":
		if a.broken != "S12" {
			named.Set("step_up", "1")
		}
		a.toSignIn(w, r, outcome, named, to)
	case "session_expired", "signed_out", "spent":
		a.toSignIn(w, r, "signed_out", named, to)
	default:
		if a.broken == "S11" {
			a.clearSession(w, r, nil)
		}
		a.refuse(w, r, outcome, nil)
	}
}

// newest follows the results kept for the request's session to the last one; nil when it was signed out. The lock is held.
func (a *refApp) newest(r *http.Request, s *session) *session {
	if a.stored {
		s, _, _ = a.load(r)
		return s
	}
	for {
		d, ok := a.recent(s.RT)
		if !ok {
			return s
		}
		if d.s == nil {
			return nil
		}
		s = d.s
	}
}

func (a *refApp) signOut(w http.ResponseWriter, r *http.Request) {
	if a.crossSite(w, r) {
		return
	}
	to := "/"
	if s, _, err := a.load(r); err == nil {
		defer a.lock(s.ID)()
		if s = a.newest(r, s); s != nil {
			if a.broken != "S14" {
				if status, _ := a.callRealm("end_session_endpoint", url.Values{"refresh_token": {s.RT}}); status < 200 || status > 299 {
					to = a.endpoint("end_session_endpoint") + "?" + url.Values{"client_id": {a.clientID},
						"post_logout_redirect_uri": {a.origin.String() + "/"}}.Encode()
				}
			}
			if a.stored {
				a.mu.Lock()
				delete(a.store, s.ID)
				a.mu.Unlock()
			} else {
				a.keep(s.RT, nil)
			}
		}
	}
	a.clearSession(w, r, nil)
	a.finished(w, r, to, map[string]string{"redirect": to})
}

func (a *refApp) meRoute(w http.ResponseWriter, r *http.Request) {
	s, c := a.authenticate(w, r)
	if c == nil {
		return
	}
	out := map[string]any{
		"user":         map[string]string{"id": c.Subject, "email": c.Email, "name": c.Name},
		"organisation": map[string]string{"id": c.Tid, "slug": c.Tenant}, "organisation_roles": c.Troles, "roles": c.Roles,
		"permissions": c.Perms, "step_up": c.Acr == "2", "portal_url": a.maturaURL + "/portal/",
	}
	if a.broken == "S3" {
		out["access_token"] = s.AT
	}
	if names := r.URL.Query()["permission"]; len(names) > 20 {
		a.refuse(w, r, "too_many_permissions", nil)
		return
	} else if len(names) > 0 {
		allowed := map[string]bool{}
		for _, n := range names {
			allowed[n] = c.has(n)
		}
		out["allowed"] = allowed
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
}

func (a *refApp) organisations(w http.ResponseWriter, r *http.Request) {
	s, c := a.authenticate(w, r)
	if c == nil {
		return
	}
	req, _ := http.NewRequest(http.MethodGet, a.maturaURL+"/v1/me/tenants", nil)
	req.Header.Set("Authorization", "Bearer "+s.AT)
	res, err := a.http.Do(req)
	if err != nil {
		a.refuse(w, r, "unavailable", nil)
		return
	}
	defer res.Body.Close()
	var in struct{ Items []map[string]any }
	_ = json.NewDecoder(res.Body).Decode(&in)
	list := []map[string]any{}
	for _, t := range in.Items {
		o := map[string]any{"current": t["id"] == c.Tid}
		for _, k := range []string{"id", "slug", "name", "selectable", "reason", "requires_mfa"} {
			o[k] = t[k]
		}
		list = append(list, o)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{"organisations": list})
}

func (a *refApp) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/sign-in", a.signIn)
	mux.HandleFunc("GET /auth/callback", a.callback)
	mux.HandleFunc("POST /auth/sign-out", a.signOut)
	mux.HandleFunc("POST /auth/switch", a.switchTo)
	mux.HandleFunc("GET /auth/me", a.meRoute)
	mux.HandleFunc("GET /auth/organisations", a.organisations)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "Notes") })
	page := func(w http.ResponseWriter, _ *http.Request, c *refClaims) {
		fmt.Fprintf(w, "<h1>Notes of %s</h1>Signed in as %s", html.EscapeString(c.Tenant), html.EscapeString(c.Email))
	}
	notes := a.require(needs{}, page)
	if a.broken == "S1" {
		notes = func(w http.ResponseWriter, r *http.Request) {
			if _, _, err := a.load(r); err != nil {
				http.Redirect(w, r, "/auth/sign-in?return_to=/notes", http.StatusSeeOther) // forgets the query
				return
			}
			a.require(needs{}, page)(w, r)
		}
	}
	mux.HandleFunc("GET /notes", notes)
	mux.HandleFunc("GET /admin", a.require(needs{permission: "note.write", stepUp: true}, page))
	mux.HandleFunc("GET /api/notes", a.require(needs{bearer: true}, func(w http.ResponseWriter, _ *http.Request, c *refClaims) {
		writeJSON(w, map[string]string{"organisation": strconv.Quote(c.Tenant)})
	}))
	return mux
}
