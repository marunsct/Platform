// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
)

func exportManifestOf(secret bool) map[string]any {
	note := map[string]any{"name": "note", "column": "notebook_id", "parent": "notebook"}
	if secret {
		note["secret"] = []string{"body"}
	}
	return map[string]any{
		"slug": "xnotes", "name": "Notes",
		"auth":         map[string]any{"redirect_uris": []string{"http://localhost:9000/cb"}, "public_client": true},
		"roles":        []map[string]any{{"name": "writer", "permissions": []string{"note.write"}}},
		"default_role": "writer",
		"tenancy":      map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}},
		"data": map[string]any{"version": 1, "services": map[string]any{"main": map[string]any{
			"tables": []map[string]any{{"name": "notebook", "column": "org_id"}, note},
			"shared": []map[string]any{{"name": "settings", "reason": "the app's own settings"}},
		}}},
	}
}

// TestExportAppDataOverHTTP: an organisation's owner downloads its rows of an app's own database; the secret column
// and another organisation's rows are not in it; nobody else may; and the installation's servers are not named.
func TestExportAppDataOverHTTP(t *testing.T) {
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	srv, _, _, _ := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/xnotes", exportManifestOf(true))
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	other := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/xnotes", nil)
	bob.must(http.StatusOK, "PUT", "/v1/tenants/"+other+"/apps/xnotes", nil)
	exportPath := "/v1/tenants/" + tid + "/apps/xnotes/data-export"

	// no export login yet
	if code, _ := alice.do("POST", exportPath, nil); code != http.StatusConflict {
		t.Fatalf("no login: %d", code)
	}

	// the app's database: two organisations' rows, a secret column, and an export login that cannot read it
	su, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer su.Close(ctx)
	db := "api_export_" + strings.ReplaceAll(ids.New().String(), "-", "")[:10]
	role := db
	if _, err := su.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = su.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		_, _ = su.Exec(context.Background(), "DROP ROLE IF EXISTS "+role)
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	appdb, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer appdb.Close(ctx)
	if _, err := appdb.Exec(ctx, `
CREATE TABLE settings (k text);
CREATE TABLE notebook (id uuid PRIMARY KEY, org_id uuid NOT NULL, title text);
CREATE INDEX notebook_org ON notebook (org_id);
CREATE TABLE note (id uuid PRIMARY KEY, notebook_id uuid NOT NULL REFERENCES notebook(id), body text, title text);
CREATE INDEX note_notebook ON note (notebook_id);
INSERT INTO notebook SELECT gen_random_uuid(), o::uuid, 'nb-' || o FROM unnest(ARRAY['`+tid+`', '`+other+`']) o, generate_series(1, 3);
INSERT INTO note SELECT gen_random_uuid(), id, 'TOPSECRET-' || org_id, 'n' FROM notebook, generate_series(1, 2);
CREATE ROLE `+role+` LOGIN PASSWORD 'export-pw' NOSUPERUSER NOBYPASSRLS NOINHERIT;
GRANT USAGE ON SCHEMA public TO `+role+`;
GRANT SELECT ON notebook TO `+role+`;
GRANT SELECT (id, notebook_id, title) ON note TO `+role+`;`); err != nil {
		t.Fatal(err)
	}
	login := map[string]any{"host": u.Hostname(), "database": db, "username": role, "password": "export-pw", "sslmode": "disable"}
	port := 5432
	if p := u.Port(); p != "" {
		port, _ = strconv.Atoi(p)
	}
	login["port"] = port
	loginPath := "/admin/v1/apps/xnotes/data/main/logins/export"
	wide := op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "ci",
		"scopes": []string{"data:read", "data:write", "data-logins:write"}})["secret"].(string)
	if code, _ := withToken(t, srv, wide, "PUT", loginPath, login); code != http.StatusForbidden {
		t.Errorf("a token registering an export login: %d", code)
	}
	alice.must(http.StatusForbidden, "PUT", loginPath, login)
	if got := op.must(http.StatusOK, "PUT", loginPath, login); got["purpose"] != "export" {
		t.Fatalf("register: %v", got)
	}
	// untested: still not used
	if code, _ := alice.do("POST", exportPath, nil); code != http.StatusConflict {
		t.Fatalf("untested login: %d", code)
	}
	res := op.must(http.StatusOK, "POST", loginPath+"/test", nil)
	if res["result"].(map[string]any)["ok"] != true {
		t.Fatalf("test: %v", res)
	}

	// tested, and nobody approved the map
	if code, out := alice.do("POST", exportPath, nil); code != http.StatusConflict || problemType(out) != "export-unapproved" {
		t.Fatalf("a map nobody approved: %d %v", code, out)
	}
	approveMap(op, "xnotes")

	get := func(c client, path string) (int, string, []byte) {
		code, typ, body := rawBody(t, c, "POST", path)
		return code, typ, []byte(body)
	}
	code, typ, body := get(alice, exportPath)
	if code != http.StatusOK || typ != "application/zip" {
		t.Fatalf("export: %d %s %s", code, typ, body)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	if len(files) != 3 || strings.Count(files["public.notebook.ndjson"], "\n") != 3 || strings.Count(files["public.note.ndjson"], "\n") != 6 {
		t.Fatalf("files: %v", files)
	}
	var man struct {
		TenantID string `json:"tenant_id"`
		Tables   []struct {
			Table  string `json:"table"`
			Rows   int    `json:"rows"`
			SHA256 string `json:"sha256"`
		} `json:"tables"`
	}
	if err := json.Unmarshal([]byte(files["manifest.json"]), &man); err != nil || man.TenantID != tid || len(man.Tables) != 2 ||
		man.Tables[0].Rows+man.Tables[1].Rows != 9 || !strings.HasPrefix(man.Tables[0].SHA256, "sha256:") {
		t.Fatalf("manifest: %v %s", err, files["manifest.json"])
	}
	for name, f := range files {
		if strings.Contains(f, "TOPSECRET") || strings.Contains(f, other) {
			t.Errorf("%s holds a secret or another organisation's row", name)
		}
	}
	// the organisation's log says so; and what the app's database said is not in an answer
	if code, out := alice.do("GET", "/v1/tenants/"+tid+"/audit", nil); code != http.StatusOK ||
		!strings.Contains(toJSON(out), "app.data.exported") {
		t.Errorf("audit: %d %v", code, out)
	}

	// others: another organisation's owner, an operator with no way in, a token, a person with no business
	bobPath := "/v1/tenants/" + tid + "/apps/xnotes/data-export"
	if code, _, _ := get(bob, bobPath); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("another organisation's owner: %d", code)
	}
	if code, _ := withToken(t, srv, wide, "POST", "/admin/v1/tenants/"+tid+"/apps/xnotes/data-export", nil); code != http.StatusForbidden {
		t.Errorf("a token: %d", code)
	}
	if code, _, _ := get(alice, "/admin/v1/tenants/"+tid+"/apps/xnotes/data-export"); code != http.StatusForbidden {
		t.Errorf("an owner on the operator's route: %d", code)
	}
	if code, typ, _ := get(op, "/admin/v1/tenants/"+tid+"/apps/xnotes/data-export"); code != http.StatusOK || typ != "application/zip" {
		t.Errorf("operator's route: %d %s", code, typ)
	}
	if code, _, _ := get(alice, "/v1/tenants/"+tid+"/apps/nosuch/data-export"); code != http.StatusNotFound {
		t.Errorf("an app that is not used: %d", code)
	}

	// an app that exports for itself: the person is sent there, and nothing is read
	linked := exportManifestOf(true)
	linked["data"].(map[string]any)["services"].(map[string]any)["main"].(map[string]any)["app_export"] = "https://notes.example/export"
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/xnotes", linked)
	out := alice.must(http.StatusOK, "POST", exportPath, nil)
	if out["link"] != "https://notes.example/export" {
		t.Fatalf("linked: %v", out)
	}

	// the login can read the secret column? then the secret is still not in the file (never in the statement)
	if _, err := appdb.Exec(ctx, `GRANT SELECT (body) ON note TO `+role); err != nil {
		t.Fatal(err)
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/xnotes", exportManifestOf(true))
	approveMap(op, "xnotes")
	_, _, body = get(alice, exportPath)
	zr, _ = zip.NewReader(bytes.NewReader(body), int64(len(body)))
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		if strings.Contains(string(b), "TOPSECRET") {
			t.Errorf("%s holds the secret column", f.Name)
		}
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// approveMap approves the app's map of the service main as it is now.
func approveMap(op client, app string) {
	op.t.Helper()
	data := op.must(http.StatusOK, "GET", "/admin/v1/apps/"+app+"/data", nil)
	hash := data["services"].([]any)[0].(map[string]any)["hash"].(string)
	op.must(http.StatusOK, "POST", "/admin/v1/apps/"+app+"/data/main:approve", map[string]any{"map_hash": hash})
}

// exportWorld is an app with a database of its own that holds rows of two organisations, and a third that uses the
// app and has none. The export login is registered, tested and may read everything; no map is approved.
type exportWorld struct {
	op, alice, bob, carol client
	acme, globex, empty   string
	app                   *pgx.Conn // the app's own database
	matura                *pgxpool.Pool
	manifest              map[string]any
}

// mp is the map in the manifest, for a test to change.
func (w *exportWorld) mp() map[string]any {
	return w.manifest["data"].(map[string]any)["services"].(map[string]any)["main"].(map[string]any)
}

func (w *exportWorld) apply() {
	w.op.t.Helper()
	w.op.must(http.StatusOK, "PUT", "/admin/v1/apps/xnotes", w.manifest)
}

func newExportWorld(t *testing.T) *exportWorld {
	t.Helper()
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	srv, _, _, pool := setupPool(t)
	w := &exportWorld{matura: pool, op: client{t: t, srv: srv, user: ids.New(), op: true}, alice: client{t: t, srv: srv, user: ids.New()},
		bob: client{t: t, srv: srv, user: ids.New()}, carol: client{t: t, srv: srv, user: ids.New()}}
	w.manifest = exportManifestOf(false)
	w.mp()["tables"] = []map[string]any{{"name": "notebook", "column": "org_id"}}
	w.apply()
	for _, o := range []struct {
		c    client
		slug string
		id   *string
	}{{w.alice, "acme", &w.acme}, {w.bob, "globex", &w.globex}, {w.carol, "initech", &w.empty}} {
		*o.id = o.c.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": o.slug, "name": o.slug})["id"].(string)
		o.c.must(http.StatusOK, "PUT", "/v1/tenants/"+*o.id+"/apps/xnotes", nil)
	}
	su, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { su.Close(context.Background()) })
	db := "api_export_" + strings.ReplaceAll(ids.New().String(), "-", "")[:10]
	if _, err := su.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = su.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		_, _ = su.Exec(context.Background(), "DROP ROLE IF EXISTS "+db)
	})
	u, _ := url.Parse(admin)
	u.Path = "/" + db
	if w.app, err = pgx.Connect(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.app.Close(context.Background()) })
	if _, err := w.app.Exec(ctx, `
CREATE TABLE settings (k text);
CREATE TABLE notebook (id uuid PRIMARY KEY, org_id uuid NOT NULL, assigned_org uuid NOT NULL, title text);
CREATE INDEX notebook_org ON notebook (org_id);
CREATE INDEX notebook_assigned ON notebook (assigned_org);
INSERT INTO notebook SELECT gen_random_uuid(), '`+w.acme+`', '`+w.acme+`', 'of acme' FROM generate_series(1, 3);
INSERT INTO notebook SELECT gen_random_uuid(), '`+w.globex+`', '`+w.acme+`', 'of globex' FROM generate_series(1, 4);
CREATE ROLE `+db+` LOGIN PASSWORD 'export-pw' NOSUPERUSER NOBYPASSRLS NOINHERIT;
GRANT USAGE ON SCHEMA public TO `+db+`;
GRANT SELECT ON notebook TO `+db+`;`); err != nil {
		t.Fatal(err)
	}
	port := 5432
	if p := u.Port(); p != "" {
		port, _ = strconv.Atoi(p)
	}
	path := "/admin/v1/apps/xnotes/data/main/logins/export"
	w.op.must(http.StatusOK, "PUT", path, map[string]any{"host": u.Hostname(), "port": port, "database": db,
		"username": db, "password": "export-pw", "sslmode": "disable"})
	if res := w.op.must(http.StatusOK, "POST", path+"/test", nil); res["result"].(map[string]any)["ok"] != true {
		t.Fatalf("test: %v", res)
	}
	return w
}

// export asks for an organisation's export by its own route.
func (w *exportWorld) export(c client, tid string) (int, http.Header, []byte) {
	return c.raw("POST", "/v1/tenants/"+tid+"/apps/xnotes/data-export", nil)
}

// refused checks that a call answered the problem and nothing else, and that the organisation's log says so.
func (w *exportWorld) refused(c client, tid, name string, status int, code string) {
	w.op.t.Helper()
	got, head, body := w.export(c, tid)
	if got != status || !strings.Contains(string(body), code) || bytes.Contains(body, []byte("PK")) ||
		!strings.HasPrefix(head.Get("Content-Type"), "application/problem+json") {
		w.op.t.Fatalf("%s: %d %v %q, want %d %s", name, got, head, body, status, code)
	}
	log := toJSON(c.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/audit", nil))
	if !strings.Contains(log, "app.data.export_refused") || !strings.Contains(log, `"`+code+`"`) {
		w.op.t.Errorf("%s: the log does not have the refusal: %s", name, log)
	}
}

// TestDataExportNeedsTheApprovedMap: the map says whose rows are whose, so an export reads by no map but the one an
// operator approved, on the organisation's route and on the operator's.
func TestDataExportNeedsTheApprovedMap(t *testing.T) {
	w := newExportWorld(t)
	adminPath := "/admin/v1/tenants/" + w.acme + "/apps/xnotes/data-export"
	w.refused(w.alice, w.acme, "never approved", http.StatusConflict, "export-unapproved")
	approveMap(w.op, "xnotes")
	if code, head, _ := w.export(w.alice, w.acme); code != http.StatusOK || head.Get("Content-Type") != "application/zip" {
		t.Fatalf("approved: %d %v", code, head)
	}

	// a map with another column, which names acme on globex's rows
	w.mp()["tables"] = []map[string]any{{"name": "notebook", "column": "assigned_org"}}
	w.apply()
	w.refused(w.alice, w.acme, "changed", http.StatusConflict, "export-unapproved")
	if code, _, body := w.op.raw("POST", adminPath, nil); code != http.StatusConflict || !strings.Contains(string(body), "export-unapproved") {
		t.Fatalf("changed, the operator's route: %d %s", code, body)
	}

	w.mp()["tables"] = []map[string]any{{"name": "notebook", "column": "org_id"}}
	w.apply()
	approveMap(w.op, "xnotes")
	if code, head, _ := w.export(w.alice, w.acme); code != http.StatusOK || head.Get("Content-Type") != "application/zip" {
		t.Fatalf("approved again: %d %v", code, head)
	}
	if code, _, _ := w.op.raw("POST", adminPath, nil); code != http.StatusOK {
		t.Fatalf("approved again, the operator's route: %d", code)
	}
}

// TestDataExportUnproven: policies that hide the rows from the login end the export; they are not "no rows".
func TestDataExportUnproven(t *testing.T) {
	w := newExportWorld(t)
	approveMap(w.op, "xnotes")
	if _, err := w.app.Exec(context.Background(), `
ALTER TABLE notebook ENABLE ROW LEVEL SECURITY; ALTER TABLE notebook FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant ON notebook USING (org_id = nullif(current_setting('app.tenant', true), '')::uuid);`); err != nil {
		t.Fatal(err)
	}
	w.refused(w.alice, w.acme, "hidden rows", http.StatusBadGateway, "export-unproven")
	log := toJSON(w.alice.must(http.StatusOK, "GET", "/v1/tenants/"+w.acme+"/audit", nil))
	if strings.Contains(log, "app.data.exported") {
		t.Error("the log says the data was exported")
	}
}

// TestDataExportEmpty: an organisation with no rows is told so, in JSON; one whose rows are kept in storage of its own
// is not, because the registered login may not reach them.
func TestDataExportEmpty(t *testing.T) {
	w := newExportWorld(t)
	approveMap(w.op, "xnotes")
	code, head, body := w.export(w.carol, w.empty)
	var out struct {
		Format, Detail string
		Empty          bool
		Manifest       struct {
			Empty  bool
			Totals struct{ Rows int }
		}
	}
	if err := json.Unmarshal(body, &out); err != nil || code != http.StatusOK || !out.Empty || !out.Manifest.Empty ||
		out.Format != "matura.app-export/v1" || !strings.HasPrefix(head.Get("Content-Type"), "application/json") ||
		head.Get("Cache-Control") != "no-store" {
		t.Fatalf("empty: %d %v %s %v", code, head, body, err)
	}
	if s := string(body); strings.Contains(s, w.acme) || strings.Contains(s, w.globex) {
		t.Errorf("the answer names another organisation: %s", s)
	}
	if log := toJSON(w.carol.must(http.StatusOK, "GET", "/v1/tenants/"+w.empty+"/audit", nil)); !strings.Contains(log, "app.data.exported") {
		t.Errorf("the log does not have the export: %s", log)
	}

	execAsOperator(t, w.matura, `UPDATE binding SET mode = 'database' WHERE tenant_id = $1`, w.empty)
	w.refused(w.carol, w.empty, "storage of its own", http.StatusBadGateway, "export-unproven")
}

// TestDataExportChunkedEmptyBody: a client that streams sends no length, even for nothing.
func TestDataExportChunkedEmptyBody(t *testing.T) {
	w := newExportWorld(t)
	approveMap(w.op, "xnotes")
	req, _ := http.NewRequest("POST", w.alice.srv.URL+"/v1/tenants/"+w.acme+"/apps/xnotes/data-export", io.MultiReader())
	req.Header.Set("X-Matura-Dev-User", w.alice.user.String())
	req.Header.Set("X-Matura-Dev-Email", w.alice.user.String()[24:]+"@example.test")
	req.ContentLength = -1
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Errorf("data-export with an empty chunked body: %d %s", res.StatusCode, b)
	}
}
