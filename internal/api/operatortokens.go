// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// Operator API tokens: scoped, expiring credentials for operator automation (docs/review/2026-11-29-backend.md E5).
// An operator makes one from their own sign-in; a script sends it as a bearer token (mop_…) and reaches only the
// routes its scopes name, below. A route that is not listed is refused to every token, so a new operator route stays
// closed to tokens until it is given a scope here (TestOperatorTokenScopesCoverEveryOperatorRoute).

// operatorTokenRoutes says which scope reaches each route an operator token may call.
var operatorTokenRoutes = map[string]string{
	// apps:write: manifests, roles, app secrets, webhooks (matura app apply)
	"PUT /admin/v1/apps/{slug}":                                          "apps:write",
	"POST /admin/v1/apps/{slug}/roles":                                   "apps:write",
	"GET /admin/v1/apps/{slug}/roles/{name}":                             "apps:write",
	"PATCH /admin/v1/apps/{slug}/roles/{name}":                           "apps:write",
	"DELETE /admin/v1/apps/{slug}/roles/{name}":                          "apps:write",
	"GET /admin/v1/apps/{slug}/secrets":                                  "apps:write",
	"POST /admin/v1/apps/{slug}/secrets":                                 "apps:write",
	"DELETE /admin/v1/apps/{slug}/secrets/{id}":                          "apps:write",
	"GET /admin/v1/apps/{slug}/webhooks":                                 "apps:write",
	"POST /admin/v1/apps/{slug}/webhooks":                                "apps:write",
	"PATCH /admin/v1/apps/{slug}/webhooks/{id}":                          "apps:write",
	"DELETE /admin/v1/apps/{slug}/webhooks/{id}":                         "apps:write",
	"POST /admin/v1/apps/{slug}/webhooks/{id}":                           "apps:write", // :restart, :rotate-secret
	"POST /admin/v1/apps/{slug}/webhooks/{id}/test":                      "apps:write",
	"POST /admin/v1/evidence":                                            "evidence:write", // scripts/backup.sh --report; app-conformance:<slug> for the kit (operatorTokenAlso)
	"GET /admin/v1/readiness":                                            "readiness:read", // matura check
	"GET /admin/v1/readiness/controls/{id}/tenants":                      "readiness:read",
	"GET /admin/v1/evidence":                                             "readiness:read",
	"GET /admin/v1/stats":                                                "readiness:read",
	"GET /admin/v1/tenants":                                              "tenants:read",
	"GET /admin/v1/plans":                                                "tenants:read",
	"GET /admin/v1/tenants/{tid}/owner-invitation":                       "tenants:read",
	"GET /admin/v1/tenants/{tid}/signup-links":                           "tenants:read",
	"GET /v1/tenants/{tid}":                                              "tenants:read",
	"GET /v1/tenants/{tid}/placements":                                   "tenants:read",
	"GET /v1/tenants/{tid}/bindings":                                     "tenants:read",
	"GET /v1/tenants/{tid}/entitlements":                                 "tenants:read",
	"GET /v1/tenants/{tid}/usage":                                        "tenants:read",
	"GET /v1/tenants/{tid}/security-policy":                              "tenants:read",
	"POST /admin/v1/tenants/{tid}":                                       "tenants:write", // :suspend, :resume, :restore
	"DELETE /admin/v1/tenants/{tid}":                                     "tenants:write",
	"PUT /admin/v1/tenants/{tid}/plan":                                   "tenants:write",
	"PUT /admin/v1/plans/{id}":                                           "tenants:write",
	"DELETE /admin/v1/tenants/{tid}/portal/external":                     "tenants:write",
	"PATCH /v1/tenants/{tid}":                                            "tenants:write",
	"DELETE /v1/tenants/{tid}":                                           "tenants:write",
	"POST /v1/tenants/{tid}":                                             "tenants:write", // :restore
	"PUT /v1/tenants/{tid}/security-policy":                              "tenants:write",
	"GET /admin/v1/db-servers":                                           "service-instances:write",
	"POST /admin/v1/db-servers":                                          "service-instances:write",
	"PATCH /admin/v1/db-servers/{id}":                                    "service-instances:write",
	"DELETE /admin/v1/db-servers/{id}":                                   "service-instances:write",
	"POST /admin/v1/db-servers/{id}/test":                                "service-instances:write",
	"GET /admin/v1/service-instances":                                    "service-instances:write",
	"POST /admin/v1/service-instances":                                   "service-instances:write",
	"PATCH /admin/v1/service-instances/{id}":                             "service-instances:write",
	"DELETE /admin/v1/service-instances/{id}":                            "service-instances:write",
	"POST /admin/v1/service-instances/{id}/test":                         "service-instances:write",
	"PUT /admin/v1/tenants/{tid}/apps/{app}/db-server":                   "service-instances:write",
	"POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}":         "service-instances:write", // :data-deleted
	"PUT /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/instance": "service-instances:write",
	// the app data map (ADR 0012): reading it, registering a check login (which can only count), and asking for a
	// plan or a check
	"GET /admin/v1/apps/{slug}/data":                  "data:read",
	"GET /admin/v1/apps/{slug}/data/{service}/grants": "data:read",
	// a scope of its own: registering, testing and removing the login is what a deletion's check depends on, and the
	// test opens a connection to the address registered (review M7); removing it while deletions depend on it, and
	// overriding a hold, need a person (data.go, bindingdeleted.go)
	"PUT /admin/v1/apps/{slug}/data/{service}/logins/check":                store.DataLoginsScope,
	"DELETE /admin/v1/apps/{slug}/data/{service}/logins/check":             store.DataLoginsScope,
	"POST /admin/v1/apps/{slug}/data/{service}/logins/check/test":          store.DataLoginsScope,
	"POST /admin/v1/apps/{slug}/data/{service}/isolation-runs":             "data:write",
	"GET /admin/v1/apps/{slug}/isolation":                                  "data:read",
	"POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/data-runs": "data:write",
	"GET /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}/data-runs":  "data:read",
	"GET /admin/v1/data-runs":                                              "data:read",
	"GET /admin/v1/data-runs/{id}":                                         "data:read",
	"GET /admin/v1/users/{uid}/data-erasures":                              "data:read", // by pseudonym (ADR 0012 §23)
	"GET /admin/v1/keys":                                                   "keys:rewrap",
	"POST /admin/v1/keys:rewrap":                                           "keys:rewrap",
	// a token sees only the jobs it started itself, and the only job it can start is a rewrap
	"GET /admin/v1/jobs":         "keys:rewrap",
	"GET /admin/v1/jobs/{id}":    "keys:rewrap",
	"GET /admin/v1/audit":        "audit:read",
	"GET /admin/v1/audit:verify": "audit:read",
	"GET /admin/v1/audit/export": "audit:read",
	"GET /admin/v1/audit/sinks":  "audit:read",
}

// operatorTokenNever are the operator routes no token reaches, with the reason. Every route under /admin/v1 is in
// one of the two lists (TestOperatorTokenScopesCoverEveryOperatorRoute).
var operatorTokenNever = map[string]string{
	"GET /admin/v1/operator-tokens":                                "a token never makes or manages tokens",
	"POST /admin/v1/operator-tokens":                               "a token never makes or manages tokens",
	"DELETE /admin/v1/operator-tokens/{id}":                        "a token never makes or manages tokens",
	"GET /admin/v1/users":                                          "people's accounts are an operator's own work",
	"GET /admin/v1/users/{uid}":                                    "people's accounts are an operator's own work",
	"PATCH /admin/v1/users/{uid}":                                  "people's accounts are an operator's own work",
	"DELETE /admin/v1/users/{uid}":                                 "people's accounts are an operator's own work",
	"POST /admin/v1/users/{uid}":                                   "people's accounts are an operator's own work",
	"POST /admin/v1/users:import":                                  "a token never makes accounts",
	"POST /admin/v1/tenants/{tid}/owner-invitation":                "it hands an organisation, data included, to whoever accepts",
	"GET /admin/v1/tenants/{tid}/support-access":                   "support access is a person's",
	"POST /admin/v1/tenants/{tid}/support-access":                  "support access is a person's",
	"POST /admin/v1/tenants/{tid}/support-access/{id}":             "support access is a person's",
	"POST /admin/v1/apps/{slug}/data/{service}":                    "approving what a deletion removes is an operator's own decision",
	"POST /admin/v1/data-runs/{id}":                                "an operator's word that a person's data is erased is their own",
	"PUT /admin/v1/apps/{slug}/data/{service}/logins/delete":       "a login that can delete in an app's database is an operator's own decision",
	"DELETE /admin/v1/apps/{slug}/data/{service}/logins/delete":    "a login that can delete in an app's database is an operator's own decision",
	"POST /admin/v1/apps/{slug}/data/{service}/logins/delete/test": "a login that can delete in an app's database is an operator's own decision",
	"PUT /admin/v1/apps/{slug}/data/{service}/logins/export":       "a login that reads an app's data is an operator's own decision",
	"DELETE /admin/v1/apps/{slug}/data/{service}/logins/export":    "a login that reads an app's data is an operator's own decision",
	"POST /admin/v1/apps/{slug}/data/{service}/logins/export/test": "a login that reads an app's data is an operator's own decision",
	"POST /admin/v1/tenants/{tid}/apps/{app}/data-export":          "it hands out an organisation's rows: a person's decision",
	"POST /admin/v1/audit/sinks":                                   "where the operators' own log goes is an operator's own decision",
	"PATCH /admin/v1/audit/sinks/{id}":                             "where the operators' own log goes is an operator's own decision",
	"DELETE /admin/v1/audit/sinks/{id}":                            "where the operators' own log goes is an operator's own decision",
	"GET /admin/v1/tenants/{tid}/billing":                          "billing has no scope yet",
	"PUT /admin/v1/tenants/{tid}/billing":                          "billing has no scope yet",
	"GET /admin/v1/billing/exports":                                "billing has no scope yet",
	"POST /admin/v1/billing/exports/{provider}":                    "what organisations are billed for is an operator's own decision",
	"GET /admin/v1/billing/dead-letters":                           "billing has no scope yet",
	"POST /admin/v1/billing/dead-letters:replay":                   "billing has no scope yet",
	"POST /admin/v1/billing/dead-letters/{id}":                     "billing has no scope yet",
	"GET /admin/v1/assistant":                                      "the assistant's settings hold a provider's key",
	"PATCH /admin/v1/assistant":                                    "the assistant's settings hold a provider's key",
	"POST /admin/v1/assistant:test":                                "the assistant's settings hold a provider's key",
}

// operatorTokenAlso are routes a token also reaches with a scope of this family, which the handler narrows to what
// the request is about: POST /admin/v1/evidence takes a kit run of an app from a token of the scope
// app-conformance:<slug> for that app, and nothing else from it (review H1).
var operatorTokenAlso = map[string]string{"POST /admin/v1/evidence": store.AppConformanceScopePrefix}

// operatorTokenMux finds the route of a request the way the API's router does, for operatorTokenRoutes.
var operatorTokenMux = func() *http.ServeMux {
	mux := http.NewServeMux()
	for p := range operatorTokenRoutes {
		mux.Handle(p, http.NotFoundHandler()) // only matched, never served
	}
	return mux
}()

// operatorTokenScope is the scope r needs, and false when no token may call it.
func operatorTokenScope(r *http.Request) (string, bool) {
	scope, _, ok := operatorTokenRoute(r)
	return scope, ok
}

// operatorTokenRoute is the scope r needs, the route's pattern, and false when no token may call it.
func operatorTokenRoute(r *http.Request) (scope, pattern string, ok bool) {
	_, pattern = operatorTokenMux.Handler(r)
	scope, ok = operatorTokenRoutes[pattern]
	return scope, pattern, ok && pattern != ""
}

// tokenReaches says whether a token with these scopes passes the route's gate.
func tokenReaches(scopes []string, scope, pattern string) bool {
	if slices.Contains(scopes, scope) {
		return true
	}
	prefix, ok := operatorTokenAlso[pattern]
	return ok && slices.ContainsFunc(scopes, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// serveOperatorToken takes a request that carries an operator token: it authenticates it, checks its scopes against
// the route, serves it with next, and answers true. False leaves the request to the sign-in's authentication.
func (s *Server) serveOperatorToken(w http.ResponseWriter, r *http.Request, actor store.Actor, next http.Handler) bool {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(raw, store.OperatorTokenPrefix) {
		return false
	}
	check, retry, allowed := s.checkCredential(r, "optoken", raw)
	if !allowed {
		rateLimited(w, "auth", retry)
		return true
	}
	tok, err := s.store.AuthenticateOperatorToken(store.WithActor(r.Context(), actor), raw)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			check.undecided()
			s.fail(w, r, err) // not a verdict on the token
			return true
		}
		check.refused()
		w.Header().Set("WWW-Authenticate", s.bearerChallenge()+`, error="invalid_token", `+
			`error_description="unknown, expired or revoked operator token"`)
		problem(w, http.StatusUnauthorized, "unauthenticated", "unknown, expired or revoked operator token")
		return true
	}
	check.accepted()
	actor.Kind, actor.ID, actor.Email = store.OperatorActorKind, tok.ID, ""
	noteCaller(r, actor.Kind, actor.ID)
	if ok, retry := s.limits.users.Take("optoken " + tok.ID.String()); !ok {
		rateLimited(w, "user", retry)
		return true
	}
	p := Principal{Operator: true, OperatorTokenID: tok.ID, OperatorTokenName: tok.Name, OperatorScopes: tok.Scopes,
		Kind: "service", ServiceAccount: true, IssuedAt: tok.CreatedAt}
	r = r.WithContext(store.WithActor(withPrincipal(r.Context(), p), actor))
	scope, pattern, reachable := operatorTokenRoute(r)
	if !reachable || !tokenReaches(tok.Scopes, scope, pattern) {
		s.auditDenied(r, "operator-token-scope")
		detail := "operator tokens cannot call this endpoint: it needs an operator's own sign-in"
		if reachable {
			detail = "this operator token lacks the scope " + scope + " this endpoint needs"
		}
		problemWith(w, http.StatusForbidden, "operator-token-scope", detail, map[string]any{"scope": nilIfEmpty(scope)})
		return true
	}
	next.ServeHTTP(w, r)
	return true
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// operatorTokenRequest is what POST /admin/v1/operator-tokens takes.
type operatorTokenRequest struct {
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// personalOperator refuses a caller who is not an operator acting from their own sign-in: tokens are made and
// managed by people, never by a token or a client's service account (such a caller never gets here: the route table
// above lists these routes as never, which this repeats).
func personalOperator(w http.ResponseWriter, r *http.Request) bool {
	p := principalFrom(r.Context())
	if p.Operator && p.isPerson() && !p.ServiceAccount {
		return true
	}
	problem(w, http.StatusForbidden, "operator-person-only", "operator tokens are made and managed from an "+
		"operator's own sign-in, not by a token or a client's service account")
	return false
}

func (s *Server) listOperatorTokens(w http.ResponseWriter, r *http.Request) {
	if !personalOperator(w, r) {
		return
	}
	out, err := s.store.ListOperatorTokens(r.Context(), operatorScope(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) createOperatorToken(w http.ResponseWriter, r *http.Request) {
	if !personalOperator(w, r) {
		return
	}
	var in operatorTokenRequest
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.CreateOperatorToken(r.Context(), operatorScope(r), principalFrom(r.Context()).UserID,
		store.NewOperatorToken{Name: in.Name, Scopes: in.Scopes, ExpiresAt: in.ExpiresAt})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // shown once; the idempotency store keeps no copy
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) revokeOperatorToken(w http.ResponseWriter, r *http.Request) {
	if !personalOperator(w, r) {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.RevokeOperatorToken(r.Context(), operatorScope(r), id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
