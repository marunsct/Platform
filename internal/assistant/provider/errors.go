// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Code classifies a provider failure. The connection test and the portal show the code, never the provider's raw
// answer.
type Code string

const (
	CodeAuth        Code = "auth"         // the key was refused (401)
	CodePermission  Code = "permission"   // the key may not use this model or endpoint (403)
	CodeNotFound    Code = "not_found"    // no such model or endpoint (404): check the model id and base URL
	CodeBadRequest  Code = "bad_request"  // the provider refused the request (400, 413, 422)
	CodeRateLimited Code = "rate_limited" // 429
	CodeOverloaded  Code = "overloaded"   // 529, 503
	CodeServer      Code = "server"       // other 5xx
	CodeTimeout     Code = "timeout"      // no answer in time
	CodeUnreachable Code = "unreachable"  // no connection: DNS, refused, reset
	CodeTLS         Code = "tls"          // the certificate was not accepted
	CodeRefusedAddr Code = "refused_address"
	CodeProtocol    Code = "protocol"    // the answer was not what the provider's API returns (a redirect, HTML, bad JSON)
	CodeUnavailable Code = "unavailable" // the breaker is open after repeated failures
	CodeConfig      Code = "config"      // the configuration is incomplete or invalid
)

// Error is a provider failure.
type Error struct {
	Code   Code
	Status int // the HTTP status, when there was one
	// Message is short and safe to show an operator: the provider's own error message when its answer had the
	// provider's error shape, cut to 200 characters, with the key removed; never a response body.
	Message string
	// RetryAfter is how long the provider asked to wait before the next request (its Retry-After header); 0 when it
	// did not say.
	RetryAfter time.Duration
	err        error
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("model provider: ")
	b.WriteString(string(e.Code))
	if e.Status != 0 {
		fmt.Fprintf(&b, " (HTTP %d)", e.Status)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.err }

// Retryable says whether the same request may succeed later.
func (e *Error) Retryable() bool {
	switch e.Code {
	case CodeRateLimited, CodeOverloaded, CodeServer, CodeTimeout, CodeUnreachable:
		return true
	}
	return false
}

// CountsForBreaker says whether the failure is the provider's or the network's, which opens the breaker, rather
// than the request's.
func (e *Error) CountsForBreaker() bool {
	if e.Code == CodeRateLimited { // it works, and has a limit: the breaker waits as long as it asks, if it does
		return false
	}
	return e.Retryable() || e.Code == CodeAuth || e.Code == CodeProtocol || e.Code == CodeTLS
}

// CodeForStatus maps an HTTP status to a Code.
func CodeForStatus(status int) Code {
	switch {
	case status == 401:
		return CodeAuth
	case status == 403:
		return CodePermission
	case status == 404:
		return CodeNotFound
	case status == 408 || status == 504:
		return CodeTimeout
	case status == 429:
		return CodeRateLimited
	case status == 503 || status == 529:
		return CodeOverloaded
	case status >= 300 && status < 400:
		return CodeProtocol
	case status >= 500:
		return CodeServer
	default:
		return CodeBadRequest
	}
}

// StatusError builds the error for a non-2xx answer. message is the provider's own error message, if its answer had
// one; key is removed from it.
func StatusError(status int, message string, key Secret) *Error {
	return &Error{Code: CodeForStatus(status), Status: status, Message: Clean(message, key)}
}

// RetryAfter reads a Retry-After header: seconds or a date. 0 when there is none, or it is past or not readable.
func RetryAfter(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if n, err := strconv.ParseInt(v, 10, 32); err == nil {
		return max(0, time.Duration(n)*time.Second)
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

// Transport turns an error from the HTTP client into an *Error.
func Transport(err error, key Secret) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	e := &Error{err: err}
	var netErr net.Error
	var certErr *tls.CertificateVerificationError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, ErrRefusedAddress):
		e.Code = CodeRefusedAddr
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		e.Code = CodeTimeout
	case errors.Is(err, context.Canceled):
		e.Code = CodeTimeout
		e.Message = "cancelled"
	case errors.As(err, &certErr), errors.As(err, &unknownAuth), errors.As(err, &hostErr):
		e.Code = CodeTLS
	case errors.As(err, &dnsErr):
		e.Code = CodeUnreachable
		e.Message = "the host name does not resolve"
	default:
		e.Code = CodeUnreachable
	}
	if e.Message == "" && e.Code != CodeUnreachable {
		e.Message = Clean(err.Error(), key)
	}
	return e
}

// Clean makes a provider's message safe to show and log: the key and anything that looks like a key (providers echo
// a key's ends, "sk-abc...wxyz") are removed, control characters dropped, and the rest cut to 200 characters.
func Clean(msg string, key Secret) string {
	if k := key.Reveal(); len(k) >= 4 {
		msg = strings.ReplaceAll(msg, k, "[key]")
	}
	var b strings.Builder
	prev := ""
	for _, w := range strings.Fields(msg) {
		orig := w
		if looksLikeKey(w) || strings.EqualFold(prev, "bearer") || strings.EqualFold(prev, "key:") {
			w = "[key]"
		}
		prev = orig
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
	}
	out := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, b.String())
	if len(out) > 200 {
		out = out[:200] + "…"
	}
	return out
}

// looksLikeKey catches API-key-shaped words: a known prefix, or a long run of letters and digits.
func looksLikeKey(w string) bool {
	w = strings.Trim(w, `"'.,;:()[]{}`)
	for _, p := range []string{"sk-", "sk_", "sess-", "key-", "Bearer"} {
		if strings.HasPrefix(w, p) && len(w) > len(p)+6 {
			return true
		}
	}
	if len(w) < 32 {
		return false
	}
	letters, digits := 0, 0
	for _, r := range w {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsDigit(r):
			digits++
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	return letters > 0 && digits > 0
}
