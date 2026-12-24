// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

func scrape(m *Registry) string {
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

func TestDatabaseBacklogSeries(t *testing.T) {
	m := New()
	m.Backlog = func(context.Context) (store.Backlog, error) {
		return store.Backlog{BindingsFailed: 2, OldestRoleChangeAge: 700, AuditChainsBroken: 1, AuditSinksFailing: 3, AuditSinkLag: 40,
			DirectoryDeletions: 5, OldestDirectoryDeletionAge: 4000, DirectoryDeletionMaxAttempts: 9,
			PermissionSyncLag: 12, PermissionSyncSkipped: 6, BillingFailing: true}, nil
	}
	out := scrape(m)
	for _, want := range []string{"matura_bindings_failed 2", "matura_role_change_oldest_seconds 700", "matura_audit_chains_broken 1",
		"matura_audit_sinks_failing 3", "matura_audit_sink_lag_events 40", "matura_directory_deletions_pending 5",
		"matura_directory_deletion_oldest_seconds 4000", "matura_directory_deletion_max_attempts 9",
		"matura_billing_export_failing 1"} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "matura_fga_") {
		t.Error("the permission mirror is reported without OpenFGA")
	}
	m.PermissionSync = true
	out = scrape(m)
	for _, want := range []string{"matura_fga_sync_lag_seconds 12", "# TYPE matura_fga_sync_skipped_total counter",
		"matura_fga_sync_skipped_total 6"} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// a database that does not answer leaves its series out, and nothing else
	m.Backlog = func(context.Context) (store.Backlog, error) { return store.Backlog{}, errors.New("down") }
	out = scrape(m)
	if !strings.Contains(out, "matura_database_up 0\n") || strings.Contains(out, "matura_bindings_failed") ||
		!strings.Contains(out, "go_goroutines ") {
		t.Errorf("with the database down:\n%s", out)
	}
}

// Every series a scrape serves is declared once and has a line in the alerts guide.
func TestEverySeriesIsDocumented(t *testing.T) {
	pool := testdb.New(t)
	st := store.New(pool)
	st.SetBillingProvider("lago")
	m := New()
	m.Backlog, m.PermissionSync = st.Backlog, true
	m.Pools = map[string]*pgxpool.Pool{"main": pool}
	m.Wrap(http.NotFoundHandler()).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	stats.Standing(stats.Relay)
	stats.Round(stats.Relay, nil)
	stats.Outbound(stats.Keycloak, "2xx", 0)
	stats.KeyServiceError("transit")
	stats.Denied("forbidden")
	out := scrape(m)
	if !strings.Contains(out, "matura_database_up 1\n") || !strings.Contains(out, `matura_db_pool_max_conns{pool="main"} `) {
		t.Fatalf("scrape:\n%s", out)
	}
	guide, err := os.ReadFile("../../docs/guide/alerts.md")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range regexp.MustCompile(`(?m)^# TYPE (\S+) `).FindAllStringSubmatch(out, -1) {
		name := f[1]
		if seen[name] {
			t.Errorf("%s is declared twice", name)
		}
		seen[name] = true
		short := name // the pool series are listed as …_idle_conns and …_max_conns
		if s, ok := strings.CutPrefix(name, "matura_db_pool"); ok && (s == "_idle_conns" || s == "_max_conns") {
			short = "…" + s
		}
		if !strings.Contains(string(guide), short) {
			t.Errorf("%s is not in docs/guide/alerts.md", name)
		}
	}
	if len(seen) < 50 {
		t.Errorf("only %d series", len(seen))
	}
}
