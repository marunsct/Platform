// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

// TestUsageHistory: members read what their organisation used by the month, operators too as they read its
// entitlements; nobody else, and only for 1 to 24 months.
func TestUsageHistory(t *testing.T) {
	srv, _, _, pool := setupPool(t, func(s *api.Server) { s.SetUsageRetention(40 * 24 * time.Hour) })
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	notes := appClient{t: t, srv: srv, clientID: "notes", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	bob := client{t: t, srv: srv, user: ids.New()}
	bid := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	if code, out := notes.post("/v1/apps/notes/tenants/"+aid+"/usage", map[string]any{"events": []any{
		map[string]any{"id": "u1", "meter": "runs", "quantity": 12}}}); code != http.StatusOK {
		t.Fatalf("usage: %d %v", code, out)
	}
	// days of three months ago: 40 days are kept, so what is left of them is not a month
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT set_config('matura.tenant_id', $1, true)`, aid); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `INSERT INTO usage_counter (tenant_id, meter, period, period_start, quantity)
			VALUES ($1, 'notes.calls', 'day', date_trunc('month', now(), 'UTC') - interval '80 days', 5)`, aid)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	path := "/v1/tenants/" + aid + "/usage"
	for who, c := range map[string]client{"owner": alice, "operator": op} {
		out := c.must(http.StatusOK, "GET", path, nil)
		months := out["months"].([]any)
		if len(months) != 1 {
			t.Fatalf("%s: %v", who, out)
		}
		meter := months[0].(map[string]any)["meters"].([]any)[0].(map[string]any)
		if meter["meter"] != "notes.runs" || meter["app"] != "notes" || meter["name"] != "runs" || meter["used"] != 12.0 {
			t.Errorf("%s: %v", who, meter)
		}
		if want := time.Now().UTC().Format("2006-01") + "-01T00:00:00Z"; months[0].(map[string]any)["start"] != want {
			t.Errorf("%s: starts %v, want %s", who, months[0], want)
		}
		if out["apps"].(map[string]any)["notes"] == nil || len(out["totals"].([]any)) != 0 {
			t.Errorf("%s: %v", who, out)
		}
	}
	bob.must(http.StatusNotFound, "GET", path, nil)
	bob.must(http.StatusNotFound, "GET", path+"?months=x", nil) // a stranger learns nothing from a mistake either
	if out := bob.must(http.StatusOK, "GET", "/v1/tenants/"+bid+"/usage", nil); len(out["months"].([]any)) != 0 {
		t.Errorf("globex: %v", out)
	}
	for _, bad := range []string{"0", "-1", "25", "x", "1.5"} {
		alice.must(http.StatusBadRequest, "GET", path+"?months="+bad, nil)
	}
	for _, good := range []string{"1", "24", ""} {
		alice.must(http.StatusOK, "GET", path+"?months="+good, nil)
	}
}
