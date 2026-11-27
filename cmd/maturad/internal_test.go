// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/testdb"
)

const testInternalToken = "0123456789abcdef0123456789abcdef"

// listening records the address of every listener maturad logs.
type listening struct {
	slog.Handler
	public, internal chan string
}

func (h listening) Enabled(context.Context, slog.Level) bool { return true }

func (h listening) Handle(_ context.Context, r slog.Record) error {
	to := map[string]chan string{"maturad listening": h.public, "internal API listening": h.internal}[r.Message]
	if to != nil {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "addr" {
				to <- a.Value.String()
			}
			return true
		})
	}
	return nil
}

// serving runs maturad and returns its listeners' addresses (internal is empty without one) and what stops it.
func serving(t *testing.T) (public, internal string, terminate func(), done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h := listening{slog.NewTextHandler(io.Discard, nil), make(chan string, 1), make(chan string, 1)}
	errc := make(chan error, 1)
	go func() { errc <- run(ctx, slog.New(h)) }()
	select {
	case public = <-h.public:
	case err := <-errc:
		t.Fatalf("did not start: %v", err)
	}
	select { // the internal listener opens before the public one
	case internal = <-h.internal:
	default:
	}
	return public, internal, cancel, errc
}

// askInternal sends the request line exactly as written, with the right token, and follows redirects on the same
// server: the status Keycloak's extension, or anyone who has the token, would end at.
func askInternal(t *testing.T, addr, path string) int {
	t.Helper()
	for range 5 {
		conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		body := `{"user_id":"0191aaaa-0000-7000-8000-000000000001"}`
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: id.example.test\r\nAuthorization: Bearer %s\r\n"+
			"Content-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			path, testInternalToken, len(body), body)
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		res.Body.Close()
		conn.Close()
		if res.StatusCode < 300 || res.StatusCode >= 400 {
			return res.StatusCode
		}
		path = res.Header.Get("Location")
	}
	t.Fatalf("%s: redirected for ever", path)
	return 0
}

// every way a path to the internal API might be written
var internalPaths = []string{
	"/internal/v1/mfa-policy", "//internal/v1/mfa-policy", "/internal//v1/mfa-policy", "/./internal/v1/mfa-policy",
	"/v1/../internal/v1/mfa-policy", "/portal/../internal/v1/mfa-policy", "/portal/%2e%2e/internal/v1/mfa-policy",
	"/%69nternal/v1/mfa-policy", "/internal/%76%31/mfa-policy", "/internal%2Fv1%2Fmfa-policy",
	"/INTERNAL/v1/mfa-policy", "/Internal/V1/mfa-policy", "/internal/v1/mfa-policy/", "/internal;x/v1/mfa-policy",
	"http://id.example.test/internal/v1/mfa-policy", "/internal/v1/token-context", "/internal/v1/tenant-choices",
	"/internal/v1/sign-in-policy", "/internal/v1/sso-login",
}

// TestInternalAPIOnItsOwnListener: with MATURA_INTERNAL_ADDR the internal API is served there and nowhere else,
// however the path is written; the listener serves nothing else, keeps serving while maturad drains and then closes.
func TestInternalAPIOnItsOwnListener(t *testing.T) {
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	const delay = time.Second
	t.Setenv("MATURA_SHUTDOWN_DELAY", delay.String())
	t.Setenv("MATURA_INTERNAL_TOKEN", testInternalToken)
	t.Setenv("MATURA_INTERNAL_ADDR", "127.0.0.1:0")
	public, internal, terminate, done := serving(t)
	for _, p := range internalPaths {
		if got := askInternal(t, public, p); got != http.StatusNotFound && got != http.StatusBadRequest &&
			got != http.StatusMethodNotAllowed { // 405: a path that stays under /portal/, which takes only GET
			t.Errorf("public listener, %s: %d", p, got)
		}
	}
	if internal == "" {
		t.Fatal("no internal listener")
	}
	if got := askInternal(t, internal, "/internal/v1/mfa-policy"); got != http.StatusOK {
		t.Fatalf("internal listener: %d", got)
	}
	for _, p := range []string{"/healthz/live", "/v1/me", "/admin/v1/stats", "/portal/", "/metrics"} {
		res, err := http.Get("http://" + internal + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("internal listener, %s: %d", p, res.StatusCode)
		}
	}
	terminated := time.Now()
	terminate()
	time.Sleep(delay / 3) // Keycloak may still be sent here
	if got := askInternal(t, internal, "/internal/v1/mfa-policy"); got != http.StatusOK {
		t.Errorf("internal listener while draining: %d", got)
	}
	select {
	case err := <-done:
		if err != nil || time.Since(terminated) < delay {
			t.Fatalf("stopped after %v: %v", time.Since(terminated), err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("did not stop")
	}
	if c, err := net.Dial("tcp", internal); err == nil {
		c.Close()
		t.Fatal("the internal listener is still open")
	}
}

// TestInternalAPIOnThePublicListener: without MATURA_INTERNAL_ADDR (Compose, development, earlier installations)
// and with MATURA_INTERNAL_ON_PUBLIC=on (an upgrade in progress), the public listener serves the internal API.
func TestInternalAPIOnThePublicListener(t *testing.T) {
	db := testdb.NewURLs(t, true)
	for name, c := range map[string]struct {
		addr, onPublic string
	}{"no internal listener": {"", ""}, "both": {"127.0.0.1:0", "on"}} {
		t.Run(name, func(t *testing.T) {
			productionEnv(t, db.Runtime)
			t.Setenv("MATURA_INTERNAL_TOKEN", testInternalToken)
			t.Setenv("MATURA_INTERNAL_ADDR", c.addr)
			t.Setenv("MATURA_INTERNAL_ON_PUBLIC", c.onPublic)
			public, internal, terminate, done := serving(t)
			defer func() { terminate(); <-done }()
			if got := askInternal(t, public, "/internal/v1/mfa-policy"); got != http.StatusOK {
				t.Errorf("public listener: %d", got)
			}
			if c.addr == "" && internal != "" {
				t.Errorf("an internal listener nobody asked for: %s", internal)
			}
			if c.addr != "" && askInternal(t, internal, "/internal/v1/mfa-policy") != http.StatusOK {
				t.Error("internal listener")
			}
		})
	}
}

// TestAnInternalListenerThatCannotOpenIsFatal: Keycloak could ask nothing.
func TestAnInternalListenerThatCannotOpenIsFatal(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	productionEnv(t, testdb.NewURLs(t, true).Runtime)
	t.Setenv("MATURA_INTERNAL_TOKEN", testInternalToken)
	t.Setenv("MATURA_INTERNAL_ADDR", taken.Addr().String())
	if err := start(); err == nil || !strings.Contains(err.Error(), "MATURA_INTERNAL_ADDR") {
		t.Fatalf("a taken internal address: %v", err)
	}
	t.Setenv("MATURA_INTERNAL_TOKEN", "")
	t.Setenv("MATURA_INTERNAL_ADDR", "127.0.0.1:0")
	if err := start(); err == nil || !strings.Contains(err.Error(), "MATURA_INTERNAL_TOKEN") {
		t.Fatalf("an internal listener without a token: %v", err)
	}
}
