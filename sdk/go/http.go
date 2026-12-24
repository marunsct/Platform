// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"
)

type principalKey struct{}

// WithPrincipal returns a context carrying the principal.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the principal Middleware put in the request's context.
func PrincipalFrom(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(*Principal)
	return p, ok && p != nil
}

// problem writes an RFC 9457 problem+json answer.
func problem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "title": http.StatusText(status), "detail": detail})
}

func unauthorized(w http.ResponseWriter, err error) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="matura"`)
	problem(w, http.StatusUnauthorized, err.Error())
}

// Authenticate verifies the request's "Authorization: Bearer …" token. Errors wrap ErrInvalidToken, or
// ErrKeysUnavailable (answer 503) when no signing key could be loaded.
func Authenticate(ctx context.Context, v *Verifier, r *http.Request) (*Principal, error) {
	tok, err := Bearer(r.Header.Get("Authorization"))
	if err != nil {
		return nil, err
	}
	return v.Verify(ctx, tok)
}

// MiddlewareOption configures Middleware.
type MiddlewareOption func(*middleware)

type middleware struct {
	onPrincipal func(r *http.Request, p *Principal) error
}

// OnPrincipal runs after a token is verified, for example to write the just-in-time contract rows
// (Contract.ApplyPrincipal). An error answers 500.
func OnPrincipal(fn func(r *http.Request, p *Principal) error) MiddlewareOption {
	return func(m *middleware) { m.onPrincipal = fn }
}

// Middleware verifies the bearer token of every request and puts the principal in the request's context
// (PrincipalFrom). Requests without a valid token get 401 problem+json; while no signing key can be loaded
// (ErrKeysUnavailable) they get 503 with Retry-After instead, so that an outage signs nobody out; so they do when the
// permissions of a token with perms_ref cannot be read (ErrPermissionsUnavailable).
func Middleware(v *Verifier, opts ...MiddlewareOption) func(http.Handler) http.Handler {
	var m middleware
	for _, o := range opts {
		o(&m)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := Authenticate(r.Context(), v, r)
			if errors.Is(err, ErrKeysUnavailable) {
				// the next fetch attempt is at most RefetchMin away
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(v.refetch.Seconds()))))
				// the detail does not say why: that names the endpoint and the network error
				problem(w, http.StatusServiceUnavailable, "sign-in cannot be checked at the moment; try again")
				return
			}
			if errors.Is(err, ErrPermissionsUnavailable) {
				w.Header().Set("Retry-After", "5")
				problem(w, http.StatusServiceUnavailable, "your permissions cannot be read at the moment; try again")
				return
			}
			if err != nil {
				unauthorized(w, err)
				return
			}
			if m.onPrincipal != nil {
				if err := m.onPrincipal(r, p); err != nil {
					problem(w, http.StatusInternalServerError, "cannot record the caller")
					return
				}
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}

func require(check func(*Principal) error) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFrom(r.Context())
			if !ok {
				unauthorized(w, invalid("sign in: send Authorization: Bearer <token>"))
				return
			}
			if err := check(p); errors.Is(err, ErrPermissionsNotExpanded) {
				problem(w, http.StatusInternalServerError, err.Error())
				return
			} else if err != nil {
				problem(w, http.StatusForbidden, err.Error())
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequirePermission answers 403 unless the principal (from Middleware) has every permission ("*" grants all). It
// answers 500 for a token that carries perms_ref when the verifier has no RolePermissions.
func RequirePermission(permissions ...string) func(http.Handler) http.Handler {
	return require(func(p *Principal) error { return p.RequirePermission(permissions...) })
}

// RequireRole answers 403 unless the principal has one of this app's roles. Prefer RequirePermission.
func RequireRole(roles ...string) func(http.Handler) http.Handler {
	return require(func(p *Principal) error { return p.RequireRole(roles...) })
}

// RequireTenantRole answers 403 unless the principal has one of the tenant roles (owner, admin, billing, member).
func RequireTenantRole(roles ...string) func(http.Handler) http.Handler {
	return require(func(p *Principal) error { return p.RequireTenantRole(roles...) })
}

// RequireTenant answers 403 unless the token is for a tenant.
func RequireTenant() func(http.Handler) http.Handler {
	return require(func(p *Principal) error { return p.RequireTenant() })
}

// WebhookHandler receives Matura's signed events (POST /matura/events): it verifies the signature, parses the
// CloudEvent and hands it to Apply (contract §10.2). It answers 204 (Apply returned nil), 401 (bad signature), 400
// (not a Matura event: also when Apply's error wraps ErrInvalidEvent or ErrNotRouted) or 500 (any other error, so
// Matura retries). Empty secrets are not used: a handler with no other one answers every request 500.
//
// For the contract tables, maturapg.NewWebhookHandler and maturapg.NewTenantWebhookHandler make one.
type WebhookHandler struct {
	// Secrets are the signing secrets (whsec_…) a request may be signed with: normally the endpoint's one. After an
	// operator rotates it (:rotate-secret) Matura signs with the new and the replaced secret until the overlap ends,
	// so either one is accepted; give the new one before then. Give two also while an endpoint is being replaced by
	// another, which gets a secret of its own.
	Secrets [][]byte
	// Apply writes the event down, once: an event may arrive again, and out of order.
	Apply     func(ctx context.Context, e *Event) error
	Tolerance time.Duration
	Now       func() time.Time
	MaxBytes  int64                            // largest body accepted (default 1 MiB)
	OnError   func(r *http.Request, err error) // Apply's errors, for logging
	// Revocations, when set, get each matura.revocation.created event (the Verifier using them then refuses the
	// revoked tokens at once).
	Revocations *Revocations
}

// NewWebhookHandler returns a handler for one signing secret. It panics when the secret is empty: the setting that holds
// it is missing.
func NewWebhookHandler(secret string, apply func(ctx context.Context, e *Event) error) *WebhookHandler {
	if secret == "" {
		panic(errEmptySecret)
	}
	return &WebhookHandler{Secrets: [][]byte{[]byte(secret)}, Apply: apply}
}

func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		problem(w, http.StatusMethodNotAllowed, "send events with POST")
		return
	}
	limit := h.MaxBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		problem(w, http.StatusRequestEntityTooLarge, "the event is too large")
		return
	}
	now, tol := time.Now(), h.Tolerance
	if h.Now != nil {
		now = h.Now()
	}
	if tol <= 0 {
		tol = SignatureTolerance
	}
	secrets := slices.DeleteFunc(slices.Clone(h.Secrets), func(s []byte) bool { return len(s) == 0 })
	if len(secrets) == 0 {
		problem(w, http.StatusInternalServerError, "no signing secret configured")
		return
	}
	var sigErr error
	for _, s := range secrets {
		if sigErr = verifySignature(s, r.Header.Get("Matura-Signature"), body, now, tol); sigErr == nil {
			break
		}
	}
	if sigErr != nil {
		problem(w, http.StatusUnauthorized, sigErr.Error())
		return
	}
	var e Event
	if err := json.Unmarshal(body, &e); err != nil {
		problem(w, http.StatusBadRequest, "the body is not a CloudEvent")
		return
	}
	if h.Revocations != nil {
		h.Revocations.Apply(&e)
	}
	if h.Apply == nil {
		err = errors.New("matura: the webhook handler has no Apply")
	} else {
		err = h.Apply(r.Context(), &e)
	}
	switch {
	case errors.Is(err, ErrInvalidEvent), errors.Is(err, ErrNotRouted):
		problem(w, http.StatusBadRequest, err.Error())
	case err != nil:
		if h.OnError != nil {
			h.OnError(r, err)
		}
		problem(w, http.StatusInternalServerError, "cannot apply the event; Matura will retry")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
