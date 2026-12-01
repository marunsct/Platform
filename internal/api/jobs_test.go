// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// async sends a request asking for a job (Prefer: respond-async).
func async(t *testing.T, c client, method, path string, body any) (*http.Response, map[string]any) {
	t.Helper()
	req := c.request(method, path, body)
	req.Header.Set("Prefer", "respond-async")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res, out
}

// TestLongWorkAsJobs (docs/review/2026-11-29-backend.md A6): an import and a rewrap asked for with Prefer:
// respond-async answer 202 with a job; the jobs runner does the work; the operator who started it, and nobody else,
// follows it to the result the call would have answered. Without the preference they answer at once, as before.
func TestLongWorkAsJobs(t *testing.T) {
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(pool), api.DevAuthenticator{}, secrets.NewRing(local), slog.New(slog.DiscardHandler))
	server.SetKeycloak(kc, "https://id.example.test/realms/matura")
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	ctx := context.Background()

	op := client{t: t, srv: srv, user: ids.New(), op: true}
	other := client{t: t, srv: srv, user: ids.New(), op: true}
	body := map[string]any{"users": []any{map[string]any{"email": "ana@acme.test", "first_name": "Ana",
		"tenants": []any{map[string]any{"slug": "acme", "name": "Acme", "tenant_role": "owner"}}}}}

	if res, _ := async(t, client{t: t, srv: srv, user: ids.New()}, "POST", "/admin/v1/users:import", body); res.StatusCode != http.StatusForbidden {
		t.Fatalf("a non-operator started a job: %d", res.StatusCode)
	}
	res, job := async(t, op, "POST", "/admin/v1/users:import", body)
	id, _ := job["id"].(string)
	if res.StatusCode != http.StatusAccepted || job["kind"] != "users.import" || job["state"] != "queued" ||
		res.Header.Get("Location") != "/admin/v1/jobs/"+id || res.Header.Get("Preference-Applied") != "respond-async" {
		t.Fatalf("import as a job: %d %v %v", res.StatusCode, res.Header, job)
	}
	if code, _ := other.do("GET", "/admin/v1/jobs/"+id, nil); code != http.StatusNotFound {
		t.Fatalf("another operator's job: %d", code)
	}
	if got := op.must(http.StatusOK, "GET", "/admin/v1/jobs/"+id, nil); got["state"] != "queued" || got["result"] != nil {
		t.Fatalf("before it ran: %v", got)
	}
	fake.Lock()
	accounts := len(fake.Accounts)
	fake.Unlock()
	if accounts != 0 {
		t.Fatal("the request did the work itself")
	}

	if ran, err := server.RunOneJob(ctx); !ran || err != nil {
		t.Fatalf("run: %v %v", ran, err)
	}
	if ran, err := server.RunOneJob(ctx); ran || err != nil {
		t.Fatalf("nothing more waits: %v %v", ran, err)
	}
	got := op.must(http.StatusOK, "GET", "/admin/v1/jobs/"+id, nil)
	result, _ := got["result"].(map[string]any)
	progress, _ := got["progress"].(map[string]any)
	if got["state"] != "succeeded" || result["created"] != 1.0 || got["finished_at"] == nil || got["expires_at"] == nil ||
		progress["done"] != 2.0 || progress["total"] != 2.0 || got["attempts"] != 1.0 {
		t.Fatalf("after it ran: %v", got)
	}
	people, _ := result["results"].([]any)
	if len(people) != 1 || !strings.Contains(people[0].(map[string]any)["email"].(string), "ana@") {
		t.Fatalf("result: %v", result)
	}
	if tenants := op.must(http.StatusOK, "GET", "/admin/v1/tenants?q=acme", nil)["items"].([]any); len(tenants) != 1 {
		t.Fatalf("the job made no organisation: %v", tenants)
	}
	// in the operator's name, as the request would have
	var actor string
	asOperator(t, pool, `SELECT actor_kind || ' ' || actor_id FROM audit_event WHERE action = 'tenant.created'`, nil,
		&actor)
	if actor != "operator "+op.user.String() {
		t.Fatalf("the organisation was made by %q", actor)
	}

	// the same request without the preference answers at once
	if out := op.must(http.StatusOK, "POST", "/admin/v1/users:import", body); out["existing"] != 1.0 {
		t.Fatalf("at once: %v", out)
	}

	// a rewrap, followed from the list of one's jobs
	res, rewrap := async(t, op, "POST", "/admin/v1/keys:rewrap", nil)
	if res.StatusCode != http.StatusAccepted || rewrap["kind"] != "keys.rewrap" {
		t.Fatalf("rewrap as a job: %d %v", res.StatusCode, rewrap)
	}
	if ran, err := server.RunOneJob(ctx); !ran || err != nil {
		t.Fatalf("run the rewrap: %v %v", ran, err)
	}
	list := op.must(http.StatusOK, "GET", "/admin/v1/jobs?limit=1", nil)
	items, _ := list["items"].([]any)
	if len(items) != 1 || list["next_cursor"] == nil {
		t.Fatalf("list: %v", list)
	}
	newest := items[0].(map[string]any)
	if newest["id"] != rewrap["id"] || newest["state"] != "succeeded" {
		t.Fatalf("newest job: %v", newest)
	}
	if r, _ := newest["result"].(map[string]any); r == nil || r["unchanged"] == nil {
		t.Fatalf("rewrap result: %v", newest)
	}
	rest := op.must(http.StatusOK, "GET", "/admin/v1/jobs?cursor="+list["next_cursor"].(string), nil)
	if items, _ := rest["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id || rest["next_cursor"] != nil {
		t.Fatalf("second page: %v", rest)
	}
	if mine, _ := other.must(http.StatusOK, "GET", "/admin/v1/jobs", nil)["items"].([]any); len(mine) != 0 {
		t.Fatalf("another operator sees %d jobs", len(mine))
	}
}
