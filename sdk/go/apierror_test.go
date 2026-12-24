// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

type answer struct {
	status     int
	retryAfter string
	body       string
}

// answering is a maturad whose calls get the answers in turn; the last one repeats.
func answering(t *testing.T, answers ...answer) (*matura.Client, *[]http.Header) {
	t.Helper()
	var seen []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Clone())
		a := answers[min(len(seen), len(answers))-1]
		if a.retryAfter != "" {
			w.Header().Set("Retry-After", a.retryAfter)
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}))
	t.Cleanup(srv.Close)
	return matura.NewClient(srv.URL, "notes", "secret"), &seen
}

var okAnswer = answer{status: 200, body: `{"state":"ready","allowed":true}`}

func problemAnswer(status int, retryAfter, name string) answer {
	return answer{status, retryAfter, `{"type":"urn:matura:problem:` + name + `","detail":"no"}`}
}

func TestRateLimitedCallSucceedsOnTheSecondTry(t *testing.T) {
	c, seen := answering(t, problemAnswer(429, "1", "rate-limited"), okAnswer)
	started := time.Now()
	p, err := c.Placement(context.Background(), "notes", "t1")
	if err != nil || p.State != "ready" || len(*seen) != 2 {
		t.Fatalf("%v %v after %d calls", p, err, len(*seen))
	}
	if waited := time.Since(started); waited < time.Second {
		t.Fatalf("waited %v, Retry-After asked for 1s", waited)
	}
	h := (*seen)[0]
	if h.Get("User-Agent") != "matura-sdk-go/"+matura.Version || h.Get("Idempotency-Key") != "" {
		t.Fatalf("headers %v", h)
	}
}

func TestASuspendedTenantIsNotAskedAgain(t *testing.T) {
	c, seen := answering(t, problemAnswer(409, "", "tenant-suspended"))
	_, err := c.Credentials(context.Background(), "notes", "t1", "")
	var api *matura.APIError
	if !errors.As(err, &api) || api.Status != 409 || api.Problem != "tenant-suspended" || api.Detail != "no" {
		t.Fatalf("%#v", err)
	}
	if refusal, passing := matura.ClassifyError("t1", err); !errors.Is(refusal, matura.ErrTenantSuspended) || passing {
		t.Fatal(refusal, passing)
	}
	if len(*seen) != 1 {
		t.Fatalf("%d calls", len(*seen))
	}
}

func TestRetries(t *testing.T) {
	ctx := context.Background()
	busy := answer{status: 503, retryAfter: "0"}

	c, seen := answering(t, busy)
	if _, err := c.Placement(ctx, "notes", "t1"); err == nil || len(*seen) != 4 {
		t.Fatalf("%v after %d calls, want 3 retries", err, len(*seen))
	}
	for _, off := range []struct {
		retries int
		ctx     context.Context
	}{{-1, ctx}, {0, matura.WithoutRetry(ctx)}} {
		c, seen = answering(t, busy)
		c.MaxRetries = off.retries
		if _, err := c.Placement(off.ctx, "notes", "t1"); err == nil || len(*seen) != 1 {
			t.Fatalf("turned off: %v after %d calls", err, len(*seen))
		}
	}

	// the backoff grows, without a Retry-After
	c, seen = answering(t, answer{status: 502}, answer{status: 504}, okAnswer)
	started := time.Now()
	if _, err := c.Placement(ctx, "notes", "t1"); err != nil || len(*seen) != 3 {
		t.Fatalf("%v after %d calls", err, len(*seen))
	}
	if waited := time.Since(started); waited < 300*time.Millisecond {
		t.Fatalf("waited %v", waited)
	}
}

func TestAWaitPastTheDeadlineOrTooLongIsTheCallers(t *testing.T) {
	for retryAfter, timeout := range map[string]time.Duration{"20": 2 * time.Second, "31": time.Hour} {
		c, seen := answering(t, problemAnswer(429, retryAfter, "rate-limited"))
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		started := time.Now()
		_, err := c.Placement(ctx, "notes", "t1")
		cancel()
		var api *matura.APIError
		if !errors.As(err, &api) || api.RetryAfter == 0 || len(*seen) != 1 || time.Since(started) > time.Second {
			t.Fatalf("Retry-After %s: %v after %d calls", retryAfter, err, len(*seen))
		}
	}
	// a context that ends during the wait gives the last answer
	c, _ := answering(t, problemAnswer(429, "5", "rate-limited"))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	var api *matura.APIError
	if _, err := c.Placement(ctx, "notes", "t1"); !errors.As(err, &api) {
		t.Fatal(err)
	}
}

func TestIdempotencyKeys(t *testing.T) {
	ctx := context.Background()
	running := problemAnswer(409, "0", "idempotency-in-flight")
	c, seen := answering(t, answer{status: 502, retryAfter: "0"}, running, okAnswer)
	for range 2 {
		if _, err := c.PlacementReady(ctx, "notes", "t1"); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	for _, h := range *seen {
		keys = append(keys, h.Get("Idempotency-Key"))
	}
	if len(keys) != 4 || keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] || keys[3] == "" || keys[3] == keys[0] {
		t.Fatalf("keys %q", keys)
	}
	// a POST that repeats harmlessly carries none, and is retried all the same
	c, seen = answering(t, answer{status: 503, retryAfter: "0"}, okAnswer)
	if ok, err := c.Check(ctx, "notes", "t1", "user:1", "viewer", "doc:1"); err != nil || !ok || len(*seen) != 2 {
		t.Fatal(ok, err, len(*seen))
	}
	if (*seen)[1].Get("Idempotency-Key") != "" {
		t.Fatal("a key on a check")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFailedConnectionsAreRetriedAndTimeoutsAreNot(t *testing.T) {
	calls := 0
	c := matura.NewClient("http://maturad", "notes", "secret")
	c.HTTPClient = &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		if calls++; calls < 3 {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`)), Header: http.Header{}}, nil
	})}
	if _, err := c.Placement(context.Background(), "notes", "t1"); err != nil || calls != 3 {
		t.Fatal(err, calls)
	}

	slow := make(chan struct{})
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		<-slow
	}))
	defer srv.Close()
	defer close(slow)
	c = matura.NewClient(srv.URL, "notes", "secret")
	c.HTTPClient = &http.Client{Timeout: 100 * time.Millisecond}
	if _, err := c.Placement(context.Background(), "notes", "t1"); err == nil || asked.Load() != 1 {
		t.Fatal(err, asked.Load())
	}
}

// A Client written as a literal has the time limit its HTTPClient field promises.
func TestClientLiteralHasATimeout(t *testing.T) {
	if d := matura.DefaultClientTimeout(); d != 10*time.Second {
		t.Fatalf("timeout = %s", d)
	}
	was := http.DefaultClient.Transport
	defer func() { http.DefaultClient.Transport = was }()
	http.DefaultClient.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("the call went through http.DefaultClient, which never times out")
		return nil, http.ErrHandlerTimeout
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	c := &matura.Client{BaseURL: srv.URL, ClientID: "notes", ClientSecret: "s"}
	if _, err := c.Changes(context.Background(), "notes", "", 0); err != nil {
		t.Fatal(err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
