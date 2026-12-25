// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrInvalidToken: the token is missing, malformed, expired, for another audience, signed by an unknown key or not
// an access token (answer 401). Errors from Verify wrap it.
var ErrInvalidToken = errors.New("invalid token")

// ErrKeysUnavailable: no signing key has been loaded because the JWKS endpoint failed or has not answered, so no
// token can be judged (answer 503 and let the caller retry: it is not signed out). It does not wrap ErrInvalidToken.
var ErrKeysUnavailable = errors.New("matura: the token signing keys are unavailable")

// ErrPermissionsUnavailable: the token is valid, but the permissions its perms_ref stands for could not be read
// (VerifierOptions.RolePermissions failed): answer 503 and let the caller retry. It does not wrap ErrInvalidToken.
var ErrPermissionsUnavailable = errors.New("matura: the permissions of the caller's roles are unavailable")

// ErrForbidden: the caller lacks a permission, role or tenant (answer 403).
var ErrForbidden = errors.New("forbidden")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidToken, fmt.Sprintf(format, a...))
}

// Algorithms Matura tokens may use. "none" and HMAC (HS*) are always refused.
var Algorithms = []string{"RS256", "RS384", "RS512", "PS256", "ES256", "ES384"}

var algHash = map[string]crypto.Hash{
	"RS256": crypto.SHA256, "RS384": crypto.SHA384, "RS512": crypto.SHA512, "PS256": crypto.SHA256,
	"ES256": crypto.SHA256, "ES384": crypto.SHA384,
}

// VerifierOptions configure a Verifier. Issuer and Audience are required.
type VerifierOptions struct {
	Issuer   string // https://<matura-host>/realms/matura; a trailing slash is ignored
	Audience string // the app's client id
	JWKSURL  string // default Issuer + "/protocol/openid-connect/certs"
	// JWKS is a static key set (no network), for tests with maturatest.FakeIssuer or pinned keys.
	JWKS       *JWKS
	Leeway     time.Duration // clock skew allowed on exp, nbf and iat (default 30s)
	CacheTTL   time.Duration // how long fetched keys are reused (default 5m)
	RefetchMin time.Duration // minimum time between fetch attempts after an unknown kid or a failure (default 10s)
	// UnknownKeyWait is how long a token with an unknown kid waits for the fetch in flight before it is refused,
	// when other keys are already held (default 2s). With no keys yet, callers wait for the fetch itself.
	UnknownKeyWait time.Duration
	// Now is the clock, for tests. Fetches run beside the callers, so it must be safe for concurrent use.
	Now        func() time.Time
	HTTPClient *http.Client // default: a client with a 10s timeout; a fetch never takes longer than 10s
	// Revocations, when set, are checked after the signature and claims: a revoked token fails like an invalid one,
	// and so does a token without iat, which no revocation could be compared with.
	Revocations *Revocations
	// RolePermissions gives the permissions of a token that carries perms_ref instead of perms (over 40), so that
	// Verify returns a principal with them (maturapg.RolePermissions reads them from matura_app_role). Without it such
	// a principal has no permissions, and RequirePermission answers 500.
	RolePermissions RolePermissions
}

// RolePermissions returns the permissions of an app's roles, all of them together, in any order.
type RolePermissions func(ctx context.Context, roles []string) ([]string, error)

// Verifier verifies Matura access tokens: signature (JWKS, cached), issuer, audience (the app's client id), expiry,
// and that it is an access token: ID, refresh and logout tokens are refused (contract §2.1).
//
// Keys come from the realm's JWKS endpoint, cached for CacheTTL; a token with an unknown kid triggers one refetch (at
// most every RefetchMin), so key rotation works without a restart. A token signed with a key already held never waits
// for a fetch: an expired cache is refreshed beside it, and while the endpoint is down or hangs the known keys keep
// working. It is safe for concurrent use.
type Verifier struct {
	issuer, audience, jwksURL string
	leeway, cacheTTL, refetch time.Duration
	unknownWait               time.Duration
	now                       func() time.Time
	client                    *http.Client
	static                    bool
	revocations               *Revocations
	rolePermissions           RolePermissions

	mu        sync.Mutex // guards the fields below
	keys      []JWK
	fetchedAt time.Time     // last successful fetch
	triedAt   time.Time     // last finished attempt
	fetchErr  error         // why the last attempt failed; nil after a success
	inflight  chan struct{} // closed when the fetch in flight ends; nil: none (one fetch at a time)
}

// NewVerifier returns a verifier for the issuer and audience.
func NewVerifier(o VerifierOptions) (*Verifier, error) {
	if o.Issuer == "" || o.Audience == "" {
		return nil, errors.New("matura: a verifier needs Issuer and Audience")
	}
	v := &Verifier{
		issuer: strings.TrimRight(o.Issuer, "/"), audience: o.Audience, jwksURL: o.JWKSURL,
		leeway: o.Leeway, cacheTTL: o.CacheTTL, refetch: o.RefetchMin, now: o.Now, client: o.HTTPClient,
		revocations: o.Revocations, unknownWait: o.UnknownKeyWait, rolePermissions: o.RolePermissions,
	}
	if v.jwksURL == "" {
		v.jwksURL = v.issuer + "/protocol/openid-connect/certs"
	}
	if v.leeway == 0 {
		v.leeway = 30 * time.Second
	}
	if v.cacheTTL == 0 {
		v.cacheTTL = 5 * time.Minute
	}
	if v.refetch == 0 {
		v.refetch = 10 * time.Second
	}
	if v.unknownWait == 0 {
		v.unknownWait = 2 * time.Second
	}
	if v.now == nil {
		v.now = time.Now
	}
	if v.client == nil {
		v.client = &http.Client{Timeout: 10 * time.Second}
	}
	if o.JWKS != nil {
		v.static, v.keys = true, slices.Clone(o.JWKS.Keys)
	}
	return v, nil
}

// Issuer is the issuer tokens must name.
func (v *Verifier) Issuer() string { return v.issuer }

// Audience is the app's client id tokens must be for.
func (v *Verifier) Audience() string { return v.audience }

func b64JSON(part string) (map[string]any, error) {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return nil, invalid("malformed token")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, invalid("malformed token")
	}
	return m, nil
}

// Verify checks a token and returns its principal. Errors wrap ErrInvalidToken, ErrKeysUnavailable when no signing key
// could be loaded, or ErrPermissionsUnavailable when RolePermissions failed.
func (v *Verifier) Verify(ctx context.Context, token string) (*Principal, error) {
	c, err := v.VerifyClaims(ctx, token)
	if err != nil {
		return nil, err
	}
	p := PrincipalFromClaims(c)
	if p.PermsRef == "" || v.rolePermissions == nil {
		return p, nil
	}
	perms, err := v.rolePermissions(ctx, p.Roles)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPermissionsUnavailable, err)
	}
	return p.withPermissions(perms), nil
}

// VerifyClaims checks a token, also against Revocations, and returns its claims. Errors wrap ErrInvalidToken, or
// ErrKeysUnavailable when no signing key could be loaded.
func (v *Verifier) VerifyClaims(ctx context.Context, token string) (*Claims, error) {
	header, claims, err := v.signed(ctx, token)
	if err != nil {
		return nil, err
	}
	if err := v.checkClaims(claims); err != nil {
		return nil, err
	}
	if err := checkAccessToken(header, claims); err != nil {
		return nil, err
	}
	c := claimsFrom(claims)
	if v.revocations != nil {
		if claims["iat"] == nil {
			return nil, invalid("the token has no %q claim", "iat")
		}
		if v.revocations.Revoked(c) {
			return nil, invalid("token revoked")
		}
	}
	return c, nil
}

// signed checks a token's form and signature only, and returns its header and claims.
func (v *Verifier) signed(ctx context.Context, token string) (header, claims map[string]any, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[2] == "" {
		return nil, nil, invalid("malformed token")
	}
	if header, err = b64JSON(parts[0]); err != nil {
		return nil, nil, err
	}
	alg, _ := header["alg"].(string)
	if !slices.Contains(Algorithms, alg) {
		return nil, nil, invalid("the algorithm %v is not allowed", header["alg"])
	}
	kid, _ := header["kid"].(string)
	if claims, err = b64JSON(parts[1]); err != nil {
		return nil, nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, nil, invalid("malformed token")
	}
	key, err := v.key(ctx, kid, alg)
	if err != nil {
		return nil, nil, err
	}
	if !signatureOK(alg, key, []byte(parts[0]+"."+parts[1]), sig) {
		return nil, nil, invalid("signature verification failed")
	}
	return header, claims, nil
}

func signatureOK(alg string, key crypto.PublicKey, data, sig []byte) bool {
	h := algHash[alg].New()
	h.Write(data)
	sum := h.Sum(nil)
	switch k := key.(type) {
	case *rsa.PublicKey:
		if strings.HasPrefix(alg, "PS") {
			return rsa.VerifyPSS(k, algHash[alg], sum, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) == nil
		}
		return rsa.VerifyPKCS1v15(k, algHash[alg], sum, sig) == nil
	case *ecdsa.PublicKey:
		size := (k.Curve.Params().BitSize + 7) / 8
		if len(sig) != 2*size {
			return false
		}
		r, s := new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:])
		return ecdsa.Verify(k, sum, r, s)
	}
	return false
}

func (v *Verifier) checkClaims(c map[string]any) error {
	for _, name := range []string{"exp", "iss", "sub", "aud"} {
		if c[name] == nil {
			return invalid("the token has no %q claim", name)
		}
	}
	if err := v.checkTimesAndParties(c); err != nil {
		return err
	}
	if sub, ok := c["sub"].(string); !ok || sub == "" {
		return invalid("sub must be a string")
	}
	return nil
}

// checkTimesAndParties checks the times a token has, its issuer and its audience.
func (v *Verifier) checkTimesAndParties(c map[string]any) error {
	now := float64(v.now().UnixNano()) / 1e9
	leeway := v.leeway.Seconds()
	if exp, present := c["exp"]; present {
		n, ok := exp.(float64)
		if !ok {
			return invalid("exp must be a number")
		}
		if n <= now-leeway {
			return invalid("token expired")
		}
	}
	if nbf, present := c["nbf"]; present {
		n, ok := nbf.(float64)
		if !ok {
			return invalid("nbf must be a number")
		}
		if n > now+leeway {
			return invalid("the token is not yet valid (nbf)")
		}
	}
	if iat, present := c["iat"]; present {
		n, ok := iat.(float64)
		if !ok {
			return invalid("iat must be a number")
		}
		if n > now+leeway {
			return invalid("the token is issued in the future (iat)")
		}
	}
	if c["iss"] != v.issuer {
		return invalid("invalid issuer")
	}
	var auds []any
	switch a := c["aud"].(type) {
	case string:
		auds = []any{a}
	case []any:
		auds = a
	}
	found := false
	for _, a := range auds {
		s, ok := a.(string)
		if !ok {
			return invalid("audience doesn't match")
		}
		found = found || s == v.audience
	}
	if !found {
		return invalid("audience doesn't match")
	}
	return nil
}

// checkAccessToken refuses the other tokens an issuer signs with the same keys (contract §2.1): an ID token names the
// app as its audience too. Keycloak sets the typ claim ("Bearer", "ID", "Refresh", "Logout"); without it, a claim
// only ID or logout tokens carry gives them away.
func checkAccessToken(header, c map[string]any) error {
	if h, present := header["typ"]; present {
		s, _ := h.(string)
		switch strings.ToLower(s) {
		case "jwt", "at+jwt", "application/at+jwt":
		default:
			return invalid("not an access token (header typ %v)", h)
		}
	}
	if typ, present := c["typ"]; present {
		if typ != "Bearer" {
			return invalid("not an access token (typ %v)", typ)
		}
		return nil
	}
	for _, name := range []string{"nonce", "at_hash", "c_hash", "events"} {
		if _, present := c[name]; present {
			return invalid("not an access token (it has the %q claim)", name)
		}
	}
	return nil
}

func (v *Verifier) find(kid, alg string) *JWK {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.findLocked(kid, alg)
}

func (v *Verifier) findLocked(kid, alg string) *JWK {
	for i := range v.keys {
		k := &v.keys[i]
		if (kid == "" || k.Kid == kid) && k.fits(alg) {
			cp := *k
			return &cp
		}
	}
	return nil
}

// fetchTimeout bounds one fetch of the keys, whatever the HTTP client allows.
const fetchTimeout = 10 * time.Second

// mayFetch says whether the last attempt, successful or not, is long enough ago to ask again. v.mu is held.
func (v *Verifier) mayFetch() bool {
	return v.triedAt.IsZero() || v.now().Sub(v.triedAt) >= v.refetch
}

// startFetch returns a channel closed when the fetch in flight ends, starting one when none is and one may be made;
// nil when there is neither. The fetch has a context of its own: a caller that gives up cannot fail it for the others.
// v.mu is held.
func (v *Verifier) startFetch(ctx context.Context) <-chan struct{} {
	if v.inflight != nil {
		return v.inflight
	}
	if !v.mayFetch() {
		return nil
	}
	done := make(chan struct{})
	v.inflight = done
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
	go func() {
		defer cancel()
		keys, err := v.fetch(ctx)
		v.mu.Lock()
		defer v.mu.Unlock()
		v.triedAt, v.fetchErr = v.now(), err
		if err == nil { // else the keys already known stay
			v.keys, v.fetchedAt = keys, v.triedAt
		}
		v.inflight = nil
		close(done)
	}()
	return done
}

// signingKey returns the key for kid, fetching the keys when that is due.
func (v *Verifier) signingKey(ctx context.Context, kid, alg string) (*JWK, error) {
	if v.static {
		return v.find(kid, alg), nil
	}
	v.mu.Lock()
	jwk := v.findLocked(kid, alg)
	if jwk != nil {
		if v.fetchedAt.IsZero() || v.now().Sub(v.fetchedAt) > v.cacheTTL {
			v.startFetch(ctx) // nobody holding a known key waits for it
		}
		v.mu.Unlock()
		return jwk, nil
	}
	// an unknown kid usually means the realm rotated its keys: refetch once, but not more than every few seconds
	done := v.startFetch(ctx)
	held := len(v.keys) > 0
	v.mu.Unlock()
	if done != nil {
		var giveUp <-chan time.Time
		if held { // with no keys there is nothing to serve meanwhile: wait for the fetch itself
			t := time.NewTimer(v.unknownWait)
			defer t.Stop()
			giveUp = t.C
		}
		select {
		case <-done:
		case <-giveUp:
		case <-ctx.Done():
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if jwk = v.findLocked(kid, alg); jwk == nil && len(v.keys) == 0 {
		switch {
		case v.fetchErr != nil:
			return nil, fmt.Errorf("%w: cannot find the token's signing key: %v", ErrKeysUnavailable, v.fetchErr)
		case v.fetchedAt.IsZero(): // the caller gave up before the first fetch ended
			return nil, fmt.Errorf("%w: they are still being fetched", ErrKeysUnavailable)
		}
	}
	return jwk, nil
}

func (v *Verifier) key(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	jwk, err := v.signingKey(ctx, kid, alg)
	if err != nil {
		return nil, err
	}
	if jwk == nil {
		return nil, invalid("token signed with an unknown key")
	}
	pub, err := jwk.PublicKey()
	if err != nil {
		return nil, invalid("token signed with an unusable key: %v", err)
	}
	return pub, nil
}

func (v *Verifier) fetch(ctx context.Context) ([]JWK, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, v.jwksURL)
	}
	var set struct {
		Keys json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(bytes.TrimSpace(set.Keys), []byte("[")) {
		return nil, errors.New("the JWKS has no keys")
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(set.Keys, &raw); err != nil {
		return nil, err
	}
	keys := make([]JWK, 0, len(raw))
	for _, r := range raw {
		var k JWK
		if json.Unmarshal(r, &k) == nil {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

// Bearer returns the token of an "Authorization: Bearer …" header value. Errors wrap ErrInvalidToken.
func Bearer(authorization string) (string, error) {
	if authorization == "" {
		return "", invalid("sign in: send Authorization: Bearer <token>")
	}
	scheme, token, _ := strings.Cut(authorization, " ")
	token = strings.TrimSpace(token)
	if !strings.EqualFold(scheme, "bearer") || token == "" {
		return "", invalid("expected Authorization: Bearer <token>")
	}
	return token, nil
}
