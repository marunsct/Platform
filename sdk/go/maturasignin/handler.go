// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// formLimit is the largest form the routes read.
const formLimit = 64 << 10

// visit is one request with how the kit answers it.
type visit struct {
	k                *Kit
	w                http.ResponseWriter
	r                *http.Request
	page, navigation bool // a refusal is a page; a missing session is a redirect
	cookies          bool // a cookie was set
}

func (v *visit) noStore() { v.w.Header().Set("Cache-Control", "no-store") }

func (v *visit) json(status int, body any) {
	v.noStore()
	v.w.Header().Set("Content-Type", "application/json")
	v.w.WriteHeader(status)
	_ = json.NewEncoder(v.w).Encode(body)
}

// redirect sends the browser on. http.Redirect would rewrite the path.
func (v *visit) redirect(to string) {
	v.noStore()
	v.w.Header().Set("Location", to)
	v.w.WriteHeader(http.StatusSeeOther)
}

func (k *Kit) signInURL(q url.Values) string {
	if len(q) == 0 {
		return k.o.Prefix + "/sign-in"
	}
	return k.o.Prefix + "/sign-in?" + q.Encode()
}

// refuse answers with a code of the contract; extra are more fields for JSON.
func (v *visit) refuse(code string, extra map[string]any) {
	h := v.w.Header()
	h.Set("Matura-Error", code)
	if code == unavailable {
		h.Set("Retry-After", "5")
	}
	e, hasPage := errorTexts[code]
	if hasPage && v.page {
		v.errorPage(code, e)
		return
	}
	if !hasPage {
		e.status = jsonStatus[code]
	}
	body := map[string]any{"error": code}
	for name, x := range extra {
		body[name] = x
	}
	v.json(e.status, body)
}

func (v *visit) errorPage(code string, e errorText) {
	k, h := v.k, v.w.Header()
	p := ErrorPage{Code: code, Status: e.status, Text: e.text, SignInURL: k.signInURL(nil),
		ChooseURL: k.o.Prefix + "/sign-in?organisation=@choose", PortalURL: k.o.PortalURL}
	v.noStore()
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer") // the address of a callback holds a code
	if k.o.ErrorPage != nil {
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		w := &errorWriter{ResponseWriter: v.w, status: p.Status}
		k.o.ErrorPage(w, v.r, p)
		w.WriteHeader(p.Status) // when it wrote nothing
		return
	}
	for name, value := range errorHeaders {
		h.Set(name, value)
	}
	v.w.WriteHeader(p.Status)
	_, _ = io.WriteString(v.w, errorHTML(code, k.o.Prefix, k.o.PortalURL))
}

// toSignIn sends a page to sign-in, to come back to returnTo, and tells anything else to go there.
func (v *visit) toSignIn(code string, q url.Values, returnTo string) {
	if v.page {
		if q == nil {
			q = url.Values{}
		}
		q.Set("return_to", returnTo)
		v.redirect(v.k.signInURL(q))
		return
	}
	v.refuse(code, map[string]any{"sign_in_url": v.k.signInURL(q)})
}

// signedOut answers a request without a session, and clears what cookies it had.
func (v *visit) signedOut(q url.Values, returnTo string) {
	v.clearSession(nil)
	v.toSignIn(signedOut, q, returnTo)
}

func organisation(org string) url.Values {
	if org == "" {
		return nil
	}
	return url.Values{"organisation": {org}}
}

func stepUp(org string) url.Values {
	return url.Values{"organisation": {org}, "step_up": {"1"}}
}

// here is the request's own address, if it may be redirected to.
func (v *visit) here() string {
	at := v.r.RequestURI // as the browser sent it, whatever a middleware did to r.URL
	if at == "" {
		at = v.r.URL.RequestURI()
	}
	if !returnToOK(at) {
		return v.k.o.AfterSignIn
	}
	return at
}

// authenticate is steps 3 and 4 of require: the session, refreshed when it is due, and who it is for. Nil: it has
// answered.
func (v *visit) authenticate() (*record, *matura.Principal) {
	k, ctx := v.k, v.r.Context()
	s, err := k.load(ctx, v.r)
	if err != nil {
		k.report(v.r, err)
		v.refuse(unavailable, nil)
		return nil, nil
	}
	if s == nil {
		v.signedOut(nil, v.here())
		return nil, nil
	}
	rl, err := k.findRealm(ctx)
	if err != nil {
		k.report(v.r, err)
		v.refuse(unavailable, nil)
		return nil, nil
	}
	p, err := rl.verifier.Verify(ctx, s.Access)
	if err != nil && !errors.Is(err, matura.ErrInvalidToken) { // no keys, or no permissions
		k.report(v.r, err)
		v.refuse(unavailable, nil)
		return nil, nil
	}
	if err == nil && s.Expires-k.now() >= refreshEarly {
		return s, p
	}
	next, outcome := k.refresh(ctx, v.r, rl, s)
	_, org := s.whose()
	switch outcome {
	case "":
		if !v.setSession(next, "") {
			k.keep(s.Refresh, nil, signedOut)
			v.clearSession(nil)
			v.refuse(tooLarge, nil)
			return nil, nil
		}
		if p, err = rl.verifier.Verify(ctx, next.Access); err == nil {
			return next, p
		}
		if errors.Is(err, matura.ErrInvalidToken) { // revoked in this moment
			v.signedOut(nil, v.here())
			return nil, nil
		}
		k.report(v.r, err)
		v.refuse(unavailable, nil)
	case spent:
		switch _, retried := cookieMap(v.r)[k.names.retry]; {
		case k.o.Store != nil || v.navigation && retried:
			v.signedOut(nil, v.here())
		case v.navigation: // another request may have been first, and its answer has set the new cookies by now
			v.setCookie(k.names.retry, "1", 5)
			v.redirect(v.here())
		default:
			v.toSignIn(signedOut, nil, "")
		}
	case sessionExpired:
		v.signedOut(organisation(org), v.here())
	case signedOut:
		v.signedOut(nil, v.here())
	case stepUpRequired:
		v.toSignIn(outcome, stepUp(org), v.here())
	case unavailable:
		if err == nil && k.now() < s.Expires {
			return s, p
		}
		v.refuse(outcome, nil)
	default:
		v.refuse(outcome, nil)
	}
	return nil, nil
}

// crossSite refuses a request that another site's page may have made; true: it has answered.
func (v *visit) crossSite() bool {
	if sameSite(v.k.origin, v.r.Header) {
		return false
	}
	v.refuse("cross_site", nil)
	return true
}

// --- the app's own routes ---

// RequireOption says what a route needs beyond a session.
type RequireOption func(*needs)

type needs struct {
	permissions    []string
	stepUp, bearer bool
}

// WithPermission needs a permission of the app's manifest, such as note.write. Given more than once, all are needed.
func WithPermission(permission string) RequireOption {
	return func(n *needs) { n.permissions = append(n.permissions, permission) }
}

// WithStepUp needs a second factor in this session. A page goes to Matura for it and comes back. An API key
// is refused.
func WithStepUp() RequireOption { return func(n *needs) { n.stepUp = true } }

// WithBearer also accepts Authorization: Bearer with an access token for this app, for agents and scripts,
// and API keys where Options.APIKeys is set. The cookie and
// the cross-site rule do not count for such a request.
func WithBearer() RequireOption { return func(n *needs) { n.bearer = true } }

// Require serves next to people who are signed in (contract §13.4). In next, SessionFrom(r.Context()) is their session,
// and matura.PrincipalFrom works too. Without a session a page is sent to sign-in and comes back; anything else gets 401
// with JSON. Every method but GET, HEAD and OPTIONS is refused when another site's page may have sent it, so next needs no
// CSRF token; keep changes out of GET.
func (k *Kit) Require(next http.Handler, options ...RequireOption) http.Handler {
	var n needs
	for _, o := range options {
		o(&n)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := &visit{k: k, w: w, r: r}
		s, answered := v.admit(n)
		if answered {
			return
		}
		ctx := matura.WithPrincipal(context.WithValue(r.Context(), sessionKey{}, s), s.Principal)
		if v.cookies {
			w = &uncached{ResponseWriter: w}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (v *visit) admit(n needs) (s *Session, answered bool) {
	k, r := v.k, v.r
	var p *matura.Principal
	scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	bearer := n.bearer && strings.EqualFold(scheme, "bearer")
	if bearer {
		if p, s = v.bearer(); p == nil {
			return nil, true
		}
	} else {
		_, v.navigation = wantsPage(r.Method, r.Header)
		v.page = v.navigation
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if v.crossSite() {
				return nil, true
			}
		}
		var kept *record
		if kept, p = v.authenticate(); p == nil {
			return nil, true
		}
		s = &Session{Principal: p, AccessToken: kept.Access, ExpiresAt: time.Unix(kept.Expires, 0), kit: k}
	}
	for _, permission := range n.permissions {
		switch err := p.RequirePermission(permission); {
		case errors.Is(err, matura.ErrPermissionsNotExpanded):
			k.report(r, err)
			v.refuse("permissions_not_expanded", nil)
			return nil, true
		case err != nil:
			v.refuse("forbidden", map[string]any{"permission": permission})
			return nil, true
		}
	}
	if n.stepUp && p.APIKey != nil {
		v.refuse("key_not_allowed", nil)
		return nil, true
	}
	if n.stepUp && !p.MFA {
		if bearer { // a sign-in does not help a program, which is told what its token lacks (RFC 9470)
			v.w.Header().Set("WWW-Authenticate",
				`Bearer realm="matura", error="insufficient_user_authentication", acr_values="2"`)
			v.refuse(stepUpRequired, nil)
		} else {
			v.toSignIn(stepUpRequired, stepUp(p.TenantID), v.here())
		}
		return nil, true
	}
	return s, false
}

func (v *visit) bearer() (*matura.Principal, *Session) {
	k, ctx := v.k, v.r.Context()
	token, err := matura.Bearer(v.r.Header.Get("Authorization"))
	var p *matura.Principal
	if err == nil && k.o.APIKeys != nil && matura.IsAPIKey(token) {
		p, err = k.o.APIKeys.Verify(ctx, token)
	} else if err == nil {
		var rl *realm
		if rl, err = k.findRealm(ctx); err == nil {
			p, err = rl.verifier.Verify(ctx, token)
		}
	}
	switch {
	case errors.Is(err, matura.ErrInvalidToken):
		v.w.Header().Set("WWW-Authenticate", `Bearer realm="matura", error="invalid_token"`)
		v.refuse("invalid_token", nil)
	case err != nil:
		k.report(v.r, err)
		v.refuse(unavailable, nil)
	case p.TenantID == "":
		v.refuse("no_organisation", nil)
	case p.APIKey != nil: // the key is not handed on: another service must not get it as if it were a token
		return p, &Session{Principal: p, ExpiresAt: p.APIKey.ExpiresAt, kit: k}
	default:
		return p, &Session{Principal: p, AccessToken: token, ExpiresAt: time.Unix(p.Claims.ExpiresAt, 0), kit: k}
	}
	return nil, nil
}

// errorWriter gives an app's own error page the status of its code, where it says 200 or nothing.
type errorWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (e *errorWriter) WriteHeader(status int) {
	if e.wrote {
		return
	}
	if status == http.StatusOK {
		status = e.status
	}
	e.wrote = status >= 200
	e.ResponseWriter.WriteHeader(status)
}

func (e *errorWriter) Write(b []byte) (int, error) {
	e.WriteHeader(e.status)
	return e.ResponseWriter.Write(b)
}

func (e *errorWriter) Flush() {
	e.WriteHeader(e.status)
	_ = http.NewResponseController(e.ResponseWriter).Flush()
}

// uncached keeps an answer that carries the session's cookies out of every cache, whatever the handler says.
type uncached struct{ http.ResponseWriter }

func (u *uncached) WriteHeader(status int) {
	u.Header().Set("Cache-Control", "no-store")
	u.ResponseWriter.WriteHeader(status)
}

func (u *uncached) Write(b []byte) (int, error) {
	u.Header().Set("Cache-Control", "no-store") // no effect once the header is out
	return u.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController.
func (u *uncached) Unwrap() http.ResponseWriter { return u.ResponseWriter }

func (u *uncached) Flush() {
	u.Header().Set("Cache-Control", "no-store")
	_ = http.NewResponseController(u.ResponseWriter).Flush()
}

func (u *uncached) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(u.ResponseWriter).Hijack()
}

// --- the kit's routes ---

// Handler serves the kit's routes under Prefix: sign-in, callback, sign-out, switch, me, organisations and
// backchannel-logout. Mount it at Prefix()+"/", without http.StripPrefix.
func (k *Kit) Handler() http.Handler {
	type route struct {
		method string
		page   func(method string, h http.Header) (page, navigation bool)
		serve  func(*visit)
	}
	always := func(string, http.Header) (bool, bool) { return true, true }
	program := func(string, http.Header) (bool, bool) { return false, false }
	routes := map[string]route{
		"/sign-in":            {http.MethodGet, always, (*visit).signIn},
		"/callback":           {http.MethodGet, always, (*visit).callback},
		"/sign-out":           {http.MethodPost, wantsPage, (*visit).signOut},
		"/switch":             {http.MethodPost, wantsPage, (*visit).switchTo},
		"/me":                 {http.MethodGet, wantsPage, (*visit).me},
		"/organisations":      {http.MethodGet, wantsPage, (*visit).organisations},
		"/backchannel-logout": {http.MethodPost, program, (*visit).backchannelLogout},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := &visit{k: k, w: w, r: r}
		path, under := strings.CutPrefix(r.URL.Path, k.o.Prefix)
		at, known := routes[path]
		switch {
		case !under || !known:
			v.refuse("not_found", nil)
		case r.Method != at.method:
			w.Header().Set("Allow", at.method)
			v.refuse("method_not_allowed", nil)
		default:
			v.page, v.navigation = at.page(r.Method, r.Header)
			if r.Method == http.MethodPost {
				r.Body = http.MaxBytesReader(w, r.Body, formLimit)
			}
			at.serve(v)
		}
	})
}

// field is a field of a form sent as application/x-www-form-urlencoded; other bodies have none.
func (v *visit) field(name string) string {
	kind, _, _ := strings.Cut(v.r.Header.Get("Content-Type"), ";")
	if !strings.EqualFold(strings.TrimSpace(kind), "application/x-www-form-urlencoded") {
		return ""
	}
	return v.r.PostFormValue(name)
}

func (v *visit) signIn() {
	q := v.r.URL.Query()
	p := pendingSignIn{ReturnTo: q.Get("return_to"), Org: q.Get("organisation"), StepUp: q.Get("step_up") == "1"}
	if !returnToOK(p.ReturnTo) {
		p.ReturnTo = v.k.o.AfterSignIn
	}
	if p.Org != "" && !organisationRule.MatchString(p.Org) {
		v.refuse("not_a_member", nil)
		return
	}
	v.authorize(v.k.pending(v.r), p)
}

// authorize starts an authorisation request for p, added to the pending ones in l.
func (v *visit) authorize(l pendingList, p pendingSignIn) {
	k := v.k
	rl, err := k.findRealm(v.r.Context())
	if err != nil {
		k.report(v.r, err)
		v.refuse(unavailable, nil)
		return
	}
	now := k.now()
	p.State, p.Verifier, p.Time = random(32), random(48), now
	v.setPending(l.add(p, now))
	v.redirect(withQuery(rl.browserAuthorize, authorizationParameters(k.o.ClientID, k.origin, k.o.Prefix, p)))
}

func withQuery(address string, q url.Values) string {
	if strings.Contains(address, "?") {
		return address + "&" + q.Encode()
	}
	return address + "?" + q.Encode()
}

func (v *visit) callback() {
	k, q := v.k, v.r.URL.Query()
	p, rest := k.pending(v.r).take(q.Get("state"), k.now())
	if p == nil {
		v.refuse("state", nil)
		return
	}
	s, outcome := v.finish(p, q)
	if outcome == again || outcome == againWithStepUp {
		next := pendingSignIn{ReturnTo: p.ReturnTo, Org: p.Org, StepUp: p.StepUp || outcome == againWithStepUp, Attempt: 1}
		if next.Org == "@choose" {
			next.Org = "" // they have chosen; Matura remembers it
		}
		v.authorize(rest, next)
		return
	}
	v.setPending(rest)
	if outcome == "" {
		outcome = v.start(s)
	}
	if outcome != "" {
		v.refuse(outcome, nil)
		return
	}
	v.redirect(p.ReturnTo)
}

// finish reads the realm's answer to the pending sign-in p and gets its tokens.
func (v *visit) finish(p *pendingSignIn, q url.Values) (*record, string) {
	k, ctx := v.k, context.WithoutCancel(v.r.Context())
	rl, err := k.findRealm(ctx)
	if err != nil {
		k.report(v.r, err)
		return nil, unavailable
	}
	if len(q["iss"]) == 0 && rl.issRequired {
		return nil, "state"
	}
	for _, iss := range q["iss"] {
		if iss != k.o.Issuer {
			return nil, "state"
		}
	}
	if q.Get("error") != "" {
		return nil, callbackError(q.Get("error"), q.Get("error_description"), p.Attempt > 0)
	}
	if q.Get("code") == "" {
		return nil, signInFailed
	}
	status, body := k.post(v.r, rl.token, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")},
		"redirect_uri": {k.origin + k.o.Prefix + "/callback"}, "code_verifier": {p.Verifier}})
	if status != http.StatusOK {
		outcome, _ := tokenError(status, body, p.Attempt > 0)
		return nil, outcome
	}
	now := k.now()
	s, who, err := k.readTokens(ctx, rl, body, record{ID: random(16), Start: now, End: now + sessionTime})
	switch {
	case errors.Is(err, matura.ErrKeysUnavailable):
		k.report(v.r, err)
		return nil, unavailable
	case err != nil:
		k.report(v.r, err)
		return nil, signInFailed
	case who.TenantID == "":
		return nil, "no_organisation"
	case p.StepUp && !who.MFA:
		return nil, "step_up_failed"
	}
	return s, ""
}

// start gives the browser the new session s, in place of the one it had.
func (v *visit) start(s *record) string {
	k, half := v.k, ""
	if k.o.Store != nil {
		ctx := context.WithoutCancel(v.r.Context())
		half = random(32)
		s.Half = hashed(half)
		before, err := k.load(ctx, v.r)
		if err == nil {
			err = k.put(ctx, s)
		}
		if err != nil {
			k.report(v.r, err)
			return unavailable
		}
		k.drop(ctx, v.r, before)
	}
	if !v.setSession(s, half) {
		return tooLarge
	}
	return ""
}

// finished answers a form that has done its work: a page goes on to an address, a program gets JSON.
func (v *visit) finished(to string, body any) {
	if v.page {
		v.redirect(to)
		return
	}
	v.json(http.StatusOK, body)
}

func (v *visit) switchTo() {
	if v.crossSite() {
		return
	}
	k, ctx := v.k, v.r.Context()
	org, to := v.field("organisation"), v.field("return_to")
	if !returnToOK(to) {
		to = k.o.AfterSignIn
	}
	if !organisationRule.MatchString(org) {
		v.refuse("not_a_member", nil)
		return
	}
	if strings.HasPrefix(org, "@") {
		at := k.signInURL(url.Values{"organisation": {org}, "return_to": {to}})
		v.finished(at, map[string]string{"redirect": at})
		return
	}
	s, err := k.load(ctx, v.r)
	if err == nil && s == nil {
		v.signedOut(organisation(org), to)
		return
	}
	var next *record
	var p *matura.Principal
	outcome := unavailable
	if err == nil {
		next, p, outcome, err = k.change(ctx, v.r, s, org)
	}
	k.report(v.r, err)
	switch outcome {
	case "":
		if !v.setSession(next, "") {
			k.keep(s.Refresh, nil, signedOut)
			v.clearSession(nil)
			v.refuse(tooLarge, nil)
			return
		}
		v.finished(to, map[string]any{"organisation": map[string]string{"id": p.TenantID, "slug": p.TenantSlug}})
	case stepUpRequired:
		v.toSignIn(outcome, stepUp(org), to)
	case spent:
		if k.o.Store != nil {
			v.clearSession(nil)
		}
		v.toSignIn(signedOut, organisation(org), to)
	case signedOut, sessionExpired:
		v.signedOut(organisation(org), to)
	default:
		v.refuse(outcome, nil)
	}
}

// change moves the session to organisation org. An error is for the log.
func (k *Kit) change(ctx context.Context, r *http.Request, s *record, org string) (*record, *matura.Principal, string, error) {
	rl, err := k.findRealm(ctx)
	if err != nil {
		return nil, nil, unavailable, err
	}
	// without keys the answer could not be read, and the refresh token would be gone
	if _, err := rl.verifier.VerifyClaims(ctx, s.Access); errors.Is(err, matura.ErrKeysUnavailable) {
		return nil, nil, unavailable, err
	}
	unlock, err := k.lock(ctx, s.ID)
	if err != nil {
		return nil, nil, unavailable, fmt.Errorf("maturasignin: the lock of a session: %w", err)
	}
	defer unlock()
	last, outcome, err := k.newest(ctx, r, s)
	if err != nil {
		return nil, nil, unavailable, err
	}
	if outcome != "" {
		return nil, nil, outcome, nil
	}
	next, p, outcome := k.exchange(ctx, r, rl, last, org)
	return next, p, outcome, nil
}

func (v *visit) signOut() {
	if v.crossSite() {
		return
	}
	to := v.k.end(v.r)
	v.clearSession(nil)
	v.finished(to, map[string]string{"redirect": to})
}

// end ends the request's session, here and at the realm, and gives the address to go to.
func (k *Kit) end(r *http.Request) string {
	ctx, to := r.Context(), k.o.AfterSignOut
	s, err := k.load(ctx, r)
	if err == nil && s == nil {
		return to
	}
	rl, noRealm := k.findRealm(ctx)
	k.report(r, noRealm)
	// atRealm is the realm's own sign-out page: it ends the person's session when the backend could not
	atRealm := func() string {
		if rl == nil || k.o.SignOut != SignOutEverywhere {
			return to
		}
		return withQuery(rl.browserLogout, url.Values{"client_id": {k.o.ClientID},
			"post_logout_redirect_uri": {k.origin + k.o.AfterSignOut}})
	}
	if err != nil {
		k.report(r, err)
		return atRealm()
	}
	ctx = context.WithoutCancel(ctx)
	waiting, cancel := context.WithTimeout(ctx, realmTime)
	defer cancel()
	unlock, err := k.lock(waiting, s.ID)
	if err != nil {
		k.report(r, fmt.Errorf("maturasignin: the lock of a session: %w", err))
		k.drop(ctx, r, s)
		return atRealm()
	}
	defer unlock()
	last, outcome, err := k.newest(ctx, r, s)
	if err != nil {
		k.report(r, err)
		k.drop(ctx, r, s)
		return atRealm()
	}
	if outcome == signedOut {
		return to
	}
	k.keep(last.Refresh, nil, signedOut)
	k.drop(ctx, r, last)
	switch {
	case rl == nil:
	case k.o.SignOut == SignOutApp:
		if rl.revoke != "" {
			k.post(r, rl.revoke, url.Values{"token": {last.Refresh}, "token_type_hint": {"refresh_token"}})
		}
	default:
		if status, _ := k.post(r, rl.endSession, url.Values{"refresh_token": {last.Refresh}}); status < 200 || status > 299 {
			return atRealm()
		}
	}
	return to
}

func (v *visit) me() {
	_, p := v.authenticate()
	if p == nil {
		return
	}
	names := v.r.URL.Query()["permission"]
	if len(names) > 20 {
		v.refuse("too_many_permissions", nil)
		return
	}
	out := map[string]any{
		"user":               map[string]string{"id": p.UserID, "email": p.Email, "name": p.Name},
		"organisation":       map[string]string{"id": p.TenantID, "slug": p.TenantSlug},
		"organisation_roles": p.TenantRoles, "roles": p.Roles, "step_up": p.MFA, "portal_url": orNull(v.k.o.PortalURL),
	}
	if p.Claims.PermsRef != "" {
		out["permissions_ref"] = true
	} else {
		out["permissions"] = p.Permissions
	}
	if len(names) > 0 {
		if p.PermsRef != "" {
			v.k.report(v.r, matura.ErrPermissionsNotExpanded)
			v.refuse("permissions_not_expanded", nil)
			return
		}
		allowed := map[string]bool{}
		for _, name := range names {
			allowed[name] = p.Has(name)
		}
		out["allowed"] = allowed
	}
	v.json(http.StatusOK, out)
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (v *visit) organisations() {
	if v.k.matura == nil {
		v.refuse("not_found", nil)
		return
	}
	s, p := v.authenticate()
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(v.r.Context(), realmTime)
	defer cancel()
	mine, err := (&Session{Principal: p, AccessToken: s.Access, kit: v.k}).Organisations(ctx)
	if err != nil {
		v.k.report(v.r, err)
		v.refuse(unavailable, nil)
		return
	}
	list := make([]map[string]any, len(mine))
	for i, o := range mine {
		list[i] = map[string]any{"id": o.ID, "slug": o.Slug, "name": o.Name, "selectable": o.Selectable,
			"reason": orNull(o.Reason), "requires_mfa": o.RequiresMFA, "current": o.Current}
	}
	v.json(http.StatusOK, map[string]any{"organisations": list})
}

func (v *visit) backchannelLogout() {
	k := v.k
	if k.o.Store == nil {
		v.refuse("not_found", nil)
		return
	}
	ctx := context.WithoutCancel(v.r.Context())
	rl, err := k.findRealm(ctx)
	if err == nil {
		var sid string
		if sid, err = rl.verifier.VerifyLogoutToken(ctx, v.field("logout_token")); err == nil {
			err = k.o.Store.DeleteBySID(ctx, sid)
		}
	}
	switch {
	case err == nil:
		v.noStore()
		v.w.WriteHeader(http.StatusOK)
	case errors.Is(err, matura.ErrInvalidToken):
		k.report(v.r, err)
		v.w.Header().Set("Matura-Error", "invalid_token")
		v.json(http.StatusBadRequest, map[string]string{"error": "invalid_token"})
	default:
		k.report(v.r, err)
		v.refuse(unavailable, nil)
	}
}
