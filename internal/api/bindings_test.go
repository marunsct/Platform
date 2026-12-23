// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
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
		"services": []any{map[string]any{"name": "jobs", "kind": "celery"}}}))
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
	if got := strings.Join(of(pair, "pair"), ","); got != "binding.ready logs,binding.ready main,placement.ready " {
		t.Errorf("pair's events: %q", got)
	}
	if got := strings.Join(of(other, "other"), ","); got != "binding.ready main,placement.ready " {
		t.Errorf("other's events: %q", got)
	}
	op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/tenants/"+tid+"/apps/pair/bindings/logs/instance",
		map[string]any{})
	alice.must(http.StatusForbidden, "PUT", "/admin/v1/tenants/"+tid+"/apps/pair/bindings/logs/instance",
		map[string]any{"instance_id": ids.New()})
}

// TestBindingCalls: an app asks for its bindings, registers storage it manages, reports them ready and gets
// credentials under the Service Binding key names, for a tenant and for what belongs to no tenant.
func TestBindingCalls(t *testing.T) {
	srv, st, keys := setupFull(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	alice.must(http.StatusOK, "GET", "/v1/me", nil)
	sfx := strings.ReplaceAll(ids.New().String()[24:], "-", "")[:8]
	slug := "bd" + sfx
	u, _ := url.Parse(os.Getenv("MATURA_TEST_DATABASE_URL"))
	port, _ := strconv.Atoi(u.Port())
	password, ok := u.User.Password()
	if !ok {
		password = "unused-in-trust-auth"
	}
	op.must(http.StatusCreated, "POST", "/admin/v1/db-servers", map[string]any{
		"name": "pg-" + sfx, "host": u.Hostname(), "port": port, "admin_user": u.User.Username(),
		"admin_password": password, "sslmode": "disable"})
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, map[string]any{
		"slug": slug, "name": "Bindings", "auth": map[string]any{"public_client": true},
		"roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}}, "default_role": "user",
		"services": []any{
			map[string]any{"name": "main", "kind": "postgres", "modes": []any{"shared", "schema"}, "manager": "platform"},
			map[string]any{"name": "reports", "kind": "postgres", "modes": []any{"schema"}, "manager": "platform"},
			map[string]any{"name": "own", "kind": "postgres", "ready": "app"},
		}})
	t.Cleanup(func() { dropNamed(t, slug) })
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: slug, pass: sec["secret"].(string)}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/elsewhere", map[string]any{
		"slug": "elsewhere", "name": "E", "auth": map[string]any{"public_client": true},
		"roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}}, "default_role": "user"})
	esec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/elsewhere/secrets", map[string]any{"label": "b"})
	elsewhere := appClient{t: t, srv: srv, clientID: "elsewhere", pass: esec["secret"].(string)}

	tenant := func(name string) string {
		tid := op.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": name + "-" + sfx, "name": name, "owner_id": alice.user})["id"].(string)
		alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+slug, nil)
		return tid
	}
	base := "/v1/apps/" + slug + "/bindings"
	want := func(c appClient, status int, method, path, body string) map[string]any {
		t.Helper()
		code, out := c.do(method, path, body)
		if code != status {
			t.Fatalf("%s %s: %d %v, want %d", method, path, code, out, status)
		}
		return out
	}
	// before anyone enabled the app there is no app binding yet; an unknown service never has one
	want(app, http.StatusConflict, "POST", base+"/main/credentials", "")
	want(app, http.StatusNotFound, "POST", base+"/nosuch/credentials", "")
	one, two := tenant("one"), tenant("two")
	of := func(tid string) string { return fmt.Sprintf(`{"tenant":%q}`, tid) }
	creds := func(service, body string) map[string]any {
		t.Helper()
		return want(app, http.StatusOK, "POST", base+"/"+service+"/credentials", body)
	}

	list := want(app, http.StatusOK, "GET", base+"?tenant="+one, "")["items"].([]any)
	var names []string
	for _, b := range list {
		m := b.(map[string]any)
		names = append(names, fmt.Sprint(m["service"], " ", m["mode"], " ", m["manager"], " ", m["state"]))
	}
	if got := strings.Join(names, ","); got != "main shared platform requested,own shared app requested,"+
		"reports schema platform requested" {
		t.Fatalf("bindings: %s", got)
	}
	want(app, http.StatusUnprocessableEntity, "GET", base, "")
	want(app, http.StatusUnprocessableEntity, "GET", base+"/main?tenant=nobody", "")
	want(app, http.StatusNotFound, "GET", base+"/nosuch?tenant="+one, "")
	if b := want(app, http.StatusOK, "GET", base+"/reports?tenant="+one, ""); b["service"] != "reports" ||
		b["kind"] != "postgres" || b["tenant_id"] != one {
		t.Fatalf("binding: %v", b)
	}
	want(app, http.StatusConflict, "POST", base+"/main/credentials", of(one)) // not provisioned
	prov := &placement.Provisioner{Store: st, Keys: keys}
	if n, err := prov.Round(ctx); err != nil || n != 4 {
		t.Fatalf("round: %d %v", n, err)
	}

	// storage the app manages itself: registered, then ready
	want(app, http.StatusConflict, "POST", base+"/own/credentials", of(one))
	want(app, http.StatusConflict, "PUT", base+"/main", fmt.Sprintf(`{"tenant":%q,"location_label":"x"}`, one))
	want(app, http.StatusUnprocessableEntity, "PUT", base+"/own", `{"location_label":"x"}`)
	got := want(app, http.StatusOK, "PUT", base+"/own",
		fmt.Sprintf(`{"tenant":%q,"location_label":"eu / mine","database_name":"mine"}`, one))
	if got["state"] != "provisioned" || got["database_name"] != "mine" || got["location_label"] != "eu / mine" {
		t.Fatalf("registered: %v", got)
	}
	if got := want(app, http.StatusOK, "POST", base+"/own:ready", of(one)); got["state"] != "ready" {
		t.Fatalf("ready: %v", got)
	}
	want(app, http.StatusNotFound, "POST", base+"/own:gone", of(one))
	want(app, http.StatusUnprocessableEntity, "POST", base+"/own:ready", `{}`)
	want(app, http.StatusConflict, "POST", base+"/reports:deleted", of(one))
	want(app, http.StatusOK, "POST", base+"/reports:ready", of(one))
	if p := want(app, http.StatusOK, "GET", "/v1/apps/"+slug+"/placements/"+one, ""); p["state"] != "provisioned" ||
		p["service"] != nil {
		t.Fatalf("another service's readiness moved the placement: %v", p)
	}

	// credentials: the Service Binding names, and a uri that connects
	keysOf := func(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }
	own := creds("reports", of(one))
	if got := keysOf(own); !slices.Equal(got, []string{"database", "expires_at", "host", "mode", "password", "port",
		"provider", "search_path", "service", "sslmode", "type", "uri", "username"}) {
		t.Fatalf("keys: %v", got)
	}
	if own["type"] != "postgresql" || own["provider"] != "postgresql" || own["service"] != "reports" ||
		own["mode"] != "schema" {
		t.Fatalf("credentials: %v", own)
	}
	connect := func(c map[string]any) {
		t.Helper()
		conn, err := pgx.Connect(ctx, c["uri"].(string))
		if err != nil {
			t.Fatalf("connecting by uri: %v", err)
		}
		defer conn.Close(ctx)
		var user, db string
		if err := conn.QueryRow(ctx, `SELECT current_user::text, current_database()::text`).Scan(&user, &db); err != nil ||
			user != c["username"] || db != c["database"] {
			t.Fatalf("logged in as %s to %s (%v), want %v", user, db, err, c)
		}
	}
	connect(own)
	// the placement call is the same login under its own names
	old := want(app, http.StatusOK, "POST", "/v1/apps/"+slug+"/placements/"+one+"/credentials", "")
	main := creds("main", of(one))
	if old["user"] != main["username"] || old["password"] != main["password"] || old["database"] != main["database"] {
		t.Fatalf("placement credentials differ: %v / %v", old, main)
	}
	// a client that streams sends no length, even for nothing
	req, _ := http.NewRequest("POST", srv.URL+base+"/main/credentials", io.MultiReader())
	req.SetBasicAuth(app.clientID, app.pass)
	req.ContentLength = -1
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("an empty chunked body: %d", res.StatusCode)
	}
	// shared mode: every tenant and the app itself are answered with the app binding's login
	for _, body := range []string{of(two), "", `{}`} {
		c := creds("main", body)
		if c["username"] != main["username"] || c["password"] != main["password"] || c["mode"] != "shared" ||
			c["search_path"] != nil {
			t.Fatalf("%q: %v", body, c)
		}
		connect(c)
	}
	if m := creds("main", `{"purpose":"migrate"}`); m["username"] == main["username"] {
		t.Fatalf("migrate without a tenant: %v", m)
	}
	// a schema service has nothing that belongs to no tenant; a tenant that is named must be one
	want(app, http.StatusConflict, "POST", base+"/reports/credentials", "")
	want(app, http.StatusUnprocessableEntity, "POST", base+"/main/credentials", `{"tenant":""}`)
	want(app, http.StatusUnprocessableEntity, "POST", base+"/main/credentials", `{"purpose":"admin"}`)
	want(app, http.StatusNotFound, "POST", base+"/main/credentials", of(ids.New().String()))
	// another app's secret reaches neither this app's bindings nor, under its own name, this app's logins
	want(elsewhere, http.StatusNotFound, "GET", base+"?tenant="+one, "")
	want(elsewhere, http.StatusNotFound, "POST", base+"/main/credentials", of(one))
	want(elsewhere, http.StatusNotFound, "POST", "/v1/apps/elsewhere/bindings/reports/credentials", of(one))
	want(elsewhere, http.StatusConflict, "POST", "/v1/apps/elsewhere/bindings/main/credentials", "")

	// never cached, never replayed
	req, _ = http.NewRequest("POST", srv.URL+base+"/main/credentials", strings.NewReader(of(one)))
	req.SetBasicAuth(app.clientID, app.pass)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "k-"+sfx)
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		req.Body = io.NopCloser(strings.NewReader(of(one)))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != status || status == http.StatusOK && res.Header.Get("Cache-Control") != "no-store" ||
			status == http.StatusConflict && strings.Contains(string(raw), main["password"].(string)) {
			t.Fatalf("%d %s", res.StatusCode, raw)
		}
	}

	// a suspended tenant is refused in every mode; what belongs to no tenant is not
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+one+":suspend", map[string]any{"reason": "unpaid"})
	for _, service := range []string{"main", "reports"} {
		if p := want(app, http.StatusConflict, "POST", base+"/"+service+"/credentials", of(one)); !strings.HasSuffix(
			fmt.Sprint(p["type"]), ":tenant-suspended") {
			t.Fatalf("%s while suspended: %v", service, p)
		}
	}
	creds("main", "")
}

// dropNamed removes the databases and roles made for an app on the shared test server.
func dropNamed(t *testing.T, prefix string) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	defer admin.Close(ctx)
	for _, kind := range []struct{ list, drop, suffix string }{
		{`SELECT datname::text FROM pg_database WHERE datname LIKE $1`, "DROP DATABASE IF EXISTS ", " WITH (FORCE)"},
		{`SELECT rolname::text FROM pg_roles WHERE rolname LIKE $1`, "DROP ROLE IF EXISTS ", ""},
	} {
		rows, _ := admin.Query(ctx, kind.list, prefix+"%")
		names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, n := range names {
			if _, err := admin.Exec(ctx, kind.drop+pgx.Identifier{n}.Sanitize()+kind.suffix); err != nil {
				t.Errorf("cleanup %s: %v", n, err)
			}
		}
	}
}

// TestCeleryServiceHasNoBinding: a celery service names other services; enabling the app, also later, binds those and
// nothing for itself, and asking for its binding finds none.
func TestCeleryServiceHasNoBinding(t *testing.T) {
	srv, st, _ := setupFull(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	slug := "cl" + strings.ReplaceAll(ids.New().String()[24:], "-", "")[:8]
	queue := map[string]any{"name": "queue", "kind": "valkey", "manager": "platform"}
	manifest := func(services ...any) map[string]any {
		return map[string]any{"slug": slug, "name": "Jobs", "auth": map[string]any{"public_client": true},
			"roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}}, "default_role": "user",
			"services": services}
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, manifest(queue))
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+slug, nil)
	// added after the tenant enabled the app: the reconciler has nothing to request for it
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, manifest(queue,
		map[string]any{"name": "jobs", "kind": "celery", "broker": "queue", "results": "queue"}))
	if _, err := st.ReconcileBindings(context.Background()); err != nil {
		t.Fatal(err)
	}
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: slug, pass: sec["secret"].(string)}
	code, out := app.get("/v1/apps/" + slug + "/bindings?tenant=" + tid)
	items, _ := out["items"].([]any)
	if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["service"] != "queue" {
		t.Fatalf("bindings: %d %v", code, out)
	}
	if code, out := app.get("/v1/apps/" + slug + "/bindings/jobs?tenant=" + tid); code != http.StatusNotFound {
		t.Fatalf("the celery service's binding: %d %v", code, out)
	}
	if code, out := app.do("POST", "/v1/apps/"+slug+"/bindings/jobs/credentials", ""); code != http.StatusNotFound {
		t.Fatalf("the celery service's credentials: %d %v", code, out)
	}
}

// TestTenantBindings: members and operators see the tenant's bindings of every app and service; the text of a failure
// and the instance are the operators' alone; nobody else learns that the tenant exists.
func TestTenantBindings(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	slug := "tb" + strings.ReplaceAll(ids.New().String()[24:], "-", "")[:8]
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, map[string]any{
		"slug": slug, "name": "Two services", "auth": map[string]any{"public_client": true},
		"roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}}, "default_role": "user",
		"services": []any{map[string]any{"name": "queue", "kind": "valkey", "manager": "platform"},
			map[string]any{"name": "main", "kind": "postgres", "manager": "platform"}}})
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+slug, nil)
	// a failure whose text names a server
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, tid); err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, `UPDATE binding SET state = 'failed', error = 'connect to valkey.internal:6379',
		drift = 'user x on valkey.internal' WHERE tenant_id = $1 AND service = 'queue'`, tid)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal(err, tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	path := "/v1/tenants/" + tid + "/bindings"
	list := func(c client) string {
		var out []string
		for _, item := range c.must(http.StatusOK, "GET", path, nil)["items"].([]any) {
			b := item.(map[string]any)
			out = append(out, fmt.Sprintf("%s %s %s %v %v", b["service"], b["kind"], b["state"], b["error"], b["drift"]))
		}
		return strings.Join(out, ", ")
	}
	if got := list(alice); got != "main postgres requested <nil> <nil>, queue valkey failed <nil> <nil>" {
		t.Errorf("the owner sees %q", got)
	}
	if got := list(op); got != "main postgres requested <nil> <nil>, queue valkey failed connect to valkey.internal:6379 "+
		"user x on valkey.internal" {
		t.Errorf("an operator sees %q", got)
	}
	bob.must(http.StatusNotFound, "GET", path, nil)

	// the placement of the service "main" says no more to a member, however it is asked for
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	server := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO service_instance (id, kind, name, host, admin_user, admin_secret, status, version)
		VALUES ($1, 'postgres', $2, 'pg-7.internal', 'x', '\x01', 'active', 1)`, server, "pg-7-"+slug); err != nil {
		t.Fatal(err)
	}
	if tag, err := tx.Exec(ctx, `UPDATE binding SET state = 'failed', instance_id = $2,
		error = 'connect to database server as admin: host=pg-7.internal' WHERE tenant_id = $1 AND service = 'main'`,
		tid, server); err != nil || tag.RowsAffected() != 1 {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	placement := func(v any) string {
		p := v.(map[string]any)
		return fmt.Sprintf("%v %v %v", p["state"], p["error"], p["db_server_id"])
	}
	for name, got := range map[string]string{
		"listed":        placement(alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/placements", nil)["items"].([]any)[0]),
		"enabled again": placement(alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+slug, nil)["placement"]),
	} {
		if got != "failed <nil> <nil>" {
			t.Errorf("%s: a member sees %q", name, got)
		}
	}
	got := placement(op.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/placements", nil)["items"].([]any)[0])
	if !strings.Contains(got, "pg-7.internal") || !strings.HasSuffix(got, server.String()) {
		t.Errorf("an operator sees %q", got)
	}
	// nor does the tenant's export, which its owners download
	var tenantID, export = uuid.MustParse(tid), ids.New()
	bundle, err := store.New(pool).BuildTenantBundle(ctx, tenantID, export)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"pg-7.internal", "valkey.internal", server.String()} {
		if strings.Contains(string(bundle), secret) {
			t.Errorf("the export names %q", secret)
		}
	}
}

// TestAppListsBindingsByState: without a tenant, ?state= lists the app's bindings of every tenant in that state (what
// `matura data agent` catches up with); a state that does not exist, or no tenant and no state, is refused.
func TestAppListsBindingsByState(t *testing.T) {
	srv, _, _ := setupFull(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	slug := "bs" + strings.ReplaceAll(ids.New().String()[24:], "-", "")[:8]
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, map[string]any{"slug": slug, "name": "Jobs",
		"auth": map[string]any{"public_client": true}, "roles": []any{map[string]any{"name": "user", "permissions": []any{"a.read"}}},
		"default_role": "user", "services": []any{map[string]any{"name": "main", "kind": "postgres", "manager": "platform"}}})
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+slug, nil)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: slug, pass: sec["secret"].(string)}
	code, out := app.get("/v1/apps/" + slug + "/bindings?state=requested")
	items, _ := out["items"].([]any)
	if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["tenant_id"] != tid {
		t.Fatalf("requested: %d %v", code, out)
	}
	if code, out = app.get("/v1/apps/" + slug + "/bindings?state=retiring"); code != http.StatusOK || len(out["items"].([]any)) != 0 {
		t.Fatalf("retiring: %d %v", code, out)
	}
	if code, out = app.get("/v1/apps/" + slug + "/bindings?state=bogus"); code != http.StatusUnprocessableEntity {
		t.Fatalf("a state that does not exist: %d %v", code, out)
	}
	if code, out = app.get("/v1/apps/" + slug + "/bindings"); code != http.StatusUnprocessableEntity {
		t.Fatalf("no tenant, no state: %d %v", code, out)
	}
}
