// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/conformance/evidence"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
)

// The data map's lifecycle over HTTP (ADR 0012 §7.2, W6): who may register a login, approve a map, ask for a count, and
// what an organisation may read of it.

var dataNotesManifest = map[string]any{
	"slug": "dnotes", "name": "Notes",
	"auth":         map[string]any{"redirect_uris": []string{"http://localhost:9000/cb"}, "public_client": true},
	"roles":        []map[string]any{{"name": "writer", "permissions": []string{"note.write"}}},
	"default_role": "writer",
	"tenancy":      map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}},
	"data": map[string]any{"version": 1, "services": map[string]any{"main": map[string]any{
		"tables": []map[string]any{{"name": "notebook", "column": "org_id"},
			{"name": "note", "column": "notebook_id", "parent": "notebook"}},
		"shared": []map[string]any{{"name": "settings", "reason": "the app's own settings"}},
		"files":  []map[string]any{{"root": "workspaces", "layout": "folder-per-row", "table": "notebook", "column": "id"}},
	}}, "outside": []map[string]any{{"what": "Traces sent to the tracing tool", "who": "customer"}}},
}

var checkLogin = map[string]any{"host": "127.0.0.1", "port": 1, "database": "notes", "username": "matura_check",
	"password": "pw-never-shown", "sslmode": "disable"}

func rawBody(t *testing.T, c client, method, path string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(method, c.srv.URL+path, nil)
	req.Header.Set("X-Matura-Dev-User", c.user.String())
	req.Header.Set("X-Matura-Dev-Email", c.user.String()[24:]+"@example.test")
	if c.op {
		req.Header.Set("X-Matura-Dev-Operator", "true")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("Content-Type"), string(b)
}

func execAsOperator(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDataLoginsApprovalsAndRunsOverHTTP(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/dnotes", dataNotesManifest)
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	other := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/dnotes", nil)
	bob.must(http.StatusOK, "PUT", "/v1/tenants/"+other+"/apps/dnotes", nil)

	// an operator's token with the new scopes, and one without
	tokenOf := func(scopes ...string) string {
		out := op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "ci", "scopes": scopes})
		return out["secret"].(string)
	}
	wide := tokenOf("data:read", "data:write", "data-logins:write")
	narrow := tokenOf("readiness:read")

	// the map, as declared, with its hash and no approval
	info := op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/data", nil)
	svc := info["services"].([]any)[0].(map[string]any)
	hash := svc["hash"].(string)
	if info["declared"] != true || svc["approved"] != false || svc["approval"] != nil || svc["delete_by"] != "app" ||
		svc["tables"] != 2.0 || !strings.HasPrefix(hash, "sha256:") || len(svc["logins"].([]any)) != 0 {
		t.Fatalf("data: %v", info)
	}
	alice.must(http.StatusForbidden, "GET", "/admin/v1/apps/dnotes/data", nil)
	if code, _ := withToken(t, srv, narrow, "GET", "/admin/v1/apps/dnotes/data", nil); code != http.StatusForbidden {
		t.Errorf("a token without data:read: %d", code)
	}
	if code, out := withToken(t, srv, wide, "GET", "/admin/v1/apps/dnotes/data", nil); code != http.StatusOK || out["declared"] != true {
		t.Errorf("a token with data:read: %d %v", code, out)
	}

	// the statements for a least-privilege login, as text
	code, typ, text := rawBody(t, op, "GET", "/admin/v1/apps/dnotes/data/main/grants?role=matura_check")
	if code != http.StatusOK || !strings.HasPrefix(typ, "text/plain") || !strings.Contains(text, `CREATE ROLE "matura_check"`) ||
		!strings.Contains(text, `GRANT SELECT ("id", "org_id") ON TABLE "public"."notebook"`) {
		t.Fatalf("grants: %d %s %s", code, typ, text)
	}
	op.must(http.StatusUnprocessableEntity, "GET", "/admin/v1/apps/dnotes/data/main/grants", nil)
	op.must(http.StatusUnprocessableEntity, "GET", "/admin/v1/apps/dnotes/data/main/grants?role=a%22b", nil)
	op.must(http.StatusUnprocessableEntity, "GET", "/admin/v1/apps/dnotes/data/main/grants?role=x&purpose=export", nil)
	op.must(http.StatusUnprocessableEntity, "GET", "/admin/v1/apps/dnotes/data/other/grants?role=x", nil)

	// approving is a person's: not an organisation's owner, not a token (not even one with every scope)
	alice.must(http.StatusForbidden, "POST", "/admin/v1/apps/dnotes/data/main:approve", map[string]any{"map_hash": hash})
	if code, out := withToken(t, srv, wide, "POST", "/admin/v1/apps/dnotes/data/main:approve",
		map[string]any{"map_hash": hash}); code != http.StatusForbidden || out["type"] != "urn:matura:problem:operator-token-scope" {
		t.Errorf("a token approving: %d %v", code, out)
	}
	op.must(http.StatusUnprocessableEntity, "POST", "/admin/v1/apps/dnotes/data/main:approve", map[string]any{})
	op.must(http.StatusConflict, "POST", "/admin/v1/apps/dnotes/data/main:approve", map[string]any{"map_hash": "sha256:old"})
	op.must(http.StatusNotFound, "POST", "/admin/v1/apps/dnotes/data/main:other", map[string]any{"map_hash": hash})
	appr := op.must(http.StatusOK, "POST", "/admin/v1/apps/dnotes/data/main:approve", map[string]any{"map_hash": hash})
	if appr["map_hash"] != hash || appr["approved_by"] != op.user.String() {
		t.Fatalf("approval: %v", appr)
	}

	// a check login: a token with data-logins:write may register it; the password is never returned
	login := "/admin/v1/apps/dnotes/data/main/logins/check"
	if code, _ := withToken(t, srv, narrow, "PUT", login, checkLogin); code != http.StatusForbidden {
		t.Errorf("a token without the scope registering: %d", code)
	}
	// review M7: service-instances:write no longer reaches it
	if code, _ := withToken(t, srv, tokenOf("service-instances:write"), "PUT", login, checkLogin); code != http.StatusForbidden {
		t.Errorf("a token with service-instances:write registering: %d", code)
	}
	alice.must(http.StatusForbidden, "PUT", login, checkLogin)
	code, got := withToken(t, srv, wide, "PUT", login, checkLogin)
	if code != http.StatusOK || got["status"] != "untested" || got["purpose"] != "check" || got["secret_fingerprint"] == "" {
		t.Fatalf("register: %d %v", code, got)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "pw-never-shown") {
		t.Fatalf("the password is shown: %s", raw)
	}
	bad := map[string]any{}
	for k, v := range checkLogin {
		bad[k] = v
	}
	bad["host"] = "169.254.169.254"
	op.must(http.StatusUnprocessableEntity, "PUT", login, bad)
	op.must(http.StatusBadRequest, "PUT", login, map[string]any{"host": "x", "extra": 1})
	op.must(http.StatusNotFound, "PUT", "/admin/v1/apps/nosuch/data/main/logins/check", checkLogin)
	op.must(http.StatusUnprocessableEntity, "PUT", "/admin/v1/apps/dnotes/data/files/logins/check", checkLogin)
	// the test connects: nothing listens on port 1, so it says so by a code
	res := op.must(http.StatusOK, "POST", login+"/test", nil)
	r := res["result"].(map[string]any)
	if r["ok"] != false || r["connected"] != false || len(r["codes"].([]any)) != 1 || r["codes"].([]any)[0] != "unreachable" ||
		res["login"].(map[string]any)["status"] != "failing" {
		t.Fatalf("test: %v", res)
	}
	if raw, _ := json.Marshal(res); strings.Contains(string(raw), "refused") && strings.Contains(string(raw), "dial") {
		t.Fatalf("the test shows a server's own text: %s", raw)
	}
	// review M7: the test opens a connection to the registered address, so it is spaced: not a quick network scanner
	if code, out := op.do("POST", login+"/test", nil); code != http.StatusTooManyRequests {
		t.Fatalf("a second test at once: %d %v", code, out)
	}

	// a login that can delete is a person's own decision: refused to every token
	del := "/admin/v1/apps/dnotes/data/main/logins/delete"
	for _, m := range []string{"PUT", "DELETE"} {
		if code, out := withToken(t, srv, wide, m, del, checkLogin); code != http.StatusForbidden ||
			out["type"] != "urn:matura:problem:operator-token-scope" {
			t.Errorf("a token %s a delete login: %d %v", m, code, out)
		}
	}
	if code, _ := withToken(t, srv, wide, "POST", del+"/test", nil); code != http.StatusForbidden {
		t.Errorf("a token testing a delete login: %d", code)
	}
	alice.must(http.StatusForbidden, "PUT", del, checkLogin)
	got = op.must(http.StatusOK, "PUT", del, checkLogin)
	if got["purpose"] != "delete" {
		t.Fatalf("delete login: %v", got)
	}
	op.must(http.StatusNoContent, "DELETE", del, nil)
	op.must(http.StatusNotFound, "DELETE", del, nil)

	// the overview lists the login without its secret
	info = op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/data", nil)
	logins := info["services"].([]any)[0].(map[string]any)["logins"].([]any)
	if len(logins) != 1 || logins[0].(map[string]any)["host"] != "127.0.0.1" || logins[0].(map[string]any)["secret"] != nil ||
		info["services"].([]any)[0].(map[string]any)["approved"] != true {
		t.Fatalf("overview: %v", info)
	}

	// a plan or a check is asked for by a token with data:write, and only those
	runs := "/admin/v1/tenants/" + tid + "/apps/dnotes/bindings/main/data-runs"
	if code, _ := withToken(t, srv, narrow, "POST", runs, map[string]any{"kind": "plan"}); code != http.StatusForbidden {
		t.Errorf("a token without data:write: %d", code)
	}
	if code, _ := withToken(t, srv, tokenOf("data:read"), "POST", runs, map[string]any{"kind": "plan"}); code != http.StatusForbidden {
		t.Errorf("a token with data:read only: %d", code)
	}
	alice.must(http.StatusForbidden, "POST", runs, map[string]any{"kind": "plan"})
	for _, kind := range []string{"delete", "", "export"} {
		if code, _ := withToken(t, srv, wide, "POST", runs, map[string]any{"kind": kind}); code != http.StatusUnprocessableEntity {
			t.Errorf("kind %q: %d, want 422", kind, code)
		}
	}
	code, run := withToken(t, srv, wide, "POST", runs, map[string]any{"kind": "check"})
	if code != http.StatusAccepted || run["state"] != "queued" || run["kind"] != "check" || run["runner"] != "matura" ||
		run["tenant_id"] != tid || run["report"] != nil {
		t.Fatalf("queued: %d %v", code, run)
	}
	if code, again := withToken(t, srv, wide, "POST", runs, map[string]any{"kind": "check"}); code != http.StatusAccepted ||
		again["id"] != run["id"] {
		t.Errorf("asked twice: %d %v", code, again)
	}
	list := op.must(http.StatusOK, "GET", runs, nil)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["id"] != run["id"] {
		t.Fatalf("list: %v", list)
	}
	if code, out := withToken(t, srv, wide, "GET", "/admin/v1/data-runs?state=queued&kind=check&app=dnotes", nil); code != http.StatusOK ||
		len(out["items"].([]any)) != 1 {
		t.Errorf("all runs: %d %v", code, out)
	}
	if code, out := withToken(t, srv, wide, "GET", "/admin/v1/data-runs?held=true", nil); code != http.StatusOK ||
		len(out["items"].([]any)) != 0 {
		t.Errorf("held runs: %d %v", code, out)
	}
	one := op.must(http.StatusOK, "GET", "/admin/v1/data-runs/"+run["id"].(string), nil)
	if one["id"] != run["id"] {
		t.Fatalf("one run: %v", one)
	}
	op.must(http.StatusNotFound, "GET", "/admin/v1/data-runs/"+ids.New().String(), nil)
	op.must(http.StatusNotFound, "GET", "/admin/v1/data-runs/nonsense", nil)
	// a service without a login cannot be counted
	op.must(http.StatusNotFound, "POST", "/admin/v1/tenants/"+tid+"/apps/dnotes/bindings/nosuch/data-runs",
		map[string]any{"kind": "plan"})
	// review M3: the organisation's admins are told that Matura counts once a tested check login is registered
	if line := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data", nil)["services"].([]any)[0].(map[string]any); line["checked"] != false {
		t.Fatalf("a login that failed its test counts as checked: %v", line)
	}
	execAsOperator(t, pool, `UPDATE app_data_login SET status = 'ok'`)
	if line := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data", nil)["services"].([]any)[0].(map[string]any); line["checked"] != true {
		t.Fatalf("a tested login is not shown as checked: %v", line)
	}
	op.must(http.StatusNoContent, "DELETE", login, nil)
	op.must(http.StatusConflict, "POST", runs, map[string]any{"kind": "plan"})
	op.must(http.StatusNotFound, "DELETE", login, nil)

	// the organisation's admins read what the app holds and who deletes it; nobody else does, and no server is named
	execAsOperator(t, pool, `UPDATE data_run SET state = 'succeeded', result = 'verified', finished_at = now(),
		operator_detail = '{"error": "dial tcp 10.0.0.9:5432: refused"}', report = '{"format": "matura.data.report/v1"}'
		WHERE id = $1`, run["id"])
	data := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data", nil)
	line := data["services"].([]any)[0].(map[string]any)
	if data["declared"] != true || line["delete_by"] != "app" || line["tables"] != 2.0 || line["checked"] != false ||
		line["files"].([]any)[0] != "workspaces" || data["outside"].([]any)[0].(map[string]any)["who"] != "customer" {
		t.Fatalf("what the app holds: %v", data)
	}
	if raw, _ := json.Marshal(data); strings.Contains(string(raw), "127.0.0.1") || strings.Contains(string(raw), "matura_check") {
		t.Fatalf("the organisation is shown a login: %s", raw)
	}
	// how the app keeps organisations apart: door only until a run of the kit for this manifest is recorded, then
	// verified by probes; the organisation is told the date and what is not covered, never the build
	if iso, _ := data["isolation"].(map[string]any); iso["level"] != "door_only" || iso["label"] != "Door only" ||
		len(iso["not_covered"].([]any)) == 0 || iso["checked_at"] != nil {
		t.Fatalf("the isolation line without evidence: %v", data["isolation"])
	}
	level := op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/isolation", nil)["level"].(map[string]any)
	manifestHash := level["manifest_hash"].(string)
	if level["level"] != "door_only" || level["probes"].(map[string]any)["status"] != "none" {
		t.Fatalf("the operator's level: %v", level)
	}
	record := func(readOther string, passed, skipped int) {
		t.Helper()
		op.must(http.StatusCreated, "POST", "/admin/v1/evidence", map[string]any{"kind": "app-conformance", "passed": true,
			"details": map[string]any{"app": "dnotes", "manifest_hash": "sha256:" + strings.Repeat("e", 64), "registered_hash": manifestHash,
				"kit_version": evidence.LevelKitVersion, "build": "build-secret-7", "time": time.Now().UTC().Format(time.RFC3339),
				"checks": []map[string]any{{"id": "isolation/notebook/list-other", "status": "pass"},
					{"id": "isolation/notebook/read-other", "status": readOther}}, "passed": passed, "failed": 0, "skipped": skipped,
				"coverage": map[string]any{"isolation": map[string]any{"passed": passed, "failed": 0, "skipped": skipped}}}})
	}
	// a run that never asked for a record by id does not count: the operator is told what to declare, the organisation
	// only why
	record("skipped", 1, 1)
	level = op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/isolation", nil)["level"].(map[string]any)
	if fix, _ := level["probes"].(map[string]any)["fix"].(string); level["level"] != "door_only" ||
		level["probes"].(map[string]any)["status"] != "incomplete" || !strings.Contains(fix, "read endpoint") {
		t.Fatalf("the operator's level after a run without records asked for by id: %v", level)
	}
	data = alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data", nil)
	if raw, _ := json.Marshal(data["isolation"]); !strings.Contains(string(raw), "by id (notebook)") ||
		strings.Contains(string(raw), "read endpoint") {
		t.Fatalf("the organisation's level after that run: %s", raw)
	}
	record("pass", 2, 0)
	level = op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/isolation", nil)["level"].(map[string]any)
	if level["level"] != "verified_by_probes" || level["probes"].(map[string]any)["build"] != "build-secret-7" {
		t.Fatalf("the operator's level after a run: %v", level)
	}
	data = alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data", nil)
	if iso, _ := data["isolation"].(map[string]any); iso["level"] != "verified_by_probes" || iso["probes"] != true ||
		iso["checked_at"] == nil || !strings.Contains(iso["line"].(string), "in 1 kind of record") {
		t.Fatalf("the isolation line with evidence: %v", data["isolation"])
	}
	if raw, _ := json.Marshal(data); strings.Contains(string(raw), "build-secret-7") || strings.Contains(string(raw), "sha256") {
		t.Fatalf("the organisation is shown the operator's detail: %s", raw)
	}
	bob.must(http.StatusNotFound, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data", nil)
	bob.must(http.StatusNotFound, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data/runs/"+run["id"].(string), nil)
	bobData := bob.must(http.StatusOK, "GET", "/v1/tenants/"+other+"/apps/dnotes/data", nil)
	if bobData["services"].([]any)[0].(map[string]any)["last_check"] != nil {
		t.Fatalf("another organisation's count: %v", bobData)
	}
	bob.must(http.StatusNotFound, "GET", "/v1/tenants/"+other+"/apps/dnotes/data/runs/"+run["id"].(string), nil) // not its run
	mine := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data/runs/"+run["id"].(string), nil)
	if mine["result"] != "verified" || mine["operator_detail"] != nil || mine["actor"] != nil || mine["report"] == nil {
		t.Fatalf("the organisation's report: %v", mine)
	}
	if full := op.must(http.StatusOK, "GET", "/admin/v1/data-runs/"+run["id"].(string), nil); full["operator_detail"] == nil ||
		full["actor"] == nil {
		t.Fatalf("the operator's report: %v", full)
	}
	// the binding list carries the latest count; the organisation's copy of it names no server
	bl := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/bindings", nil)["items"].([]any)[0].(map[string]any)
	if bl["data_check"].(map[string]any)["result"] != "verified" {
		t.Fatalf("binding: %v", bl)
	}
	// an app that declared nothing says so
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/plain", map[string]any{"slug": "plain", "name": "Plain",
		"auth":  map[string]any{"redirect_uris": []string{"http://localhost:9000/cb"}, "public_client": true},
		"roles": []map[string]any{{"name": "u", "permissions": []string{"a.b"}}}, "default_role": "u",
		"tenancy": map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}}})
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/plain", nil)
	if p := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/plain/data", nil); p["declared"] != false ||
		len(p["services"].([]any)) != 0 {
		t.Fatalf("an app with no map: %v", p)
	}
	op.must(http.StatusOK, "GET", "/admin/v1/apps/plain/data", nil)
}

// An app's :deleted may carry its own account of what it deleted, which is checked; with a check login registered the
// claim does not finish the binding, and without one it does, as before; the placement route says the same.
func TestDeletedWithAReportAndTheHold(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/dnotes", dataNotesManifest)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/dnotes/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: "dnotes", pass: sec["secret"].(string)}
	plainSec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	plain := appClient{t: t, srv: srv, clientID: "notes", pass: plainSec["secret"].(string)}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/dnotes", nil)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/notes", nil)
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/dnotes/data/main/logins/check", checkLogin)

	op.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+tid+"?grace_days=0", nil)
	purger := &lifecycle.Purger{Store: st}
	if _, _, err := purger.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	of := `{"tenant":"` + tid + `"`
	// the report is checked: whole numbers, keys of the allowed shape, nothing else
	for _, bad := range []string{`,"report":{"counts":{"notes":"12"}}}`, `,"report":{"counts":{"notes":-1}}}`,
		`,"report":{"counts":{"Notes":1}}}`, `,"report":{"counts":{"notes":1},"free":"text"}}`, `,"report":[1]}`} {
		if code, out := app.do("POST", "/v1/apps/dnotes/bindings/main:deleted", of+bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", bad, code, out)
		}
	}
	// and it goes with :deleted only
	if code, _ := app.do("POST", "/v1/apps/dnotes/bindings/main:ready", of+`,"report":{"counts":{}}}`); code != http.StatusUnprocessableEntity {
		t.Errorf("a report with :ready: %d", code)
	}
	// a check login is registered: the claim is recorded and the binding stays retiring
	code, b := app.do("POST", "/v1/apps/dnotes/bindings/main:deleted", of+`,"report":{"counts":{"notes":12,"projects":3}}}`)
	if code != http.StatusOK || b["state"] != "retiring" || b["waiting_for"] != "matura" ||
		!strings.Contains(b["waiting"].(string), "counting") {
		t.Fatalf("the claim: %d %v", code, b)
	}
	// the app's words are kept as its own, in the claim run
	var report string
	asOperator(t, pool, `SELECT report::text FROM data_run WHERE tenant_id = $1 AND kind = 'claim'`, []any{tid}, &report)
	if !strings.Contains(report, `"notes": 12`) || !strings.Contains(report, `"app_report"`) {
		t.Fatalf("claim report: %s", report)
	}
	// the app with no map or login is finished at once; so is the placement route's claim
	code, b = plain.do("POST", "/v1/apps/notes/bindings/main:deleted", of+`,"report":{"counts":{"notes":1}}}`)
	if code != http.StatusOK || b["state"] != "deleted" {
		t.Fatalf("no map: %d %v", code, b)
	}
	if code, _ := plain.do("POST", "/v1/apps/notes/placements/"+tid+":deleted", `{"report":{"counts":{"x":"1"}}}`); code != http.StatusUnprocessableEntity {
		t.Errorf("placement report: %d", code)
	}
	if code, p := plain.do("POST", "/v1/apps/notes/placements/"+tid+":deleted", `{"report":{"counts":{"x":1}}}`); code != http.StatusOK ||
		p["state"] != "deleted" {
		t.Errorf("placement claim: %d %v", code, p)
	}

	// review H4, M7: while the deletion depends on the check login, a token cannot remove it, and a person needs a reason
	tokenOf := func(scopes ...string) string {
		return op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "ci",
			"scopes": scopes})["secret"].(string)
	}
	logins := tokenOf("data-logins:write", "service-instances:write")
	if code, out := withToken(t, srv, logins, "DELETE", "/admin/v1/apps/dnotes/data/main/logins/check", nil); code != http.StatusConflict ||
		out["type"] != "urn:matura:problem:data-held" {
		t.Fatalf("a token removed the login a deletion depends on: %d %v", code, out)
	}
	op.must(http.StatusConflict, "DELETE", "/admin/v1/apps/dnotes/data/main/logins/check", nil)

	// the operator's word while a check disagrees: refused with what was counted; with a reason, accepted
	vouch := "/admin/v1/tenants/" + tid + "/apps/dnotes/bindings/main:data-deleted"
	mapHash := op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/data", nil)["services"].([]any)[0].(map[string]any)["hash"]
	execAsOperator(t, pool, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, result, runner,
			actor, counted, remaining, report, started_at, finished_at, map_hash)
		SELECT gen_random_uuid(), tenant_id, app_id, service, id, 'check', 'succeeded', 'rows_remain', 'matura', '{}', 6, 6,
			'{"format":"matura.data.report/v1","kind":"check","result":"rows_remain","totals":{"remaining":6},
				"tables":[{"table":"public.notebook","remaining":3},{"table":"public.note","remaining":3}]}',
			now(), now(), $2 FROM binding WHERE tenant_id = $1 AND service = 'main' AND app_id = (SELECT id FROM app WHERE slug = 'dnotes')`,
		tid, mapHash)
	code, out := op.do("POST", vouch, nil)
	if code != http.StatusConflict || out["type"] != "urn:matura:problem:data-held" || out["result"] != "rows_remain" ||
		out["tables_with_rows"] != 2.0 || out["run_id"] == nil || out["totals"].(map[string]any)["remaining"] != 6.0 {
		t.Fatalf("held: %d %v", code, out)
	}
	op.must(http.StatusUnprocessableEntity, "POST", vouch, map[string]any{"override_hold": true, "reason": "short"})
	// review M7: overriding is a person's decision; a token with the scope of the route is refused
	if code, out := withToken(t, srv, tokenOf("service-instances:write"), "POST", vouch, map[string]any{"override_hold": true,
		"reason": "the app was shut down and its database restored empty"}); code != http.StatusForbidden ||
		out["type"] != "urn:matura:problem:operator-person-only" {
		t.Fatalf("a token overrode a hold: %d %v", code, out)
	}
	op.must(http.StatusBadRequest, "POST", vouch, map[string]any{"override": true})
	got := op.must(http.StatusOK, "POST", vouch, map[string]any{"override_hold": true,
		"reason": "the app was shut down and its database restored empty"})
	if got["state"] != "deleted" {
		t.Fatalf("override: %v", got)
	}
	// the same call again changes nothing
	op.must(http.StatusOK, "POST", vouch, map[string]any{"override_hold": true, "reason": "the app was shut down"})
}
