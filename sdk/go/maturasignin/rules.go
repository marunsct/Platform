// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The rules of contract §13 that docs/contract/signin-vectors.json holds: no state, no network.

var b64 = base64.RawURLEncoding

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return b64.EncodeToString(b)
}

func hashed(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// compactJSON writes v without spaces and without the escapes JSON does not need.
func compactJSON(v any) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v) // of the kit's own types only
	return strings.TrimSuffix(b.String(), "\n")
}

// --- addresses ---

var returnToRule = regexp.MustCompile(`^/([!-.0-\[\]-~][!-~]*)?$`)

// returnToOK says whether s is a path of this app that may be redirected to.
func returnToOK(s string) bool { return len(s) <= 2000 && returnToRule.MatchString(s) }

var organisationRule = regexp.MustCompile(`^([a-z0-9-]{1,63}|@choose|@last)$`)

func isLocalhost(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "127.0.0.1" ||
		net.ParseIP(host).Equal(net.IPv6loopback)
}

// parseOrigin reads the app's address: an origin and nothing more, https, or http on this computer.
func parseOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("give the app's origin, such as https://notes.example.com or http://localhost:8000")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLocalhost(u.Hostname())) {
		return nil, errors.New("it must be https, or http on localhost")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// canonical is an origin as browsers send it: in small letters, without the scheme's own port.
func canonical(origin string) string {
	origin = strings.ToLower(origin)
	if scheme, _, _ := strings.Cut(origin, ":"); scheme == "https" {
		return strings.TrimSuffix(origin, ":443")
	}
	return strings.TrimSuffix(origin, ":80")
}

// sameSite says whether a request that changes something comes from the app's own pages.
func sameSite(origin string, h http.Header) bool {
	o := h.Get("Origin")
	return o == origin || (o == "" || o == "null") && h.Get("Sec-Fetch-Site") == "same-origin"
}

// wantsPage says whether a refusal of this request is a page; navigation, whether it is also redirected.
func wantsPage(method string, h http.Header) (page, navigation bool) {
	mode := h.Get("Sec-Fetch-Mode")
	html := strings.Contains(strings.ToLower(strings.Join(h.Values("Accept"), ",")), "text/html") &&
		(mode == "" || mode == "navigate")
	return html && (method == http.MethodGet || method == http.MethodPost), html && method == http.MethodGet
}

// backendAddress is where the backend reaches an address found in discovery; browserAddress, where the browser does.
func backendAddress(found, issuer, internal string) string { return moved(found, issuer, internal) }

func browserAddress(found, issuer, internal string) string { return moved(found, internal, issuer) }

func moved(found, from, to string) string {
	if from == "" || to == "" {
		return found
	}
	if rest, ok := strings.CutPrefix(found, from+"/"); ok {
		return to + "/" + rest
	}
	return found
}

func authorizationParameters(clientID, origin, prefix string, p pendingSignIn) url.Values {
	sum := sha256.Sum256([]byte(p.Verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {origin + prefix + "/callback"},
		"scope": {"openid"}, "state": {p.State}, "code_challenge": {b64.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"}}
	if p.Org != "" {
		q.Set("matura_tenant", p.Org)
	}
	if p.StepUp {
		q.Set("acr_values", "2")
	}
	return q
}

// --- cookies ---

const (
	sessionParts = 3
	partLength   = 3800
	readAtMost   = 12000 // characters of session cookies in one request
)

type cookieNames struct {
	session, pending, retry string
	secure                  bool
}

// cookieNamesFor gives __Host- names on https, and names with the port on http, because every app on one localhost
// shares its cookies.
func cookieNamesFor(origin *url.URL) cookieNames {
	if origin.Scheme == "https" {
		return cookieNames{"__Host-matura", "__Host-matura_signin", "__Host-matura_retry", true}
	}
	port := origin.Port()
	if port == "" {
		port = "80"
	}
	return cookieNames{"matura_" + port, "matura_signin_" + port, "matura_retry_" + port, false}
}

// isSession says whether name is the session cookie or one of its parts.
func (n cookieNames) isSession(name string) bool {
	if name == n.session {
		return true
	}
	for i := range sessionParts {
		if name == partName(n.session, i) {
			return true
		}
	}
	return false
}

func partName(name string, i int) string { return name + "." + strconv.Itoa(i) }

// readable says whether a request's session cookies are few enough characters to be read.
func readable(names cookieNames, cookies map[string]string) bool {
	n := 0
	for name, v := range cookies {
		if names.isSession(name) {
			n += len(v)
		}
	}
	return n <= readAtMost
}

// joinSession puts the session's value together from a request's cookies; "" when there is none.
func joinSession(name string, cookies map[string]string) string {
	if v, ok := cookies[name]; ok {
		return v
	}
	var b strings.Builder
	for i := range sessionParts {
		v, ok := cookies[partName(name, i)]
		if !ok {
			break
		}
		b.WriteString(v)
	}
	return b.String()
}

// splitSession cuts a value into the cookies that carry it; nil when it is too long for them.
func splitSession(name, value string) map[string]string {
	if len(value) <= partLength {
		return map[string]string{name: value}
	}
	if len(value) > partLength*sessionParts {
		return nil
	}
	out := map[string]string{}
	for i := 0; len(value) > 0; i++ {
		n := min(partLength, len(value))
		out[partName(name, i)], value = value[:n], value[n:]
	}
	return out
}

// --- sealing ---

// sealKey is a key derived from a session secret, with the id its values carry.
type sealKey struct {
	key []byte
	id  string
}

// parseSecrets reads MATURA_SESSION_SECRET: base64 or base64url, several separated by commas. Its errors do not show it.
func parseSecrets(setting string) ([][]byte, error) {
	var out [][]byte
	for s := range strings.SplitSeq(setting, ",") {
		s = strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(strings.TrimSpace(s), "="))
		raw, err := base64.RawStdEncoding.DecodeString(s)
		if err != nil {
			return nil, errors.New("it is not base64")
		}
		out = append(out, raw)
	}
	return out, checkSecrets(out)
}

func checkSecrets(secrets [][]byte) error {
	if len(secrets) == 0 {
		return errors.New("it is missing")
	}
	for _, s := range secrets {
		if len(s) < 32 {
			return errors.New("each secret needs 32 bytes or more: make one with openssl rand -base64 32")
		}
	}
	return nil
}

// deriveKeys gives the keys of sessions and of pending sign-ins, one of each for a secret.
func deriveKeys(secrets [][]byte) (sessions, pending []sealKey, err error) {
	for _, raw := range secrets {
		for info, to := range map[string]*[]sealKey{"matura-session-v1": &sessions, "matura-signin-v1": &pending} {
			key, err := hkdf.Key(sha256.New, raw, nil, info, 32)
			if err != nil {
				return nil, nil, err
			}
			sum := sha256.Sum256(key)
			*to = append(*to, sealKey{key: key, id: hex.EncodeToString(sum[:4])})
		}
	}
	return sessions, pending, nil
}

func (k sealKey) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (k sealKey) seal(associated, text string) (string, error) {
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	return k.sealWith(nonce, associated, text)
}

func (k sealKey) sealWith(nonce []byte, associated, text string) (string, error) {
	gcm, err := k.aead()
	if err != nil {
		return "", err
	}
	return "v1." + k.id + "." + b64.EncodeToString(gcm.Seal(slices.Clone(nonce), nonce, []byte(text), []byte(associated))), nil
}

// sealedLength is the length of a sealed value of n bytes.
func sealedLength(n int) int { return len("v1.00000000.") + b64.EncodedLen(12+n+16) }

var errSealed = errors.New("the value does not open")

// openSealed opens a value with the key it names; used is that key.
func openSealed(keys []sealKey, associated, value string) (text string, used sealKey, err error) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return "", used, errSealed
	}
	raw, err := b64.DecodeString(parts[2])
	if err != nil || len(raw) < 12+16 {
		return "", used, errSealed
	}
	for _, k := range keys {
		if k.id != parts[1] {
			continue
		}
		gcm, err := k.aead()
		if err != nil {
			return "", used, err
		}
		if plain, err := gcm.Open(nil, raw[:12], raw[12:], []byte(associated)); err == nil {
			return string(plain), k, nil
		}
	}
	return "", used, errSealed
}

// --- pending sign-ins ---

const (
	pendingAge = 600 // seconds
	pendingMax = 3
)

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

func (l pendingList) fresh(now int64) pendingList {
	return pendingList{1, slices.DeleteFunc(slices.Clone(l.P), func(p pendingSignIn) bool { return now-p.Time > pendingAge })}
}

func (l pendingList) add(p pendingSignIn, now int64) pendingList {
	l = l.fresh(now)
	l.P = append(l.P, p)
	l.P = l.P[max(0, len(l.P)-pendingMax):]
	for len(l.P) > 1 && sealedLength(len(compactJSON(l))) > partLength {
		l.P = l.P[1:]
	}
	return l
}

// take gives the pending sign-in of state, and the list without it.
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

// --- outcomes ---

// The outcomes that are not codes of the error page.
const (
	signedOut       = "signed_out"
	spent           = "spent"
	sessionExpired  = "session_expired"
	stepUpRequired  = "step_up_required"
	again           = "again"
	againWithStepUp = "again_with_step_up"
	unavailable     = "unavailable"
	signInFailed    = "sign_in_failed"
	tooLarge        = "session_too_large"
)

var tenantRefusals = []string{"not_a_member", "app_not_enabled", "tenant_suspended", "tenant_pending_deletion"}

// callbackError is the outcome of an error at the callback, or of a code exchange's access_denied; second says that the
// request was already the second of its sign-in.
func callbackError(code, description string, second bool) string {
	switch code {
	case "access_denied":
		switch {
		case slices.Contains(tenantRefusals, description):
			return description
		case description == "mfa_required" && second:
			return "step_up_failed"
		case description == "mfa_required":
			return againWithStepUp
		case description == sessionExpired && !second:
			return again
		}
		return "access_denied"
	case "temporarily_unavailable", "server_error":
		return unavailable
	}
	return signInFailed
}

// tokenError is what a refused token request (status 0: no answer) means at a code exchange and at a refresh.
func tokenError(status int, body []byte, second bool) (exchange, refresh string) {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	switch {
	case status == 0 || status == http.StatusTooManyRequests || status >= 500 || e.Error == "temporarily_unavailable":
		return unavailable, unavailable
	case e.Error == "access_denied":
		switch e.Description {
		case "mfa_required":
			refresh = stepUpRequired
		case sessionExpired:
			refresh = sessionExpired
		default:
			refresh = callbackError(e.Error, e.Description, true)
		}
		return callbackError(e.Error, e.Description, second), refresh
	case e.Error == "invalid_grant":
		return signInFailed, spent
	}
	return signInFailed, unavailable // the app's own settings, such as a wrong secret: nobody is signed out for it
}

type errorText struct {
	status int
	text   string
}

// errorTexts are the codes that have a page.
var errorTexts = map[string]errorText{
	"state":                   {400, "This sign-in was started somewhere else or took too long. Start again."},
	"not_a_member":            {403, "You are not a member of this organisation."},
	"app_not_enabled":         {403, "This organisation does not use this app."},
	"tenant_suspended":        {403, "This organisation is suspended."},
	"tenant_pending_deletion": {403, "This organisation is being deleted."},
	"no_organisation":         {403, "You do not belong to an organisation yet."},
	"access_denied":           {403, "Sign-in was refused."},
	"step_up_failed":          {403, "This needs your second factor, and the sign-in did not include it."},
	"forbidden":               {403, "You do not have the permission this needs. Ask an administrator of your organisation."},
	signInFailed:              {500, "Sign-in did not work. Try again."},
	tooLarge:                  {500, "This sign-in is too large for a cookie. Give the sign-in kit a session store."},
	unavailable:               {503, "Sign-in is not available right now. Try again in a moment."},
}

// jsonStatus are the codes that are only ever answered as JSON.
var jsonStatus = map[string]int{
	signedOut: 401, stepUpRequired: 401, "invalid_token": 401, "cross_site": 403, "too_many_permissions": 400,
	"permissions_not_expanded": 500, "not_found": 404, "method_not_allowed": 405, "invalid_logout_token": 400,
	"logout_failed": 400,
}
