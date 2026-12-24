// SPDX-License-Identifier: Apache-2.0

// Package stats counts what maturad does in this process: the rounds of its background loops, its calls to other
// services, and the requests it refused. internal/metrics serves the counts.
//
// It imports nothing of Matura, so that any package can count here. The counts are per process and start at zero.
// Every label value comes from a fixed set in maturad's code, never from a request.
package stats

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// The background loops, the value of the label loop.
const (
	Relay              = "relay"
	Provisioner        = "provisioner"
	RoleChanges        = "role_changes"
	Purger             = "purger"
	AuditStream        = "audit_stream"
	Privacy            = "privacy"
	DirectoryDeletions = "directory_deletions"
	PermissionSync     = "permission_sync"
	RoleCollections    = "role_collections"
	Mailer             = "mailer"
	BillingExport      = "billing_export"
	SocialSignIn       = "social_sign_in"
	Jobs               = "jobs"
)

// The services maturad calls, the value of the label target.
const (
	Keycloak  = "keycloak"
	OpenFGA   = "openfga"
	KMS       = "kms"
	SMTP      = "smtp"
	Webhook   = "webhook"
	AuditSink = "audit_sink"
	Billing   = "billing"
)

type kind int

const (
	counter kind = iota
	gauge
)

type family struct {
	name, help string
	kind       kind
	labels     []string
	values     map[string]float64 // by the rendered labels
}

var (
	mu       sync.Mutex
	families []*family
)

func define(k kind, name, help string, labels ...string) *family {
	f := &family{name: name, help: help, kind: k, labels: labels, values: map[string]float64{}}
	families = append(families, f)
	return f
}

var (
	rounds = define(counter, "matura_background_rounds_total",
		"Rounds a background loop of this replica finished, by result (success or error).", "loop", "result")
	lastRound = define(gauge, "matura_background_last_round_timestamp_seconds",
		"When a background loop of this replica last finished a round, whatever came of it.", "loop")
	lastSuccess = define(gauge, "matura_background_last_success_timestamp_seconds",
		"When a background loop of this replica last finished a round without an error.", "loop")
	failing = define(gauge, "matura_background_consecutive_failures",
		"Rounds in a row that ended in an error; 0 on a replica that no longer runs the loop.", "loop")
	leader = define(gauge, "matura_leader",
		"1 on the replica that leads a background loop, 0 on the others.", "loop")
	outbound = define(counter, "matura_outbound_requests_total",
		"Calls to other services: code is 2xx to 5xx, ok (mail) or error (no answer).", "target", "code")
	keyErrors = define(counter, "matura_key_service_errors_total",
		"Calls to a key service, or for its credentials, that failed.", "provider")
	rateLimited = define(counter, "matura_rate_limited_total", "Requests refused by a rate limit.", "kind")
	authFailed  = define(counter, "matura_auth_failures_total", "Credentials that were refused.", "kind")
	tokenCtx    = define(counter, "matura_token_context_total",
		"Keycloak's questions about what to put in a token, by result.", "result")
	denied = define(counter, "matura_denied_requests_total",
		"Requests refused for lack of permission, whether or not the audit log recorded the refusal.", "reason")
	untrusted = define(counter, "matura_untrusted_forwarded_requests_total",
		"Requests with X-Forwarded-For from an address that is not in MATURA_TRUSTED_PROXIES.")
	signInLost = define(counter, "matura_signin_events_lost_total",
		"Sign-in events that Keycloak reported as lost before they reached maturad.")
)

// The kinds of the labelled counters that are served as 0 from the start, so that an increase from nothing is seen.
var (
	// RateLimitKinds are the values of matura_rate_limited_total's label kind.
	RateLimitKinds = []string{"public", "auth", "app", "scim", "user", "signup", "signin_events", "assistant_test",
		"audit"}
	// AuthKinds are the values of matura_auth_failures_total's label kind.
	AuthKinds = []string{"token", "revoked_token", "app", "scim", "operator_token", "internal"}
	// TokenContextResults are the values of matura_token_context_total's label result.
	TokenContextResults = []string{"issued", "refused", "error"}
)

func init() {
	for _, k := range RateLimitKinds {
		rateLimited.add(0, k)
	}
	for _, k := range AuthKinds {
		authFailed.add(0, k)
	}
	for _, k := range TokenContextResults {
		tokenCtx.add(0, k)
	}
	untrusted.add(0)
	signInLost.add(0)
}

func (f *family) key(values []string) string {
	if len(f.labels) == 0 {
		return ""
	}
	parts := make([]string, len(f.labels))
	for i, l := range f.labels {
		parts[i] = fmt.Sprintf("%s=%q", l, values[i])
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func (f *family) add(v float64, labels ...string) {
	mu.Lock()
	defer mu.Unlock()
	f.values[f.key(labels)] += v
}

func (f *family) set(v float64, labels ...string) {
	mu.Lock()
	defer mu.Unlock()
	f.values[f.key(labels)] = v
}

func now() float64 { return float64(time.Now().UnixMilli()) / 1000 }

// Standing says that this replica runs a loop and may be elected to lead it: matura_leader is 0 until it is. A loop
// that is switched off is never mentioned, so that nothing waits for its leader.
func Standing(loop string) {
	leader.add(0, loop)
	failing.add(0, loop)
}

// Leading says that this replica leads loop, until done is called.
func Leading(loop string) (done func()) {
	leader.set(1, loop)
	return func() {
		leader.set(0, loop)
		Idle(loop)
	}
}

// Idle forgets a loop's failures on a replica that is not the one to run it now: whoever does reports its own.
func Idle(loop string) { failing.set(0, loop) }

// Round records the end of one round of a loop. A round that was cut off because maturad stops, or because the loop
// lost its lock, is not to be recorded: callers check their context.
func Round(loop string, err error) {
	at := now()
	lastRound.set(at, loop)
	// both results are served from the first round on
	rounds.add(0, loop, "success")
	rounds.add(0, loop, "error")
	if err != nil {
		rounds.add(1, loop, "error")
		failing.add(1, loop)
		return
	}
	rounds.add(1, loop, "success")
	lastSuccess.set(at, loop)
	failing.set(0, loop)
}

var durationBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

type histogram struct {
	count  uint64
	sum    float64
	bucket []uint64
}

var durations = map[string]*histogram{} // by target, under mu

const durationName = "matura_outbound_request_duration_seconds"

// Outbound records one call to another service: code is Status's class, "ok" or "error".
func Outbound(target, code string, took time.Duration) {
	outbound.add(1, target, code)
	secs := took.Seconds()
	mu.Lock()
	defer mu.Unlock()
	h := durations[target]
	if h == nil {
		h = &histogram{bucket: make([]uint64, len(durationBuckets))}
		durations[target] = h
	}
	h.count++
	h.sum += secs
	for i, b := range durationBuckets {
		if secs <= b {
			h.bucket[i]++
		}
	}
}

// Status is the code label of an HTTP status.
func Status(status int) string {
	if status < 100 || status > 599 {
		return "error"
	}
	return fmt.Sprintf("%dxx", status/100)
}

type transport struct {
	target string
	next   http.RoundTripper
}

// Transport counts and times every request next (nil: http.DefaultTransport) makes, as calls to target. The time is
// until the answer's headers. A request its caller gave up (a context cancelled, not timed out) is not counted.
func Transport(target string, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return transport{target, next}
}

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := t.next.RoundTrip(r)
	switch {
	case err == nil:
		Outbound(t.target, Status(res.StatusCode), time.Since(start))
	case !errors.Is(r.Context().Err(), context.Canceled):
		Outbound(t.target, "error", time.Since(start))
	}
	return res, err
}

// KeyServiceError records a failed call to a key service.
func KeyServiceError(provider string) { keyErrors.add(1, provider) }

// RateLimited records a request a rate limit refused; kind is one of RateLimitKinds.
func RateLimited(kind string) { rateLimited.add(1, kind) }

// AuthFailed records a refused credential; kind is one of AuthKinds.
func AuthFailed(kind string) { authFailed.add(1, kind) }

// TokenContext records an answer to Keycloak's token-context call; result is one of TokenContextResults.
func TokenContext(result string) { tokenCtx.add(1, result) }

// Denied records a refused request; reason is the problem type or rule that refused it.
func Denied(reason string) { denied.add(1, reason) }

// UntrustedForwarded records a request whose X-Forwarded-For was not believed.
func UntrustedForwarded() { untrusted.add(1) }

// SignInEventsLost records sign-in events Keycloak could not deliver.
func SignInEventsLost(n int64) { signInLost.add(float64(n)) }

// UntrustedForwardedCount is how many requests this process counted with UntrustedForwarded.
func UntrustedForwardedCount() int64 {
	mu.Lock()
	defer mu.Unlock()
	return int64(untrusted.values[""])
}

// Write writes every count in the Prometheus text format. A family nothing was counted in is left out.
func Write(w io.Writer) {
	var b strings.Builder
	mu.Lock()
	for _, f := range families {
		if len(f.values) == 0 {
			continue
		}
		t := "counter"
		if f.kind == gauge {
			t = "gauge"
		}
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, t)
		keys := make([]string, 0, len(f.values))
		for k := range f.values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s%s %s\n", f.name, k, number(f.values[k]))
		}
	}
	if len(durations) > 0 {
		fmt.Fprintf(&b, "# HELP %s Time until another service answered.\n# TYPE %s histogram\n", durationName,
			durationName)
		targets := make([]string, 0, len(durations))
		for t := range durations {
			targets = append(targets, t)
		}
		slices.Sort(targets)
		for _, t := range targets {
			h := durations[t]
			for i, le := range durationBuckets {
				fmt.Fprintf(&b, "%s_bucket{target=%q,le=\"%g\"} %d\n", durationName, t, le, h.bucket[i])
			}
			fmt.Fprintf(&b, "%s_bucket{target=%q,le=\"+Inf\"} %d\n", durationName, t, h.count)
			fmt.Fprintf(&b, "%s_sum{target=%q} %g\n%s_count{target=%q} %d\n", durationName, t, h.sum, durationName, t,
				h.count)
		}
	}
	mu.Unlock()
	_, _ = io.WriteString(w, b.String())
}

// number writes timestamps and counts without an exponent.
func number(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%.3f", v)
}
