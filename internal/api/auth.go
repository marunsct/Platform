// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Principal is the verified caller (technical specification §4).
type Principal struct {
	UserID        uuid.UUID
	Email         string
	EmailVerified bool
	Name          string
	Locale        string
	Operator      bool
	AppID         uuid.UUID // set for app backends; UserID is then empty
	// OperatorTokenID is the operator API token the request came with; UserID is then empty. Such a caller reaches
	// only the routes its OperatorScopes name (operatortokens.go), and is never a person.
	OperatorTokenID   uuid.UUID
	OperatorTokenName string
	OperatorScopes    []string
	SessionID         string    // Keycloak SSO session (the token's sid), when known
	Kind              string    // of UserID: human (also when the token has no kind claim), service or agent
	Actor             *Actor    // set when an agent acts for UserID (the token's act claim, RFC 8693)
	IssuedAt          time.Time // the token's iat, for revocations (§21); zero when unknown
	// AuthTime is when the person last signed in, the token's auth_time: what asks for a recent sign-in (unlinking a
	// sign-in method, docs/review/2026-11-30-portals-roles-linking.md §3.3) reads it. Zero when the token has none.
	AuthTime    time.Time
	TokenTenant uuid.UUID // the token's tid, when it has one
	// ServiceAccount says the token is not a person's sign-in: a client's service account, or a token that does not
	// show it is a person's. Only operator access asks.
	ServiceAccount bool
	// NamedServiceAccount says Keycloak names the account as a client's service account, so that no person can have
	// given a second factor for it.
	NamedServiceAccount bool
	// SecondFactor says the sign-in behind the token had a second factor (its acr is 2 or more, §16.2).
	SecondFactor bool
	// refused says why an account holding the operator role was not given operator access, for the requests that
	// needed it; nil otherwise.
	refused *apiProblem
}

// isPerson says the caller is a person acting themselves: not an agent or service account, not an agent acting for
// someone, and not an operator token.
func (p Principal) isPerson() bool {
	return p.Actor == nil && kindOf(p.Kind) == "human" && p.OperatorTokenID == uuid.Nil
}

// Actor is the agent a delegated token names in its act claim.
type Actor struct {
	ID       uuid.UUID
	Kind     string
	ClientID string
}

// actorOf reads an act claim; a malformed one is an error so a delegated token is never taken for the person's own.
func actorOf(act *actClaim) (*Actor, error) {
	if act == nil {
		return nil, nil
	}
	id, err := uuid.Parse(act.Sub)
	if err != nil {
		return nil, errors.New("token act.sub is not an agent id")
	}
	kind := act.Kind
	if kind != "service" {
		kind = "agent"
	}
	return &Actor{ID: id, Kind: kind, ClientID: act.ClientID}, nil
}

func kindOf(k string) string {
	if k == "service" || k == "agent" {
		return k
	}
	return "human"
}

// Authenticator turns a request into a Principal or an error that becomes 401.
type Authenticator interface {
	Authenticate(r *http.Request) (Principal, error)
}

var errNoCredentials = errors.New("sign in first: send Authorization: Bearer <access token>")

// DevAuthenticator trusts X-Matura-Dev-* headers. config.Validate only allows it with MATURA_ENV=development.
type DevAuthenticator struct{}

func (DevAuthenticator) Authenticate(r *http.Request) (Principal, error) {
	raw := r.Header.Get("X-Matura-Dev-User")
	if raw == "" {
		return Principal{}, errNoCredentials
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return Principal{}, errors.New("X-Matura-Dev-User must be a UUID")
	}
	var act *actClaim
	if a := r.Header.Get("X-Matura-Dev-Act"); a != "" { // an agent acting for the user: its id
		act = &actClaim{Sub: a, Kind: "agent"}
	}
	actor, err := actorOf(act)
	if err != nil {
		return Principal{}, err
	}
	// a development token is made as the request arrives, by this process's clock: it counts as issued past the skew
	// allowed for Keycloak's (store.RevocationSkew), so that signing in again after a revocation works at once
	now := time.Now()
	issued := now.Add(store.RevocationSkew + time.Second)
	signedIn := now
	if v := r.Header.Get("X-Matura-Dev-Issued-At"); v != "" { // unix seconds, to test revocations
		sec, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Principal{}, errors.New("X-Matura-Dev-Issued-At must be unix seconds")
		}
		issued = time.Unix(sec, 0)
		signedIn = issued
	}
	// development sign-in has just happened unless the request says when it did
	if v := r.Header.Get("X-Matura-Dev-Auth-Time"); v != "" { // unix seconds, to test what wants a recent sign-in
		sec, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Principal{}, errors.New("X-Matura-Dev-Auth-Time must be unix seconds")
		}
		signedIn = time.Unix(sec, 0)
	}
	var tenant uuid.UUID
	if v := r.Header.Get("X-Matura-Dev-Tenant"); v != "" {
		if tenant, err = uuid.Parse(v); err != nil {
			return Principal{}, errors.New("X-Matura-Dev-Tenant must be a UUID")
		}
	}
	return Principal{
		IssuedAt:    issued,
		AuthTime:    signedIn,
		TokenTenant: tenant,
		// development sign-in has a second factor unless the request says it has none
		SecondFactor:        r.Header.Get("X-Matura-Dev-Second-Factor") != "false",
		ServiceAccount:      r.Header.Get("X-Matura-Dev-Service-Account") == "true",
		NamedServiceAccount: r.Header.Get("X-Matura-Dev-Service-Account") == "true",
		Actor:               actor,
		UserID:              id,
		Email:               r.Header.Get("X-Matura-Dev-Email"),
		EmailVerified:       r.Header.Get("X-Matura-Dev-Email-Verified") != "false",
		Name:                devName(r.Header.Get("X-Matura-Dev-Name")),
		Operator:            r.Header.Get("X-Matura-Dev-Operator") == "true",
		SessionID:           r.Header.Get("X-Matura-Dev-Session"),
		Kind:                kindOf(r.Header.Get("X-Matura-Dev-Kind")),
	}, nil
}

// devName reads a name that the portal percent-encoded, because a header carries no letters beyond Latin ones; a name
// sent as it is stays as it is.
func devName(sent string) string {
	if name, err := url.PathUnescape(sent); err == nil {
		return name
	}
	return sent
}

// JWTAuthenticator verifies Keycloak access tokens: signature from the realm's JWKS, issuer, audience, expiry, and
// that the token is an access token.
type JWTAuthenticator struct {
	Keyfunc      jwt.Keyfunc
	Issuer       string
	Audience     string
	OperatorRole string
	// MaxLifetime is the longest a token may live, exp minus iat (MATURA_MAX_TOKEN_LIFETIME); zero: the default,
	// store.DefaultMaxTokenLifetime. Revocations are only kept long enough for tokens within it (§21).
	MaxLifetime time.Duration
	// Lifetimes, when set, records what was seen, for the readiness control install-token-lifetime.
	Lifetimes *TokenLifetimes
}

// TokenLifetimes is what this process has seen of the lifetimes of verified tokens.
type TokenLifetimes struct {
	mu      sync.Mutex
	longest time.Duration
	refused int64
}

func (t *TokenLifetimes) saw(lifetime time.Duration, refused bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.longest = max(t.longest, lifetime)
	if refused {
		t.refused++
	}
}

// Seen is the longest lifetime of a verified token and how many were refused for living too long.
func (t *TokenLifetimes) Seen() (longest time.Duration, refused int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.longest, t.refused
}

// checkLifetime refuses a token that lives longer than the installation accepts: a revocation is forgotten some
// minutes after that, and the token would work again. A token without iat is refused too: no revocation could cover
// it.
func (a JWTAuthenticator) checkLifetime(c claims) error {
	limit := a.MaxLifetime
	if limit <= 0 {
		limit = store.DefaultMaxTokenLifetime
	}
	if c.IssuedAt == nil || c.ExpiresAt == nil {
		return errors.New("invalid access token: it does not say when it was issued (iat)")
	}
	lifetime := c.ExpiresAt.Sub(c.IssuedAt.Time)
	a.Lifetimes.saw(lifetime, lifetime > limit)
	if lifetime > limit {
		return fmt.Errorf("the access token lives %s, longer than the %s this installation accepts "+
			"(MATURA_MAX_TOKEN_LIFETIME): shorten the access token lifespan of the realm or of the client", lifetime, limit)
	}
	return nil
}

type actClaim struct {
	Sub      string `json:"sub"`
	Kind     string `json:"kind"`
	ClientID string `json:"client_id"`
}

type claims struct {
	jwt.RegisteredClaims
	PreferredUsername string           `json:"preferred_username"`
	ACR               any              `json:"acr"`
	AuthTime          *jwt.NumericDate `json:"auth_time"`
	Email             string           `json:"email"`
	EmailVerified     bool             `json:"email_verified"`
	Name              string           `json:"name"`
	Locale            string           `json:"locale"`
	SessionID         string           `json:"sid"`
	Kind              string           `json:"kind"`
	TenantID          string           `json:"tid"`
	AuthorizedParty   string           `json:"azp"`
	Act               *actClaim        `json:"act"`
	RealmAccess       struct {
		Roles []string `json:"roles"`
	} `json:"realm_access"`
}

func (a JWTAuthenticator) Authenticate(r *http.Request) (Principal, error) {
	p, _, err := a.authenticate(r, jwt.WithAudience(a.Audience))
	return p, err
}

// appTokenAuthenticator is an Authenticator that can also verify the tokens apps receive for their users.
type appTokenAuthenticator interface {
	AuthenticateAppToken(r *http.Request) (Principal, tokenClients, error)
}

// tokenClients are the clients a token names: those it is for (aud) and the one it was issued to (azp).
type tokenClients struct {
	audience []string
	azp      string
}

// AuthenticateAppToken verifies the bearer token as Authenticate does in everything but the audience, which the
// caller must check: it says which app the token is for. Only appTokenRoute uses it.
func (a JWTAuthenticator) AuthenticateAppToken(r *http.Request) (Principal, tokenClients, error) {
	p, c, err := a.authenticate(r)
	if err != nil {
		return p, tokenClients{}, err
	}
	p.Operator = false // an app is never the installation's operator, whatever its user is
	return p, tokenClients{audience: c.Audience, azp: c.AuthorizedParty}, nil
}

func (a JWTAuthenticator) authenticate(r *http.Request, audience ...jwt.ParserOption) (Principal, claims, error) {
	h := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || token == "" {
		return Principal{}, claims{}, errNoCredentials
	}
	var c claims
	parsed, err := jwt.ParseWithClaims(token, &c, a.Keyfunc, append(audience,
		jwt.WithIssuer(a.Issuer), jwt.WithExpirationRequired(),
		jwt.WithValidMethods([]string{"RS256", "RS384", "RS512", "ES256", "ES384", "PS256"}),
		jwt.WithLeeway(30*time.Second))...)
	if err != nil {
		return Principal{}, claims{}, errors.New("invalid access token")
	}
	if !isAccessToken(parsed.Header, token) {
		return Principal{}, claims{}, errors.New("not an access token: send the access token, not an ID or refresh token")
	}
	if err := a.checkLifetime(c); err != nil {
		return Principal{}, claims{}, err
	}
	id, err := uuid.Parse(c.Subject)
	if err != nil {
		return Principal{}, claims{}, errors.New("token subject is not a user id")
	}
	actor, err := actorOf(c.Act)
	if err != nil {
		return Principal{}, claims{}, err
	}
	var issued, signedIn time.Time
	if c.IssuedAt != nil {
		issued = c.IssuedAt.Time
	}
	if c.AuthTime != nil {
		signedIn = c.AuthTime.Time
	}
	tenant, _ := uuid.Parse(c.TenantID)
	return Principal{
		IssuedAt:       issued,
		AuthTime:       signedIn,
		TokenTenant:    tenant,
		Kind:           kindOf(c.Kind),
		Actor:          actor,
		UserID:         id,
		Email:          c.Email,
		EmailVerified:  c.EmailVerified,
		Name:           c.Name,
		Locale:         c.Locale,
		Operator:       a.OperatorRole != "" && slices.Contains(c.RealmAccess.Roles, a.OperatorRole),
		SessionID:      c.SessionID,
		ServiceAccount: serviceAccount(c),
		NamedServiceAccount: c.Email == "" &&
			strings.HasPrefix(strings.ToLower(c.PreferredUsername), serviceAccountPrefix),
		SecondFactor: secondFactor(c.ACR),
	}, c, nil
}

// secondFactorLevel is the level of authentication Matura's flows give a sign-in that had a second factor.
const secondFactorLevel = 2

// secondFactor says whether an acr claim shows a second factor: a number of at least 2. Keycloak sets it from the
// level the sign-in reached ("0" or "1" without one); a name the realm maps a level to says nothing here.
func secondFactor(acr any) bool {
	s, _ := acr.(string)
	n, err := strconv.Atoi(s)
	return err == nil && n >= secondFactorLevel
}

// serviceAccountPrefix starts the username Keycloak gives a client's service account.
const serviceAccountPrefix = "service-account-"

// serviceAccount says whether the claims fail to show a person's own sign-in. Both signs are Keycloak's own, and
// holding a client's secret changes neither: a person's token names the sign-in session it came from (sid), which the
// client-credentials grant and an exchange of its token do not have; and preferred_username is the account's name,
// which for a client's service account starts "service-account-", also when the client is set to open sessions for
// itself (client_credentials.use_refresh_token). A token without the name says nothing, so it is not a person's
// either. Whoever may add protocol mappers to a client can write any claim, and is trusted as the realm's
// administrator is.
func serviceAccount(c claims) bool {
	name := strings.ToLower(c.PreferredUsername)
	return c.SessionID == "" || name == "" || strings.HasPrefix(name, serviceAccountPrefix)
}

// isAccessToken refuses the other tokens the realm signs with the same keys (contract §2.1, the rule the SDKs apply):
// an ID token names maturad's audience too when MATURA_AUDIENCE is a login client or a mapper adds it. Keycloak sets
// the typ claim ("Bearer", "ID", "Refresh", "Logout"); without it, a claim only ID or logout tokens carry gives them
// away. token's signature is already verified.
func isAccessToken(header map[string]any, token string) bool {
	if h, present := header["typ"]; present {
		s, _ := h.(string)
		switch strings.ToLower(s) {
		case "jwt", "at+jwt", "application/at+jwt":
		default:
			return false
		}
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	raw, err := jwt.NewParser().DecodeSegment(parts[1])
	var c map[string]any // claim names are case-sensitive, unlike struct tags
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return false
	}
	if typ, present := c["typ"]; present {
		return typ == "Bearer"
	}
	for _, name := range []string{"nonce", "at_hash", "c_hash", "events"} {
		if _, present := c[name]; present {
			return false
		}
	}
	return true
}

type ctxKey struct{}
type appKey struct{}

func withApp(ctx context.Context, a store.App) context.Context {
	return context.WithValue(ctx, appKey{}, a)
}

func appFrom(ctx context.Context) store.App {
	a, _ := ctx.Value(appKey{}).(store.App)
	return a
}

type tokenAppKey struct{}

// withTokenApp records that the caller sent the token of this app, for its user.
func withTokenApp(ctx context.Context, a store.App) context.Context {
	return context.WithValue(ctx, tokenAppKey{}, a)
}

func tokenAppFrom(ctx context.Context) (store.App, bool) {
	a, ok := ctx.Value(tokenAppKey{}).(store.App)
	return a, ok
}

func withPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func principalFrom(ctx context.Context) Principal {
	p, _ := ctx.Value(ctxKey{}).(Principal)
	return p
}
