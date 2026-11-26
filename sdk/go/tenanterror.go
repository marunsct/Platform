// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Why a tenant cannot be served (test with errors.Is; errors.As with *TenantError gives the detail).
var (
	// ErrTenantNotReady: the tenant's placement is not ready for the app. Answer 503 with Retry-After.
	ErrTenantNotReady = errors.New("matura: the organisation's data is not ready yet")
	// ErrTenantSuspended: the tenant is suspended; Matura hands out no credentials for it.
	ErrTenantSuspended = errors.New("matura: the organisation is suspended")
	// ErrNotRouted: the SDK cannot route the tenant's data (the app manages it itself, or maturad's answer makes no
	// sense). A fault of the app or the installation, not something to wait out.
	ErrNotRouted = errors.New("matura: the tenant's data cannot be routed")
)

// TenantError is a refusal for one tenant: ErrTenantNotReady or ErrTenantSuspended.
type TenantError struct {
	TenantID   string
	State      string // the placement's state, when that is why
	Detail     string
	RetryAfter time.Duration // 0: waiting does not help
	kind       error
	cause      error
}

func (e *TenantError) Error() string {
	if e.Detail == "" {
		return e.kind.Error()
	}
	return e.kind.Error() + ": " + e.Detail
}

// Unwrap makes errors.Is find the kind, and errors.As the *APIError it came from.
func (e *TenantError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.kind}
	}
	return []error{e.kind, e.cause}
}

func notReady(tenant, state, detail string, cause error) *TenantError {
	return &TenantError{TenantID: tenant, State: state, Detail: detail, RetryAfter: 5 * time.Second,
		kind: ErrTenantNotReady, cause: cause}
}

// WriteTenantError answers a request whose tenant cannot be served, as problem+json: 503 tenant-not-ready with
// Retry-After, 403 tenant-suspended, or 403 no-tenant. It reports false, and writes nothing, for any other error.
func WriteTenantError(w http.ResponseWriter, err error) bool {
	status, typ, detail := 0, "", ""
	var te *TenantError
	switch {
	case errors.Is(err, ErrNoTenant):
		status, typ = http.StatusForbidden, "no-tenant"
		detail = ErrNoTenant.Error()
	case !errors.As(err, &te):
		return false
	case errors.Is(te.kind, ErrTenantSuspended):
		status, typ, detail = http.StatusForbidden, "tenant-suspended", te.Error()
	default:
		status, typ, detail = http.StatusServiceUnavailable, "tenant-not-ready", te.Error()
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(te.RetryAfter.Seconds())))))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "https://matura.dev/problems/" + typ,
		"title": http.StatusText(status), "status": status, "detail": detail})
	return true
}

// classify says what a failed call to maturad means: the refusal it amounts to (or nil), and whether the failure may
// pass, so that credentials already held may still be used.
func classify(tenant string, err error) (refusal *TenantError, passing bool) {
	var api *APIError
	if errors.As(err, &api) {
		var p struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(api.Body, &p)
		name := p.Type[strings.LastIndex(strings.TrimRight(p.Type, "/"), "/")+1:]
		switch {
		case strings.HasSuffix(name, "tenant-suspended"):
			return &TenantError{TenantID: tenant, Detail: api.Detail, kind: ErrTenantSuspended, cause: err}, false
		case strings.HasSuffix(name, "tenant-not-ready"), api.Status == http.StatusNotFound,
			api.Status == http.StatusConflict:
			return notReady(tenant, "", api.Detail, err), false
		}
		// a customer who takes their key away means it: nothing sealed under it is used from memory either
		return nil, (api.Status == http.StatusTooManyRequests || api.Status >= 500) &&
			!strings.HasPrefix(name, "tenant-key")
	}
	var transport *url.Error
	var network net.Error
	return nil, errors.As(err, &transport) || errors.As(err, &network) || errors.Is(err, io.ErrUnexpectedEOF)
}
