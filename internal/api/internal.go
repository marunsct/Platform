// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

// EnableInternal turns on the /internal/v1 routes Keycloak's Matura extension calls (technical specification §6).
// They take a bearer token shared with Keycloak (MATURA_INTERNAL_TOKEN); without one they are not served. previous
// are earlier tokens accepted beside it (MATURA_INTERNAL_TOKEN_PREVIOUS), so that maturad and Keycloak can change
// the token one after the other without a sign-in failing in between.
func (s *Server) EnableInternal(token string, previous ...string) {
	if token == "" {
		return
	}
	want := [][sha256.Size]byte{sha256.Sum256([]byte(token))}
	for _, p := range previous {
		if p != "" {
			want = append(want, sha256.Sum256([]byte(p)))
		}
	}
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			sum := sha256.Sum256([]byte(got))
			// every token is compared, so that the time taken does not say which one came close
			accepted := 0
			for i := range want {
				accepted |= subtle.ConstantTimeCompare(sum[:], want[i][:])
			}
			if accepted != 1 {
				stats.AuthFailed("internal")
				// Only refused tokens count, and the right one is served whatever its address has used up: a limit
				// can never hold back Keycloak, which asks on every token it issues.
				if ok, retry := s.limits.failures.Take("internal " + s.addressKey(r)); !ok {
					rateLimited(w, "auth", retry)
					return
				}
				problem(w, http.StatusUnauthorized, "unauthenticated", "internal endpoints need the internal token")
				return
			}
			noteCaller(r, "internal", uuid.Nil)
			h(w, r)
		}
	}
	for _, rt := range s.internalHandlers() {
		s.internalRoutes = append(s.internalRoutes, route{rt.pattern, guard(rt.handler)})
	}
}

// InternalHandler serves the /internal/v1 routes and nothing else, for a listener of their own
// (MATURA_INTERNAL_ADDR) that no ingress reaches. alsoOnPublic keeps Handler serving them too, while Keycloak pods
// that still call the public address are replaced; otherwise Handler does not have them, so that no way of writing a
// path reaches them there. Call it after EnableInternal and before Handler.
func (s *Server) InternalHandler(alsoOnPublic bool) http.Handler {
	s.internalApart = !alsoOnPublic
	mux := http.NewServeMux()
	for _, rt := range s.internalRoutes {
		register(mux, rt.pattern, rt.handler)
	}
	return s.served(mux)
}

// internalHandlers lists the /internal/v1 routes, unguarded; EnableInternal serves them behind the token.
func (s *Server) internalHandlers() []route {
	return []route{
		{"POST /internal/v1/token-context", s.tokenContext},
		{"POST /internal/v1/tenant-choices", s.tenantChoices},
		{"POST /internal/v1/outside-client", s.outsideClient},   // outsideclients.go
		{"POST /internal/v1/outside-consent", s.outsideConsent}, // outsideclients.go
		{"POST /internal/v1/mfa-policy", s.mfaPolicy},
		{"POST /internal/v1/sign-in-policy", s.signInPolicy},
		{"POST /internal/v1/sso-login", s.ssoLogin},
		{"POST /internal/v1/sso-groups", s.ssoGroups},
		{"POST /internal/v1/social-login", s.socialLogin},                          // social.go
		{"POST /internal/v1/operator-second-factor", s.operatorSecondFactorAnswer}, // secondfactor.go
		{"POST /internal/v1/sign-in-events", s.signInEvents},                       // signinevents.go
	}
}

// tokenContext answers the Keycloak mapper: the tenant, workspace, roles and permissions to put in a token.
// Refusals are 403 with the OAuth error code the mapper passes on (access_denied + error_description).
func (s *Server) tokenContext(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID        uuid.UUID `json:"user_id"`
		Email         string    `json:"email"`
		EmailVerified bool      `json:"email_verified"`
		Name          string    `json:"name"`
		Locale        string    `json:"locale"`
		ClientID      string    `json:"client_id"`
		Tenant        string    `json:"tenant"`
		Workspace     string    `json:"workspace"`
		// Keycloak session start and the last token issued in it, in Unix milliseconds (0: unknown)
		SessionStarted int64 `json:"session_started"`
		SessionLastUse int64 `json:"session_last_use"`
		// what an agent's client asked a token for (audience, resource or matura_app parameter)
		Audience string `json:"audience"`
		// the session's level of authentication (absent: the realm has no step-up) and identity provider
		ACRLevel *int   `json:"acr_level"`
		IDPAlias string `json:"idp_alias"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.UserID == uuid.Nil || in.ClientID == "" {
		problem(w, http.StatusBadRequest, "bad-request", "user_id and client_id are required")
		return
	}
	out, err := s.store.TokenContextFor(r.Context(), store.TokenRequest{
		User: store.UserProfile{ID: in.UserID, Email: in.Email, EmailVerified: in.EmailVerified, DisplayName: in.Name,
			Locale: in.Locale},
		ClientID: in.ClientID, Tenant: in.Tenant, Workspace: in.Workspace,
		SessionStarted: unixMilli(in.SessionStarted), SessionLastUse: unixMilli(in.SessionLastUse),
		App: in.Audience, APIAudience: s.apiAudience, ACRLevel: in.ACRLevel, IDPAlias: in.IDPAlias})
	if refusal(w, err) {
		stats.TokenContext("refused")
		s.noteAgentRefused(r, in.ClientID, in.UserID, in.Audience, err) // agentactivity.go
		return
	}
	if err != nil {
		stats.TokenContext("error")
		s.fail(w, r, err)
		return
	}
	stats.TokenContext("issued")
	s.warnDelegatesLeftOut(r.Context(), in.ClientID, out)
	s.seen.Delete(in.UserID)
	writeJSON(w, http.StatusOK, out)
}

// warnDelegatesLeftOut says in the log, once an hour for each organisation and app, that a person's token could not
// name every agent that holds a role in the app (auth.delegation).
func (s *Server) warnDelegatesLeftOut(ctx context.Context, clientID string, out store.TokenContext) {
	if !out.AudLeftOut || out.TenantID == nil {
		return
	}
	if ok, _ := s.delegatesLeftOut.Take(out.TenantID.String() + " " + clientID); ok {
		s.log.WarnContext(ctx, "more than 20 agents of an organisation hold a role in an app: the newest cannot exchange "+
			"people's tokens for it", "client", clientID, "tenant", out.TenantID)
	}
}

// tenantChoices answers the extension's organisation chooser: which organisations the user may choose between when
// signing in to this client, and which to preselect. It grants nothing: token-context decides at every token.
func (s *Server) tenantChoices(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID   uuid.UUID `json:"user_id"`
		ClientID string    `json:"client_id"`
		IDPAlias string    `json:"idp_alias"` // the identity provider just signed in through, if any
		// the Keycloak sign-in session the sign-in belongs to (its id becomes the tokens' sid), for the organisation a
		// launch from the portal recorded (launch.go); extensions before it send none
		SessionID string `json:"session_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.UserID == uuid.Nil || in.ClientID == "" {
		problem(w, http.StatusBadRequest, "bad-request", "user_id and client_id are required")
		return
	}
	if len(in.SessionID) > maxSessionID {
		problem(w, http.StatusBadRequest, "bad-request", "session_id is too long")
		return
	}
	out, err := s.store.SignInChoices(r.Context(), in.UserID, in.ClientID, in.IDPAlias, in.SessionID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func unixMilli(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// refusal answers a *store.TokenRefusal the way the Keycloak extension expects (403 access_denied); ok is false
// when err is something else.
func refusal(w http.ResponseWriter, err error) bool {
	var ref *store.TokenRefusal
	if !errors.As(err, &ref) {
		return false
	}
	writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied", "error_description": ref.Code,
		"detail": ref.Msg})
	return true
}

// mfaPolicy answers the extension's MFA authenticator: must this user sign in with a second factor? It is required
// when any active tenant they actively belong to has require_mfa in its security policy.
func (s *Server) mfaPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID uuid.UUID `json:"user_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.UserID == uuid.Nil {
		problem(w, http.StatusBadRequest, "bad-request", "user_id is required")
		return
	}
	tenants, err := s.store.TenantsRequiringMFA(r.Context(), in.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"required": len(tenants) > 0, "tenants": tenants})
}

// signInPolicy answers the extension before a sign-in with Keycloak's own credentials or a social account completes:
// refused (403 access_denied, sso_required) when the address must use its organisation's identity provider, else
// whether a second factor is required (TS12, TS13).
func (s *Server) signInPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID uuid.UUID `json:"user_id"`
		Email  string    `json:"email"`
		Method string    `json:"method"`
	}
	if !decode(w, r, &in) {
		return
	}
	switch in.Method {
	case store.SignInPassword, store.SignInSocial, store.SignInReset, store.SignInDirectGrant:
		if in.UserID == uuid.Nil {
			problem(w, http.StatusBadRequest, "bad-request", "user_id is required")
			return
		}
	case store.SignInRegistration:
		if in.Email == "" || in.UserID != uuid.Nil {
			problem(w, http.StatusBadRequest, "bad-request", "registration takes an email and no user_id")
			return
		}
	default:
		problem(w, http.StatusBadRequest, "bad-request",
			"method must be password, social, reset, registration or direct_grant")
		return
	}
	out, err := s.store.SignInPolicy(r.Context(), in.UserID, in.Email, in.Method)
	if refusal(w, err) {
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.signInPolicyAnswer(out))
}

// ssoLogin answers the extension's SSO authenticator for a sign-in through a tenant's identity provider: refused
// unless the asserted email is in a domain the tenant verified; with a user id, the user joins the tenant.
func (s *Server) ssoLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Alias  string    `json:"alias"`
		UserID uuid.UUID `json:"user_id"`
		Email  string    `json:"email"`
		Name   string    `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Alias == "" || in.Email == "" {
		problem(w, http.StatusBadRequest, "bad-request", "alias and email are required")
		return
	}
	out, err := s.store.SSOLogin(r.Context(), in.Alias, store.UserProfile{ID: in.UserID, Email: in.Email,
		DisplayName: in.Name})
	if refusal(w, err) {
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.UserID != uuid.Nil {
		s.seen.Delete(in.UserID)
	}
	writeJSON(w, http.StatusOK, out)
}

// ssoGroups takes the groups the identity provider sent at a sign-in that ssoLogin let through with "groups": true. A
// route of its own, so that an extension newer than maturad never sends sso-login a field it does not know. The
// extension sends one group more than count (store.SetSignInGroups), which shows that there were more.
func (s *Server) ssoGroups(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Alias  string    `json:"alias"`
		UserID uuid.UUID `json:"user_id"`
		Groups []string  `json:"groups"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Alias == "" || in.UserID == uuid.Nil || in.Groups == nil || len(in.Groups) > 201 {
		problem(w, http.StatusBadRequest, "bad-request", "alias, user_id and groups (at most 201) are required")
		return
	}
	if err := s.store.SetSignInGroups(r.Context(), in.Alias, in.UserID, in.Groups); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}
