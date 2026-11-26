// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// richManifest has the free-form sections, which the database gives back with their keys in another order.
func richManifest() map[string]any {
	return map[string]any{
		"slug": "ledger", "name": "Ledger",
		"auth":          map[string]any{"redirect_uris": []string{"http://localhost:8000/cb"}, "public_client": true},
		"roles":         []map[string]any{{"name": "reader", "permissions": []string{"entry.read"}}},
		"default_role":  "reader",
		"conformance":   map[string]any{"webhook_path": "/events", "resources": []any{map[string]any{"name": "entries"}}},
		"authorization": map[string]any{"model": "model\n  schema 1.1\n\ntype user\n\ntype entry\n  relations\n    define viewer: [user]\n"},
	}
}

// changeLines renders an apply's changes as "action path".
func changeLines(out map[string]any, key, field string) []string {
	var lines []string
	for _, c := range out[key].([]any) {
		m := c.(map[string]any)
		lines = append(lines, fmt.Sprintf("%v %v", m["action"], m[field]))
	}
	slices.Sort(lines)
	return lines
}

// TestApplyingTheSameManifestTwiceReportsNoChange: RL-1, also for a manifest with free-form sections.
func TestApplyingTheSameManifestTwiceReportsNoChange(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	first := op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger", richManifest())
	if first["changed"] != true || first["created"] != true {
		t.Fatalf("first apply: %v", first)
	}
	again := op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger", richManifest())
	if again["changed"] != false || again["created"] != false || len(again["changes"].([]any)) != 0 {
		t.Fatalf("second apply of the same manifest: %v", again)
	}
	if a, b := first["app"].(map[string]any)["version"], again["app"].(map[string]any)["version"]; a != b {
		t.Fatalf("version %v became %v", a, b)
	}
	// the manifest as maturad answers it, defaults filled in, is no change either
	if out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger", again["app"].(map[string]any)["manifest"]); out["changed"] != false {
		t.Fatalf("the stored manifest applied again: %v", out["changes"])
	}
}

// TestManifestDryRun: a dry run answers what an apply would do, refuses what it would refuse, and stores nothing.
func TestManifestDryRun(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	count := func(table string) (n int) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if _, err := tx.Exec(t.Context(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	op.must(http.StatusOK, "GET", "/admin/v1/stats", nil) // the operator's account is made before counting
	events, audited := count("outbox"), count("audit_event")

	dry := op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger?dry_run=true", richManifest())
	if dry["dry_run"] != true || dry["changed"] != true || dry["created"] != true {
		t.Fatalf("dry run of a new app: %v", dry)
	}
	if got := changeLines(dry, "changes", "path"); !slices.Contains(got, "added roles.reader") ||
		!slices.Contains(got, "added default_role") || !slices.Contains(got, "added auth.redirect_uris") {
		t.Fatalf("changes of a new app: %v", got)
	}
	if got := changeLines(dry, "roles", "name"); !slices.Equal(got, []string{"added reader"}) {
		t.Fatalf("roles of a new app: %v", got)
	}
	if n := len(op.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any)); n != 0 {
		t.Fatalf("a dry run registered %d apps", n)
	}
	if e, a := count("outbox"), count("audit_event"); e != events || a != audited {
		t.Fatalf("a dry run left %d events and %d audit entries", e-events, a-audited)
	}
	// a dry_run that is not exactly true or false never applies
	for _, q := range []string{"dry_run=yes", "dry_run=", "dry_run=TRUE", "dry_run=true&dry_run=false"} {
		op.problem(http.StatusBadRequest, "bad-request", "PUT", "/admin/v1/apps/ledger?"+q, richManifest())
	}
	op.must(http.StatusNotFound, "GET", "/v1/apps/ledger/roles", nil)

	op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger?dry_run=false", richManifest())
	op.must(http.StatusCreated, "POST", "/admin/v1/apps/ledger/roles", map[string]any{"name": "auditor", "permissions": []string{"entry.read"}})
	op.must(http.StatusOK, "PATCH", "/admin/v1/apps/ledger/roles/reader", map[string]any{"description": "edited in Matura"})

	next := richManifest()
	next["name"] = "Ledger 2"
	next["permissions"] = []map[string]any{{"name": "entry.read"}, {"name": "entry.write"}}
	next["roles"] = []map[string]any{
		{"name": "reader", "permissions": []string{"entry.read", "entry.write"}},
		{"name": "writer", "permissions": []string{"entry.write"}},
	}
	events = count("outbox")
	dry = op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger?dry_run=true", next)
	want := []string{"added permissions.entry.write", "added roles.writer", "changed name", "changed roles.reader.permissions"}
	if got := changeLines(dry, "changes", "path"); !slices.Equal(got, want) {
		t.Fatalf("changes: %v, want %v", got, want)
	}
	if got := changeLines(dry, "roles", "name"); !slices.Equal(got, []string{"added writer", "kept reader"}) {
		t.Fatalf("roles: %v", got)
	}
	if count("outbox") != events {
		t.Fatal("a dry run of an update emitted events")
	}
	roles := op.must(http.StatusOK, "GET", "/v1/apps/ledger/roles", nil)["items"].([]any)
	if len(roles) != 2 {
		t.Fatalf("roles after a dry run: %v", roles)
	}
	applied := op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger", next)
	if got := changeLines(applied, "changes", "path"); applied["dry_run"] != false || !slices.Equal(got, want) {
		t.Fatalf("the apply answers what the dry run said: %v", applied)
	}
	if out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/ledger?dry_run=true", next); out["changed"] != false {
		t.Fatalf("dry run of what is stored: %v", out)
	}

	// what an apply refuses, the dry run refuses with the same words
	bad := richManifest()
	bad["permissions"] = []map[string]any{{"name": "entry.write"}}
	bad["roles"] = []map[string]any{{"name": "writer", "permissions": []string{"entry.write"}}}
	bad["default_role"] = "writer"
	for _, path := range []string{"/admin/v1/apps/ledger?dry_run=true", "/admin/v1/apps/ledger"} {
		out := op.problem(http.StatusUnprocessableEntity, "invalid", "PUT", path, bad)
		if !strings.Contains(out["detail"].(string), "auditor") {
			t.Fatalf("%s: %v", path, out)
		}
	}
	// only operators, dry run or not
	other := client{t: t, srv: srv, user: ids.New()}
	other.problem(http.StatusForbidden, "operator-only", "PUT", "/admin/v1/apps/ledger?dry_run=true", next)
}

// TestAppWithoutAMainDatabase: an app that asks for no "main" database has no placement and empty tenancy fields,
// and the operator can list the tenants that use an app.
func TestAppWithoutAMainDatabase(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	owner := client{t: t, srv: srv, user: ids.New()}
	out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/reports", map[string]any{
		"slug": "reports", "roles": []map[string]any{{"name": "viewer", "permissions": []string{"report.read"}}},
		"default_role": "viewer",
		"services":     []map[string]any{{"name": "warehouse", "kind": "postgres", "modes": []string{"schema"}, "manager": "app"}},
	})
	tenancy := out["app"].(map[string]any)["manifest"].(map[string]any)["tenancy"].(map[string]any)
	if tenancy["modes"] != nil || tenancy["managers"] != nil || tenancy["default"] != nil {
		t.Fatalf("tenancy of an app without \"main\": %v", tenancy)
	}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})
	if ta := owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/reports", nil); ta["placement"] != nil {
		t.Fatalf("placement: %v", ta)
	}
	items := owner.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps", nil)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["placement"] != nil {
		t.Fatalf("tenant apps: %v", items)
	}
	if got := op.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/placements", nil)["items"].([]any); len(got) != 0 {
		t.Fatalf("placements: %v", got)
	}

	using := func(app string) (slugs []string) {
		for _, it := range op.must(http.StatusOK, "GET", "/admin/v1/tenants?app="+app, nil)["items"].([]any) {
			slugs = append(slugs, it.(map[string]any)["slug"].(string))
		}
		return slugs
	}
	if got := using("reports"); !slices.Equal(got, []string{"acme"}) {
		t.Fatalf("tenants using reports: %v", got)
	}
	if got := using("no-such-app"); got != nil {
		t.Fatalf("tenants using an app that is not there: %v", got)
	}
	owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/apps/reports", nil)
	if got := using("reports"); got != nil {
		t.Fatalf("a disabled app is not used: %v", got)
	}
}
