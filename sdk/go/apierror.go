// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Errors of calls to maturad, and when such a call is made again.
//
// Calls that are safe to repeat are made again, 3 times by default (Client.MaxRetries), after 429, 502, 503 and 504
// and after a connection that failed: every GET and PUT, the POSTs that only read or that repeat harmlessly
// (credentials, data keys, permission checks and relation writes, usage and quotas, which count each event id once),
// and the remaining POSTs because they carry an Idempotency-Key, made anew for each call. The wait is the answer's
// Retry-After, or else a short random and growing one. A call gives up, with the last answer, rather than wait past
// its context's deadline or more than 30 seconds in all. A request that timed out is not made again.

// Version is the version of the SDK, sent to maturad as User-Agent.
const Version = "0.1.0"

const userAgent = "matura-sdk-go/" + Version

const (
	defaultRetries = 3
	// maxRetryWait is the most one call waits between its attempts, all waits together.
	maxRetryWait = 30 * time.Second
	retryBackoff = 200 * time.Millisecond
)

// APIError is an error status from maturad (other than 410 on the change feed).
type APIError struct {
	Status int
	// Problem is the problem document's type without its "urn:matura:problem:" prefix ("tenant-suspended",
	// "rate-limited", …), "" when there is none. Test it rather than the text of Detail.
	Problem string
	Detail  string
	// RetryAfter is what the answer's Retry-After asks for, 0 without one.
	RetryAfter time.Duration
	Body       []byte
}

func (e *APIError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("matura: HTTP %d: %s", e.Status, e.Detail)
	}
	return fmt.Sprintf("matura: HTTP %d", e.Status)
}

func newAPIError(status int, header http.Header, body []byte, now time.Time) *APIError {
	var p struct {
		Type   any `json:"type"`
		Detail any `json:"detail"`
	}
	_ = json.Unmarshal(body, &p)
	e := &APIError{Status: status, Body: body}
	e.Detail, _ = p.Detail.(string)
	if t, ok := p.Type.(string); ok {
		e.Problem = ProblemName(t)
	}
	e.RetryAfter, _ = retryAfter(header.Get("Retry-After"), now)
	return e
}

// ProblemTypePrefix starts the type of every problem document maturad answers: urn:matura:problem:<name>.
const ProblemTypePrefix = "urn:matura:problem:"

// ProblemName is the name in a problem document's type: what follows ProblemTypePrefix. Of a type in the earlier form,
// an https URI (https://matura.dev/problems/<name>, as earlier maturad releases answer), it is the last path segment, so
// that this SDK reads the answers of both. "" for about:blank and for no type.
func ProblemName(typ string) string {
	if name, ok := strings.CutPrefix(typ, ProblemTypePrefix); ok {
		return name
	}
	if typ == "about:blank" {
		return ""
	}
	typ = strings.TrimRight(typ, "/")
	return typ[strings.LastIndex(typ, "/")+1:]
}

// retryAfter reads a Retry-After header: a number of seconds or a date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if n, err := strconv.ParseUint(v, 10, 31); err == nil {
		return time.Duration(n) * time.Second, true
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return max(at.Sub(now), 0), true
}

type noRetryKey struct{}

// WithoutRetry returns a context whose calls are made once: for a caller that has an answer of its own for a maturad it
// cannot reach, and no time to wait.
func WithoutRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, noRetryKey{}, true)
}

func (c *Client) retries(ctx context.Context) int {
	switch {
	case ctx.Value(noRetryKey{}) != nil || c.MaxRetries < 0:
		return 0
	case c.MaxRetries == 0:
		return defaultRetries
	}
	return c.MaxRetries
}

// retryable says whether an answer is worth asking for again. keyed: the request carried an Idempotency-Key, and
// "idempotency-in-flight" means an earlier attempt of this very call is still running.
func retryable(e *APIError, keyed bool) bool {
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusConflict:
		return keyed && e.Problem == "idempotency-in-flight"
	}
	return false
}

// brokenConnection: the connection failed or broke. A timeout is not that: repeating one multiplies the wait.
func brokenConnection(err error) bool {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return false
	}
	var op *net.OpError
	return errors.As(err, &op) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// pause is the wait before another attempt: what the answer asks for, or a random and growing backoff.
func pause(header http.Header, made int) time.Duration {
	if header != nil {
		if d, ok := retryAfter(header.Get("Retry-After"), time.Now()); ok {
			return d
		}
	}
	base := retryBackoff << min(made, 10)
	return base/2 + mathrand.N(base/2)
}

// wait sleeps for d unless that would pass the context's deadline or the context ends first; false then.
func wait(ctx context.Context, d time.Duration) bool {
	if deadline, ok := ctx.Deadline(); ok && time.Now().Add(d).After(deadline) {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// idempotencyKey is a key for one logical call.
func idempotencyKey() string { return rand.Text() }
