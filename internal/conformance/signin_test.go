// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// checkSignIn runs the checker against a reference app made with change.
func checkSignIn(t *testing.T, broken string, change func(*refApp)) SignInReport {
	t.Helper()
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iss.Close() })
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	c, err := NewSignInChecker(SignInConfig{App: srv.URL, Issuer: iss, ClientID: "notes", Forbidden: "/admin", StepUp: "/admin", API: "/api/notes"})
	if err != nil {
		t.Fatal(err)
	}
	app, err := newRefApp(c.Env(), broken)
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(app)
	}
	h = app.handler()
	return c.Run(context.Background())
}

func lines(r SignInReport) string {
	var b strings.Builder
	r.WriteText(&b)
	return b.String()
}

func TestSignInReferenceApp(t *testing.T) {
	rep := checkSignIn(t, "", nil)
	if !rep.OK || rep.Passed != 20 {
		t.Fatalf("want 20 of 20:\n%s", lines(rep))
	}
	if !strings.HasSuffix(lines(rep), "\n20 of 20 checks passed\n") {
		t.Errorf("the summary:\n%s", lines(rep))
	}
}

func TestSignInReferenceAppWithAStore(t *testing.T) {
	rep := checkSignIn(t, "", func(a *refApp) { a.stored = true })
	var skipped []string
	for _, c := range rep.Checks {
		if c.Status == Skip {
			skipped = append(skipped, c.ID)
		}
	}
	if !rep.OK || rep.Passed != 18 || !slices.Equal(skipped, []string{"S17", "S20"}) {
		t.Fatalf("want all but S17 and S20:\n%s", lines(rep))
	}
}

// TestSignInBrokenApps: an app that does one thing wrong fails the check of it and no other.
func TestSignInBrokenApps(t *testing.T) {
	broken := []string{"S4 used", "S6 none", "S7 text", "S7 list", "S15 null", "S19 text", "S19 list"}
	for i := 1; i <= 20; i++ {
		broken = append(broken, fmt.Sprintf("S%d", i))
	}
	for _, what := range broken {
		id, _, _ := strings.Cut(what, " ")
		t.Run(what, func(t *testing.T) {
			if rep := checkSignIn(t, what, nil); !slices.Equal(rep.Failures(), []string{id}) {
				t.Errorf("failed %v, want %s only:\n%s", rep.Failures(), id, lines(rep))
			}
		})
	}
}

func TestSignInCheckerRefusesItsSettings(t *testing.T) {
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer iss.Close()
	one := newSessionSecret()
	for name, cfg := range map[string]SignInConfig{
		"http elsewhere": {App: "http://notes.example.com"}, "an address with a path": {App: "http://localhost:8000/app"},
		"one secret": {App: "http://localhost:8000", SessionSecrets: one}, "the same twice": {App: "http://localhost:8000", SessionSecrets: one + "," + one},
		"a short secret": {App: "http://localhost:8000", SessionSecrets: one + ",c2hvcnQ="}, "a page that is no path": {App: "http://localhost:8000", Page: "notes"},
	} {
		cfg.Issuer = iss
		if _, err := NewSignInChecker(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
