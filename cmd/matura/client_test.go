// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// commands are matura's commands, each with its subcommands' ways to be asked for help.
var commands = []string{"app", "app apply", "app init", "app schema", "audit", "audit head", "audit verify", "check", "data", "data lint", "data plan", "data count", "data check",
	"data isolation", "data grants", "data rls", "data export", "data delete", "data login", "data login set",
	"data login test", "data login remove", "data approve", "data run", "data runs", "data report", "data agent", "doctor",
	"import", "import auth0", "import clerk", "import keycloak", "login", "logout", "token", "token create", "token list",
	"token revoke"}

// TestHelp: help that is asked for is not a mistake, whatever the command, and says something.
func TestHelp(t *testing.T) {
	for _, c := range append([]string{""}, commands...) {
		for _, h := range []string{"-h", "--help"} {
			code, out, errs := runMatura(append(strings.Fields(c), h)...)
			if code != 0 || len(out+errs) < 40 || strings.Contains(out+errs, "unknown") {
				t.Errorf("matura %s %s: exit %d %q", c, h, code, out+errs)
			}
		}
		code, out, errs := runMatura(append([]string{"help"}, strings.Fields(c)...)...)
		if code != 0 || len(out) < 40 || errs != "" {
			t.Errorf("matura help %s: exit %d %q %q", c, code, out, errs)
		}
	}
	if code, _, _ := runMatura("help", "nope"); code != 2 {
		t.Error("help for no command")
	}
	_, out, _ := runMatura("help")
	for _, c := range commands {
		if first, _, _ := strings.Cut(c, " "); !strings.Contains(out, "\n  "+first+" ") {
			t.Errorf("matura help does not name %s", first)
		}
	}
	for _, c := range [][]string{{"check", "--nope"}, {"import"}, {"login", "extra"}, {"logout", "extra"}, {"doctor", "extra"},
		{"token"}, {"token", "nope"}, {"data", "login"}} {
		if code, _, errs := runMatura(c...); code != 2 || errs == "" {
			t.Errorf("matura %v: exit %d %q", c, code, errs)
		}
	}
}

// TestAPIErrors: what a refusal says, what it advises, and that a token it repeats is taken out.
func TestAPIErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			w.Header().Set("Location", "https://id.example.test/else?x=1")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"type":"urn:matura:problem:token-revoked","detail":"no %s"}`,
			strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}))
	defer srv.Close()
	ask := func(c credentials, path string) *apiError {
		t.Helper()
		_, _, err := (&apiClient{base: srv.URL, creds: c}).do(context.Background(), "GET", path, nil)
		var e *apiError
		if !errors.As(err, &e) {
			t.Fatalf("%s: %v", path, err)
		}
		return e
	}
	if e := ask(credentials{token: "my-token"}, "/x"); e.Type != "token-revoked" || strings.Contains(e.Error(), "my-token") ||
		e.Hint != "" {
		t.Errorf("%+v", e)
	}
	if e := ask(credentials{}, "/x"); e.Hint != signInHint {
		t.Errorf("%+v", e)
	}
	if e := ask(credentials{token: "my-token"}, "/moved"); e.Status != 301 || !strings.Contains(e.Error(), "https://id.example.test:") {
		t.Errorf("%v", e)
	}
}

// TestErrorCodes: the agent's log tells what maturad refused from a maturad that cannot be reached.
func TestErrorCodes(t *testing.T) {
	for want, err := range map[string]error{
		"maturad-401":   fmt.Errorf("reading: %w", &apiError{Status: 401, Detail: "wrong secret of acme"}),
		"maturad-403":   &apiError{Status: 403},
		"maturad-404":   &apiError{Status: 404},
		"unreachable":   errors.New("dial tcp: connection refused"),
		"interrupted":   context.DeadlineExceeded,
		"login-refused": &pgconn.PgError{Code: "28P01"},
	} {
		if got := errorCode(err); got != want {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
}
