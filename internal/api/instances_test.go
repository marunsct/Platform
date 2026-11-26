// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
)

// TestServiceInstanceCalls: operators register engines of every kind; the admin password is never answered; the
// db-servers calls see and change Postgres servers only; plans can require a mode of a valkey service.
func TestServiceInstanceCalls(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	cache := map[string]any{"kind": "valkey", "name": "cache-eu", "host": "valkey.internal", "admin_user": "matura-admin",
		"admin_password": "s3cret-admin"}
	with := func(k string, v any) map[string]any {
		out := map[string]any{k: v}
		for key, val := range cache {
			if key != k {
				out[key] = val
			}
		}
		return out
	}
	for name, body := range map[string]map[string]any{"no kind": with("kind", ""), "kind": with("kind", "rabbitmq"),
		"sslmode": with("sslmode", "prefer"), "user": with("admin_user", "two words"),
		"password": with("admin_password", ""), "host": with("host", "a b"), "name": with("name", "Cache")} {
		if code, got := op.do("POST", "/admin/v1/service-instances", body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, got)
		}
	}
	made := op.must(http.StatusCreated, "POST", "/admin/v1/service-instances", cache)
	if made["kind"] != "valkey" || made["port"] != float64(6379) || made["sslmode"] != "verify-full" ||
		made["admin_secret_fingerprint"] == "" || made["admin_password"] != nil {
		t.Errorf("made %v", made)
	}
	id := made["id"].(string)
	pg := op.must(http.StatusCreated, "POST", "/admin/v1/service-instances", map[string]any{"kind": "postgres",
		"name": "pg-eu", "host": "db.internal", "admin_user": "admin", "admin_password": "s3cret-admin"})
	if pg["port"] != float64(5432) || pg["sslmode"] != "require" {
		t.Errorf("postgres %v", pg)
	}
	op.must(http.StatusConflict, "POST", "/admin/v1/service-instances", cache) // the name is taken

	names := func(path string) (out []string) {
		for _, i := range op.must(http.StatusOK, "GET", path, nil)["items"].([]any) {
			m := i.(map[string]any)
			if m["admin_password"] != nil {
				t.Errorf("a password is answered: %v", m)
			}
			out = append(out, m["name"].(string))
		}
		return out
	}
	for path, want := range map[string]string{"/admin/v1/service-instances": "cache-eu,pg-eu",
		"/admin/v1/service-instances?kind=valkey": "cache-eu", "/admin/v1/db-servers": "pg-eu"} {
		if got := strings.Join(names(path), ","); got != want {
			t.Errorf("%s: %s, want %s", path, got, want)
		}
	}
	// a valkey instance is no database server
	op.must(http.StatusNotFound, "PATCH", "/admin/v1/db-servers/"+id, map[string]any{"status": "disabled"})
	op.must(http.StatusNotFound, "PATCH", "/admin/v1/db-servers/"+id, map[string]any{"dedicated": true})
	op.must(http.StatusNotFound, "POST", "/admin/v1/db-servers/"+id+"/test", nil)
	op.must(http.StatusNotFound, "DELETE", "/admin/v1/db-servers/"+id, nil)
	changed := op.must(http.StatusOK, "PATCH", "/admin/v1/service-instances/"+id,
		map[string]any{"status": "draining", "admin_password": "another", "dedicated": true})
	if changed["status"] != "draining" || changed["dedicated"] != true ||
		changed["admin_secret_fingerprint"] == made["admin_secret_fingerprint"] {
		t.Errorf("changed %v", changed)
	}
	check := op.must(http.StatusOK, "POST", "/admin/v1/service-instances/"+id+"/test", nil)
	if check["ok"] != false || check["kind"] != "valkey" || check["error"] == "" ||
		strings.Contains(check["error"].(string), "another") {
		t.Errorf("check of an unreachable instance: %v", check)
	}
	op.must(http.StatusNotFound, "POST", "/admin/v1/service-instances/"+ids.New().String()+"/test", nil)

	someone := client{t: t, srv: srv, user: ids.New()}
	someone.must(http.StatusForbidden, "GET", "/admin/v1/service-instances", nil)
	someone.must(http.StatusForbidden, "POST", "/admin/v1/service-instances", cache)
	someone.must(http.StatusForbidden, "DELETE", "/admin/v1/service-instances/"+id, nil)
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/service-instances/"+id, nil)
	op.must(http.StatusNotFound, "DELETE", "/admin/v1/service-instances/"+id, nil)

	plan := func(limits map[string]any) map[string]any {
		return map[string]any{"name": "p", "limits": map[string]any{"services": limits}}
	}
	for _, bad := range []map[string]any{{"valkey": map[string]any{"mode": "schema"}},
		{"valkey": map[string]any{"dedicated": true}}, {"valkey": map[string]any{"mode": "shared", "dedicated": true}},
		{"postgres": map[string]any{"mode": "tenant"}}, {"rabbitmq": map[string]any{}}} {
		op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/plans/vk", plan(bad))
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/vk",
		plan(map[string]any{"valkey": map[string]any{"mode": "tenant", "dedicated": true}}))
}

// TestValkeyBindingOverHTTP: an app with a valkey service is provisioned on a real server and answered with
// credentials under the Service Binding key names.
func TestValkeyBindingOverHTTP(t *testing.T) {
	raw := os.Getenv("MATURA_TEST_VALKEY_URL")
	if raw == "" {
		t.Skip("MATURA_TEST_VALKEY_URL is not set; run: eval \"$(scripts/test-valkey.sh)\"")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	pw, _ := u.User.Password()
	srv, st, keys := setupFull(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	sfx := strings.ReplaceAll(ids.New().String()[24:], "-", "")[:8]
	slug := "vh" + sfx
	in := op.must(http.StatusCreated, "POST", "/admin/v1/service-instances", map[string]any{"kind": "valkey",
		"name": "vk-" + sfx, "host": u.Hostname(), "port": port, "admin_user": u.User.Username(), "admin_password": pw,
		"sslmode": "disable"})
	check := op.must(http.StatusOK, "POST", "/admin/v1/service-instances/"+in["id"].(string)+"/test", nil)
	if check["ok"] != true || check["provider"] == "" || check["server_version"] == "" {
		t.Fatalf("check %v", check)
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, map[string]any{"slug": slug, "name": slug,
		"auth":  map[string]any{"public_client": true},
		"roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}}, "default_role": "user",
		"services": []any{map[string]any{"name": "cache", "kind": "valkey", "manager": "platform"}}})
	secret := op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: slug, pass: secret["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "t" + sfx, "name": "T"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+slug, nil)
	prov := &placement.Provisioner{Store: st, Keys: keys}
	if _, err := prov.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	base := "/v1/apps/" + slug + "/bindings/cache"
	code, b := app.get(base + "?tenant=" + tid)
	if code != http.StatusOK || b["state"] != "provisioned" || b["kind"] != "valkey" ||
		b["key_prefix"] != slug+":cache:"+tid+":" {
		t.Fatalf("binding %d %v", code, b)
	}
	code, c := app.post(base+"/credentials", map[string]any{"tenant": tid})
	if code != http.StatusOK || c["type"] != "redis" || c["username"] != slug+".cache.app" ||
		c["key_prefix"] != slug+":cache:"+tid+":" || c["sslmode"] != "disable" || c["database"] != nil ||
		!strings.HasPrefix(c["uri"].(string), "redis://"+slug+".cache.app:") {
		t.Fatalf("credentials %d %v", code, c)
	}
	code, c = app.post(base+"/credentials", map[string]any{})
	if code != http.StatusOK || c["key_prefix"] != slug+":cache:" {
		t.Errorf("app binding %d %v", code, c)
	}
	if code, c = app.post(base+"/credentials", map[string]any{"tenant": tid, "purpose": "migrate"}); code !=
		http.StatusUnprocessableEntity {
		t.Errorf("migrate %d %v", code, c)
	}
}
