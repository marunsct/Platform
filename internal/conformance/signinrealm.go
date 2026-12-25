// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"crypto/sha256"
	"crypto/subtle"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const oidcPath = "/protocol/openid-connect"

// testOrg is an organisation the realm knows. The test person belongs to those of the realm's members list.
type testOrg struct{ id, slug, name string }

func (o testOrg) is(named string) bool { return named == o.id || named == o.slug }

// signInPlan is how the realm answers the next sign-in, and the session that comes of it.
type signInPlan struct {
	org     testOrg
	perms   []string
	life    time.Duration // of the first access token; refreshed ones live 5 minutes
	stepUp  bool          // a request with acr_values=2 gets a second factor
	anyCode bool          // the code is accepted whatever the PKCE verifier, so that only the app's own checks count
	iss     string        // the iss of the authorisation answer; "" the realm's, "-" none
	// what is wrong with the access token
	audience    any // its aud in place of the client id: a string or a list
	strangerKey bool
	idToken     bool // the ID token in the access token's place
	pad         int  // bytes added to it
	// what refreshes answer
	refuse  string          // every refresh is refused with this code
	needMFA map[string]bool // organisations (by id) that refuse a session without a second factor
	delay   time.Duration   // before each refresh is answered
}

// realmSession is a sign-in session at the realm. Its refresh tokens rotate and each is accepted once.
type realmSession struct {
	signInPlan
	sid   string
	acr   string
	ended bool
	used  map[string]int // refresh token → how often it was presented
	last  string         // the newest refresh token
	asked []string       // matura_tenant of each refresh
}

type realmCode struct {
	session     *realmSession
	redirectURI string
	challenge   string
}

// signInRealm is the part of the test issuer that signs a person in without a page, as Matura's realm does otherwise:
// authorisation code with PKCE, matura_tenant, step-up, rotating refresh tokens, logout and revocation; and maturad's
// GET /v1/me/tenants.
type signInRealm struct {
	iss                        *Issuer
	clientID, secret, callback string
	person                     principal
	members                    []testOrg

	mu         sync.Mutex
	plan       signInPlan
	failLogout bool
	codes      map[string]*realmCode
	refresh    map[string]*realmSession
	access     map[string]*realmSession
	requests   []url.Values    // authorisation requests, in order
	started    []*realmSession // sessions whose code was exchanged, in order
	complaints []string        // what was wrong with the app's own requests
	logouts    []url.Values    // forms sent to the logout endpoint
	revoked    []url.Values
}

func (i *Issuer) startRealm(clientID, secret, callback string, person principal, members []testOrg) *signInRealm {
	r := &signInRealm{iss: i, clientID: clientID, secret: secret, callback: callback, person: person, members: members,
		codes: map[string]*realmCode{}, refresh: map[string]*realmSession{}, access: map[string]*realmSession{}}
	i.realm = r
	base := RealmPath + oidcPath
	i.mux.HandleFunc("GET "+base+"/auth", r.authorize)
	i.mux.HandleFunc("POST "+base+"/token", r.token)
	i.mux.HandleFunc("POST "+base+"/logout", r.logout)
	i.mux.HandleFunc("GET "+base+"/logout", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	i.mux.HandleFunc("POST "+base+"/revoke", r.revoke)
	i.mux.HandleFunc("GET /v1/me/tenants", r.tenants)
	return r
}

func (r *signInRealm) describe(doc map[string]any) {
	doc["end_session_endpoint"] = r.iss.url + oidcPath + "/logout"
	doc["revocation_endpoint"] = r.iss.url + oidcPath + "/revoke"
	doc["code_challenge_methods_supported"] = []string{"S256"}
	doc["grant_types_supported"] = []string{"authorization_code", "refresh_token"}
	doc["authorization_response_iss_parameter_supported"] = true
}

// next sets how the realm answers from here on.
func (r *signInRealm) next(p signInPlan) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p.life == 0 {
		p.life = 5 * time.Minute
	}
	r.plan, r.failLogout = p, false
}

func (r *signInRealm) complain(what string) { r.complaints = append(r.complaints, what) }

func (r *signInRealm) authorize(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, q)
	bad := ""
	switch {
	case q.Get("client_id") != r.clientID:
		bad = "client_id is not " + r.clientID
	case q.Get("redirect_uri") != r.callback:
		bad = "redirect_uri is not " + r.callback
	case q.Get("response_type") != "code":
		bad = "response_type is not code"
	case q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		bad = "no PKCE challenge with the method S256"
	case len(q.Get("state")) < 22:
		bad = "state has fewer than 128 bits"
	case !strings.Contains(" "+q.Get("scope")+" ", " openid "):
		bad = "scope does not name openid"
	}
	if bad != "" {
		r.complain("authorisation request: " + bad)
		http.Error(w, bad, http.StatusBadRequest)
		return
	}
	answer := url.Values{"state": {q.Get("state")}}
	switch r.plan.iss {
	case "":
		answer.Set("iss", r.iss.url)
	case "-":
	default:
		answer.Set("iss", r.plan.iss)
	}
	s := &realmSession{signInPlan: r.plan, sid: uuid.NewString(), acr: "1", used: map[string]int{}}
	if q.Get("acr_values") == "2" && r.plan.stepUp {
		s.acr = "2"
	}
	refusal := ""
	if named := q.Get("matura_tenant"); named != "" && !strings.HasPrefix(named, "@") {
		org, ok := r.member(named)
		if !ok {
			refusal = "not_a_member"
		}
		s.org = org
	}
	if refusal == "" && s.needMFA[s.org.id] && s.acr != "2" {
		refusal = "mfa_required"
	}
	if refusal != "" {
		answer.Set("error", "access_denied")
		answer.Set("error_description", refusal)
	} else {
		answer.Set("code", r.newCode(&realmCode{session: s, redirectURI: q.Get("redirect_uri"), challenge: q.Get("code_challenge")}))
	}
	http.Redirect(w, req, r.callback+"?"+answer.Encode(), http.StatusFound)
}

func (r *signInRealm) member(named string) (testOrg, bool) {
	for _, o := range r.members {
		if o.is(named) {
			return o, true
		}
	}
	return testOrg{}, false
}

func (r *signInRealm) newCode(c *realmCode) string {
	code := "code-" + randomHex(16)
	r.codes[code] = c
	return code
}

// freshCode gives a second code for the sign-in of a callback address, as if the first had not been used.
func (r *signInRealm) freshCode(callback *url.URL) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := callback.Query()
	if c := r.codes[q.Get("code")]; c != nil {
		q.Set("code", r.newCode(&realmCode{session: c.session, redirectURI: c.redirectURI, challenge: c.challenge}))
	}
	u := *callback
	u.RawQuery = q.Encode()
	return u.String()
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	writeJSON(w, map[string]string{"error": code, "error_description": description})
}

// client checks the app's credentials: from the form or with HTTP Basic. The kit prints a secret; an app that is a
// public client sends none.
func (r *signInRealm) client(w http.ResponseWriter, req *http.Request) bool {
	id, secret := req.PostFormValue("client_id"), req.PostFormValue("client_secret")
	if user, pass, ok := req.BasicAuth(); ok {
		id, secret = user, pass
	}
	if id != r.clientID || (secret != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(r.secret)) != 1) {
		r.complain("token, logout or revocation request: wrong client_id or client_secret")
		oauthError(w, http.StatusUnauthorized, "invalid_client", "Invalid client or Invalid client credentials")
		return false
	}
	return true
}

func (r *signInRealm) token(w http.ResponseWriter, req *http.Request) {
	if delay := r.arrive(req); delay > 0 {
		time.Sleep(delay)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.client(w, req) {
		return
	}
	switch req.PostFormValue("grant_type") {
	case "authorization_code":
		c := r.codes[req.PostFormValue("code")]
		if c == nil || c.redirectURI == "" {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "Code not valid")
			return
		}
		sum := sha256.Sum256([]byte(req.PostFormValue("code_verifier")))
		if req.PostFormValue("redirect_uri") != c.redirectURI || (b64(sum[:]) != c.challenge && !c.session.anyCode) {
			r.complain("code exchange: redirect_uri or code_verifier does not fit the authorisation request")
			oauthError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed or incorrect redirect_uri")
			return
		}
		c.redirectURI = "" // used
		r.started = append(r.started, c.session)
		r.answer(w, c.session, c.session.life)
	case "refresh_token":
		token := req.PostFormValue("refresh_token")
		s := r.refresh[token]
		if s == nil || s.ended || s.last != token {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "Token is not active")
			return
		}
		org, member := s.org, true
		if named := req.PostFormValue("matura_tenant"); named != "" {
			org, member = r.member(named)
		}
		refusal := ""
		switch {
		case s.refuse != "":
			refusal = s.refuse
			s.ended = refusal == "session_expired"
		case !member:
			refusal = "not_a_member"
		case s.needMFA[org.id] && s.acr != "2":
			refusal = "mfa_required"
		}
		if refusal != "" { // the refresh token stays good, as Matura's realm keeps it
			oauthError(w, http.StatusForbidden, "access_denied", refusal)
			return
		}
		s.org = org
		r.answer(w, s, 5*time.Minute)
	default:
		r.complain("token request: grant_type " + req.PostFormValue("grant_type"))
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "")
	}
}

// arrive counts a refresh when it comes in, before the wait that lets others overtake it.
func (r *signInRealm) arrive(req *http.Request) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.PostFormValue("grant_type") != "refresh_token" {
		return 0
	}
	token := req.PostFormValue("refresh_token")
	s := r.refresh[token]
	if s == nil {
		return 0
	}
	s.used[token]++
	s.asked = append(s.asked, req.PostFormValue("matura_tenant"))
	return s.delay
}

func (r *signInRealm) answer(w http.ResponseWriter, s *realmSession, life time.Duration) {
	now := time.Now()
	claims := jwt.MapClaims{
		"typ": "Bearer", "iss": r.iss.url, "aud": r.clientID, "azp": r.clientID, "sub": r.person.userID, "sid": s.sid,
		"iat": now.Unix(), "exp": now.Add(life).Unix(), "jti": uuid.NewString(),
		"email": r.person.email, "email_verified": true, "name": r.person.name,
		"tid": s.org.id, "tenant": s.org.slug, "wid": r.person.wid, "troles": []string{"member"},
		"roles": []string{"conformance"}, "perms": s.perms, "kind": "human", "acr": s.acr, "pmode": "shared",
		"ver": map[string]int{"u": 1, "m": 1, "t": 1},
	}
	id := jwt.MapClaims{"typ": "ID", "iss": r.iss.url, "aud": r.clientID, "azp": r.clientID, "sub": r.person.userID,
		"sid": s.sid, "iat": now.Unix(), "exp": now.Add(life).Unix(), "at_hash": randomHex(8), "tid": s.org.id,
		"tenant": s.org.slug, "email": r.person.email}
	if s.audience != nil {
		claims["aud"] = s.audience
	}
	if s.pad > 0 {
		claims["padding"] = randomHex(s.pad / 2)
	}
	sign := r.iss.Sign
	if s.strangerKey {
		sign = r.iss.SignUnknown
	}
	access, err := sign(claims)
	idToken, err2 := r.iss.Sign(id)
	if err != nil || err2 != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "the test issuer cannot sign")
		return
	}
	if s.idToken {
		access = idToken
	}
	s.last = "refresh-" + randomHex(200) // as long as Keycloak's
	r.refresh[s.last], r.access[access] = s, s
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{"access_token": access, "expires_in": int(life.Seconds()), "refresh_token": s.last,
		"refresh_expires_in": 1800, "token_type": "Bearer", "id_token": idToken, "scope": "openid", "session_state": s.sid})
}

func (r *signInRealm) logout(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.client(w, req) {
		return
	}
	r.logouts = append(r.logouts, req.PostForm)
	s := r.refresh[req.PostFormValue("refresh_token")]
	if r.failLogout || s == nil {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "Invalid refresh token")
		return
	}
	s.ended = true
	w.WriteHeader(http.StatusNoContent)
}

func (r *signInRealm) revoke(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.client(w, req) {
		return
	}
	r.revoked = append(r.revoked, req.PostForm)
	if s := r.refresh[req.PostFormValue("token")]; s != nil {
		s.ended = true
	}
	w.WriteHeader(http.StatusOK)
}

func (r *signInRealm) tenants(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.access[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]
	if s == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	items := []map[string]any{}
	for _, o := range r.members {
		items = append(items, map[string]any{"id": o.id, "slug": o.slug, "name": o.name, "status": "active",
			"tenant_role": "member", "last_used": o == s.org, "app_enabled": true, "selectable": true, "reason": nil,
			"requires_mfa": s.needMFA[o.id]})
	}
	writeJSON(w, map[string]any{"items": items})
}

// --- what the checker asks the realm ---

// mark is a point in the realm's record, to look at what came after it.
type mark struct{ requests, logouts, revoked, complaints int }

func (r *signInRealm) mark() mark {
	r.mu.Lock()
	defer r.mu.Unlock()
	return mark{len(r.requests), len(r.logouts), len(r.revoked), len(r.complaints)}
}

// requestsSince are the authorisation requests since m.
func (r *signInRealm) requestsSince(m mark) []url.Values {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]url.Values{}, r.requests[m.requests:]...)
}

func (r *signInRealm) logoutsSince(m mark) []url.Values {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]url.Values{}, r.logouts[m.logouts:]...)
}

func (r *signInRealm) endedSince(m mark) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.logouts) - m.logouts + len(r.revoked) - m.revoked
}

func (r *signInRealm) complaintsSince(m mark) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.complaints[m.complaints:], "; ")
}

// latest is a copy of the session of the last code the app exchanged; the zero value when it exchanged none.
func (r *signInRealm) latest() realmSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.started) == 0 {
		return realmSession{}
	}
	s := *r.started[len(r.started)-1]
	s.used, s.asked = maps.Clone(s.used), slices.Clone(s.asked)
	return s
}

// tokens are all the tokens the realm has given out, for looking whether one shows where it must not.
func (r *signInRealm) tokens() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Concat(slices.Collect(maps.Keys(r.access)), slices.Collect(maps.Keys(r.refresh)))
}
