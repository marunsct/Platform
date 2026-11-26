// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAppServicesAndTheirEvents: a manifest with services is applied (extensions are checked per service), enabling
// the app makes a binding of each, events name the service and reach only the app concerned, and an app without the
// service "main" has no placement.
func TestAppServicesAndTheirEvents(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	apps := func(slug string, extra map[string]any) map[string]any {
		m := map[string]any{"slug": slug, "name": slug, "auth": map[string]any{"public_client": true},
			"roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}}, "default_role": "user"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	svc := func(name string, more map[string]any) map[string]any {
		s := map[string]any{"name": name, "kind": "postgres"}
		for k, v := range more {
			s[k] = v
		}
		return s
	}
	if body := op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/apps/pair", apps("pair", map[string]any{
		"services": []any{svc("logs", map[string]any{"extensions": []any{"pg_trgm"}})}})); !strings.Contains(
		body["detail"].(string), `service "logs": extension "pg_trgm"`) {
		t.Fatalf("an extension that is not allowed: %v", body)
	}
	op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/apps/pair", apps("pair", map[string]any{
		"services": []any{map[string]any{"name": "cache", "kind": "valkey"}}}))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/pair", apps("pair", map[string]any{
		"services": []any{svc("main", nil), svc("logs", nil)}}))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/solo", apps("solo", map[string]any{
		"services": []any{svc("logs", nil)}}))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/other", apps("other", nil))
	secret := func(app string) appClient {
		s := op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+app+"/secrets", map[string]any{"label": "b"})
		return appClient{t: t, srv: srv, clientID: app, pass: s["secret"].(string)}
	}
	pair, other := secret("pair"), secret("other")

	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	if got := alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/pair", nil); got["placement"] == nil {
		t.Fatalf("enabling an app with main: %v", got)
	}
	if got := alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/solo", nil); got["placement"] != nil {
		t.Fatalf("enabling an app without main: %v", got)
	}
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/other", nil)
	listed := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/placements", nil)["items"].([]any)
	if len(listed) != 2 { // pair's and other's: solo has none
		t.Fatalf("placements: %v", listed)
	}

	of := func(c appClient, app string) (out []string) {
		code, page := c.get("/v1/apps/" + app + "/changes")
		if code != http.StatusOK {
			t.Fatalf("feed: %d %v", code, page)
		}
		for _, it := range page["items"].([]any) {
			e := it.(map[string]any)
			typ := e["type"].(string)
			if !strings.HasPrefix(typ, "matura.binding.") && !strings.HasPrefix(typ, "matura.placement.") {
				continue
			}
			data := e["data"].(map[string]any)
			p := data[data["object"].(string)].(map[string]any)
			name, _ := p["service"].(string)
			out = append(out, strings.TrimPrefix(typ, "matura.")+" "+name)
		}
		return out
	}
	if got := strings.Join(of(pair, "pair"), ","); got != "binding.requested logs,binding.requested main,placement.requested " {
		t.Errorf("pair's events: %q", got)
	}
	if got := strings.Join(of(other, "other"), ","); got != "binding.requested main,placement.requested " {
		t.Errorf("other's events: %q", got)
	}
	op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/tenants/"+tid+"/apps/pair/bindings/logs/instance",
		map[string]any{})
	alice.must(http.StatusForbidden, "PUT", "/admin/v1/tenants/"+tid+"/apps/pair/bindings/logs/instance",
		map[string]any{"instance_id": ids.New()})
}
