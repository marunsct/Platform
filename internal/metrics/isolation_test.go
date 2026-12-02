// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// The isolation check's series (ADR 0012 §8): one line per app service with what its latest check said, and totals.
func TestIsolationSeries(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	m := New()
	m.Backlog = func(context.Context) (store.Backlog, error) {
		return store.Backlog{Isolation: []store.IsolationState{
			{App: "notes", Service: "main", Result: "passed", FinishedAt: ago(time.Hour), LastPassedAt: ago(time.Hour),
				Since: now.Add(-100 * time.Hour)},
			{App: "ledger", Service: "main", Result: "findings", FinishedAt: ago(time.Hour), LastPassedAt: ago(48 * time.Hour),
				Since: now.Add(-100 * time.Hour)},
			{App: "ledger", Service: "reports", Result: "unproven", FinishedAt: ago(time.Hour), Since: now.Add(-72 * time.Hour)},
			{App: "plain", Service: "main", Result: "failed", FinishedAt: ago(time.Hour), Since: now.Add(-2 * time.Hour)},
			{App: "new", Service: "main", Since: now.Add(-time.Minute)},
		}}, nil
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	out := w.Body.String()
	for _, want := range []string{
		"matura_app_isolation_checked 5\n",
		"matura_app_isolation_checks_failing 1\n",
		"matura_app_isolation_checks_unproven 2\n",
		`matura_app_isolation_failing{app="ledger",service="main"} 1`,
		`matura_app_isolation_failing{app="notes",service="main"} 0`,
		`matura_app_isolation_unproven{app="ledger",service="reports"} 1`,
		`matura_app_isolation_unproven{app="plain",service="main"} 1`,
		`matura_app_isolation_unproven{app="new",service="main"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	line := func(prefix string) float64 {
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, prefix) {
				var v float64
				if _, err := fmt.Sscan(strings.TrimPrefix(l, prefix), &v); err != nil {
					t.Fatalf("%q: %v", l, err)
				}
				return v
			}
		}
		t.Fatalf("no line %q", prefix)
		return 0
	}
	// the age of the last pass, or of the login for a service that never passed
	if v := line(`matura_app_isolation_last_pass_age_seconds{app="notes",service="main"} `); v < 3500 || v > 3700 {
		t.Errorf("notes: %v", v)
	}
	if v := line(`matura_app_isolation_last_pass_age_seconds{app="ledger",service="reports"} `); v < 72*3600-60 || v > 72*3600+60 {
		t.Errorf("never passed: %v", v)
	}
	if v := line("matura_app_isolation_oldest_pass_seconds "); v < 48*3600-60 || v > 72*3600+60 {
		t.Errorf("oldest: %v", v)
	}
}

// With no app checked, the totals are 0 and no per-service line is written.
func TestIsolationSeriesWithNoApps(t *testing.T) {
	m := New()
	m.Backlog = func(context.Context) (store.Backlog, error) { return store.Backlog{}, nil }
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	out := w.Body.String()
	if !strings.Contains(out, "matura_app_isolation_checked 0\n") || strings.Contains(out, `matura_app_isolation_failing{`) {
		t.Fatalf("metrics:\n%s", out)
	}
}
