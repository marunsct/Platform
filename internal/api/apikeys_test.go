// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// keysEnv is an organisation, Acme, that uses AgentCanvas and Notes: Ana owns it, Ben is an editor in AgentCanvas.
type keysEnv struct {
	t           *testing.T
	srv         *httptest.Server
	pool        *pgxpool.Pool
	logs        *bytes.Buffer
	op          client
	ana, ben    client
	tid, base   string
	grant       string // Ben's grant
	canvas      appClient
	notes       appClient
	canvasRoles string
}

var apiKeyShape = regexp.MustCompile(`^mk_[A-Za-z0-9_-]{43}$`)

func setupAPIKeys(t *testing.T, opts ...func(*api.Server)) *keysEnv {
	t.Helper()
	pool := testdb.New(t)
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	e := &keysEnv{t: t, pool: pool, logs: &bytes.Buffer{}}
	server := api.New(store.New(pool), api.DevAuthenticator{}, nil, slog.New(slog.NewTextHandler(e.logs,
		&slog.HandlerOptions{Level: slog.LevelDebug})))
	server.SetKeycloak(kc, "https://id.example.test/realms/matura")
	for _, o := range opts {
		o(server)
	}
	e.srv = httptest.NewServer(server.Handler())
	t.Cleanup(e.srv.Close)
	e.op = client{t: t, srv: e.srv, user: ids.New(), op: true}
	e.op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	e.op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	secret := func(slug string) appClient {
		s := e.op.must(http.StatusCreated, "POST", "/admin/v1/apps/"+slug+"/secrets", map[string]any{"label": "b"})
		return appClient{t: t, srv: e.srv, clientID: slug, pass: s["secret"].(string)}
	}
	e.canvas, e.notes = secret("agentcanvas"), secret("notes")
	e.ana = client{t: t, srv: e.srv, user: ids.New(), name: "Ana Ito"}
	e.ben = client{t: t, srv: e.srv, user: ids.New(), name: "Ben Roy"}
	e.ben.must(http.StatusOK, "GET", "/v1/me", nil)
	e.tid = e.ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	e.base = "/v1/tenants/" + e.tid
	e.ana.must(http.StatusOK, "PUT", e.base+"/apps/agentcanvas", nil)
	e.ana.must(http.StatusOK, "PUT", e.base+"/apps/notes", nil)
	e.ana.asOperator().must(http.StatusCreated, "POST", e.base+"/members", map[string]any{"user_id": e.ben.user})
	e.grant = e.giveBen("editor")
	return e
}

func (e *keysEnv) giveBen(role string) string {
	e.t.Helper()
	return e.ana.must(http.StatusCreated, "POST", e.base+"/grants", map[string]any{"app": "agentcanvas",
		"user_id": e.ben.user, "role": role})["id"].(string)
}

// ask is the body of a new key for AgentCanvas, with changes.
func (e *keysEnv) ask(change map[string]any) map[string]any {
	b := map[string]any{"tenant_id": e.tid, "app": "agentcanvas", "name": "nightly export",
		"permissions": []string{"workflow.read", "workflow.write"}}
	for k, v := range change {
		if b[k] = v; v == nil {
			delete(b, k)
		}
	}
	return b
}

// key makes Ben a key and returns its id and the key.
func (e *keysEnv) key(change map[string]any) (id, key string) {
	e.t.Helper()
	out := e.ben.must(http.StatusCreated, "POST", "/v1/me/api-keys", e.ask(change))
	return out["id"].(string), out["key"].(string)
}

func (e *keysEnv) verify(app appClient, key string) map[string]any {
	e.t.Helper()
	code, out := app.post("/v1/apps/"+app.clientID+"/api-keys:verify", map[string]any{"key": key})
	if code != http.StatusOK {
		e.t.Fatalf("verify: %d %v", code, out)
	}
	return out
}

// perms are the permissions the key has now at AgentCanvas; "inactive" when it is not active.
func (e *keysEnv) perms(key string) string {
	e.t.Helper()
	out := e.verify(e.canvas, key)
	if out["active"] != true {
		if len(out) != 1 {
			e.t.Errorf("an inactive answer says more than that: %v", out)
		}
		return "inactive"
	}
	var l []string
	for _, p := range out["principal"].(map[string]any)["perms"].([]any) {
		l = append(l, p.(string))
	}
	return strings.Join(l, " ")
}

func (e *keysEnv) service(kind string) string {
	e.t.Helper()
	return e.ana.must(http.StatusCreated, "POST", e.base+"/agents", map[string]any{"kind": kind, "name": "Report bot",
		"grants": []map[string]any{{"app": "agentcanvas", "role": "runner"}}})["id"].(string)
}

// events counts the organisation's audit events with the action.
func (e *keysEnv) events(action string) int {
	e.t.Helper()
	return len(e.ana.must(http.StatusOK, "GET", e.base+"/audit?action="+action, nil)["items"].([]any))
}

func problemOf(out map[string]any) string {
	typ, _ := out["type"].(string)
	return strings.TrimPrefix(typ, "urn:matura:problem:")
}

func (e *keysEnv) refused(c client, want int, typ, path string, body any) map[string]any {
	e.t.Helper()
	code, out := c.do("POST", path, body)
	if code != want || problemOf(out) != typ {
		e.t.Errorf("POST %s %v: %d %v, want %d %s", path, body, code, out, want, typ)
	}
	return out
}

// TestAPIKeyLifecycle: a person makes a key for one app, sees it once, an app verifies it, and it stops when revoked.
func TestAPIKeyLifecycle(t *testing.T) {
	e := setupAPIKeys(t)
	b, _ := json.Marshal(e.ask(nil))
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/me/api-keys", bytes.NewReader(b))
	req.Header.Set("X-Matura-Dev-User", e.ben.user.String())
	req.Header.Set("X-Matura-Dev-Name", e.ben.name)
	req.Header.Set("X-Matura-Dev-Email", "ben@example.test")
	req.Header.Set("Idempotency-Key", "make-key-1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var made map[string]any
	_ = json.NewDecoder(res.Body).Decode(&made)
	res.Body.Close()
	key, _ := made["key"].(string)
	if res.StatusCode != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" || !apiKeyShape.MatchString(key) ||
		made["prefix"] != key[:11] {
		t.Fatalf("made: %d %q %v", res.StatusCode, res.Header.Get("Cache-Control"), made)
	}
	if exp, _ := time.Parse(time.RFC3339, made["expires_at"].(string)); time.Until(exp) < 89*24*time.Hour ||
		time.Until(exp) > 90*24*time.Hour+time.Minute {
		t.Errorf("expires %v, want in 90 days", exp)
	}

	out := e.verify(e.canvas, key)
	p, _ := out["principal"].(map[string]any)
	if out["active"] != true || out["ttl"] != 60.0 || p["sub"] != e.ben.user.String() || p["kind"] != "human" ||
		p["tid"] != e.tid || p["tenant"] != "acme" || p["name"] != "Ben Roy" || p["email"] != "ben@example.test" ||
		p["wid"] == nil || len(p["troles"].([]any)) != 0 || len(p["roles"].([]any)) != 0 {
		t.Fatalf("verified: %v", out)
	}
	if k := p["api_key"].(map[string]any); k["id"] != made["id"] || k["name"] != "nightly export" ||
		k["expires_at"] != made["expires_at"] {
		t.Errorf("api_key: %v", k)
	}
	if got := e.perms(key); got != "workflow.read workflow.write" {
		t.Errorf("permissions: %s", got)
	}

	list := e.ben.must(http.StatusOK, "GET", "/v1/me/api-keys", nil)["items"].([]any)
	if len(list) != 1 {
		t.Fatalf("list: %v", list)
	}
	if k := list[0].(map[string]any); k["id"] != made["id"] || k["tenant_name"] != "Acme" || k["app_name"] != "AgentCanvas" ||
		k["last_used_at"] == nil || k["key"] != nil {
		t.Errorf("listed: %v", k)
	}

	// nothing keeps the key, and nothing shows its hash
	for _, path := range []string{"/v1/me/api-keys", "/v1/me/export"} {
		if _, _, raw := e.ben.raw("GET", path, nil); bytes.Contains(raw, []byte(key)) || bytes.Contains(raw, []byte("key_hash")) {
			t.Errorf("%s holds the key or a hash", path)
		}
	}
	if _, _, raw := e.ana.raw("GET", e.base+"/api-keys", nil); bytes.Contains(raw, []byte(key)) || bytes.Contains(raw, []byte("key_hash")) {
		t.Error("the organisation's list holds the key or a hash")
	}
	if strings.Contains(e.logs.String(), key) {
		t.Error("the key is in maturad's log")
	}
	var kept int
	asOperator(t, e.pool, `SELECT (SELECT count(*) FROM audit_event WHERE data::text LIKE '%' || $1 || '%')
		+ (SELECT count(*) FROM idempotency_key WHERE position(convert_to($1, 'UTF8') IN coalesce(response, ''::bytea)) > 0)
		+ (SELECT count(*) FROM api_key k WHERE k::text LIKE '%' || $1 || '%')`, []any{key}, &kept)
	if kept != 0 {
		t.Errorf("the key is kept in %d rows", kept)
	}

	// another person's key is not there to be revoked
	id := made["id"].(string)
	e.ana.must(http.StatusNotFound, "DELETE", "/v1/me/api-keys/"+id, nil)
	e.ben.must(http.StatusNoContent, "DELETE", "/v1/me/api-keys/"+id, nil)
	e.ben.must(http.StatusNotFound, "DELETE", "/v1/me/api-keys/"+id, nil)
	if got := e.perms(key); got != "inactive" {
		t.Errorf("revoked: %s", got)
	}
	if n := len(e.ben.must(http.StatusOK, "GET", "/v1/me/api-keys", nil)["items"].([]any)); n != 0 {
		t.Errorf("a revoked key is listed")
	}
	if e.events("api_key.created") != 1 || e.events("api_key.revoked") != 1 {
		t.Error("making and revoking are not recorded once each")
	}
}

// TestAPIKeyVerifyIsNeverReplayed: an Idempotency-Key does not make an old "active" answer last.
func TestAPIKeyVerifyIsNeverReplayed(t *testing.T) {
	e := setupAPIKeys(t)
	id, key := e.key(nil)
	ask := func() (int, map[string]any) {
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/apps/agentcanvas/api-keys:verify",
			strings.NewReader(`{"key":"`+key+`"}`))
		req.SetBasicAuth(e.canvas.clientID, e.canvas.pass)
		req.Header.Set("Idempotency-Key", "verify-1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	if code, out := ask(); code != http.StatusOK || out["active"] != true {
		t.Fatalf("first: %d %v", code, out)
	}
	e.ben.must(http.StatusNoContent, "DELETE", "/v1/me/api-keys/"+id, nil)
	if code, out := ask(); out["active"] == true {
		t.Fatalf("a revoked key is active again: %d %v", code, out)
	}
}

// TestAPIKeyNeverWiderThanHolder: a key names only what its holder may do, and at each use has only what they still may.
func TestAPIKeyNeverWiderThanHolder(t *testing.T) {
	e := setupAPIKeys(t)
	e.ana.must(http.StatusNoContent, "DELETE", e.base+"/grants/"+e.grant, nil)
	viewer := e.giveBen("viewer")
	out := e.refused(e.ben, http.StatusUnprocessableEntity, "api-key-wider", "/v1/me/api-keys", e.ask(nil))
	if want := "You do not hold workflow.write in AgentCanvas, so a key of yours cannot carry it."; out["detail"] != want {
		t.Errorf("detail: %v", out["detail"])
	}
	e.grant = e.giveBen("editor")
	_, key := e.key(nil)
	if got := e.perms(key); got != "workflow.read workflow.write" {
		t.Fatalf("made: %s", got)
	}
	e.ana.must(http.StatusNoContent, "DELETE", e.base+"/grants/"+e.grant, nil)
	if got := e.perms(key); got != "workflow.read" {
		t.Errorf("without the editor role: %s", got)
	}
	e.ana.must(http.StatusNoContent, "DELETE", e.base+"/grants/"+viewer, nil)
	if got := e.perms(key); got != "" {
		t.Errorf("without a role: %s", got)
	}
	e.giveBen("editor")
	if got := e.perms(key); got != "workflow.read workflow.write" {
		t.Errorf("the role given back: %s", got)
	}

	// the owner holds "*": any permission the app has, and no other
	e.refused(e.ana, http.StatusUnprocessableEntity, "invalid", "/v1/me/api-keys", e.ask(map[string]any{"permissions": []string{"workflow.burn"}}))
	owned := e.ana.must(http.StatusCreated, "POST", "/v1/me/api-keys", e.ask(map[string]any{"permissions": []string{"run.start"}}))
	if got := e.perms(owned["key"].(string)); got != "run.start" {
		t.Errorf("the owner's key: %s", got)
	}
}

// TestAPIKeyDiesWithItsHolder: whatever ends the holder's access ends the key, at its next verification.
func TestAPIKeyDiesWithItsHolder(t *testing.T) {
	e := setupAPIKeys(t)
	_, key := e.key(nil)
	is := func(step, want string) {
		t.Helper()
		if got := e.perms(key); got != want {
			t.Errorf("%s: %s, want %s", step, got, want)
		}
	}
	const live = "workflow.read workflow.write"
	member, user := e.base+"/members/"+e.ben.user.String(), "/admin/v1/users/"+e.ben.user.String()
	is("new", live)
	e.ana.must(http.StatusOK, "PATCH", member, map[string]any{"status": "deactivated"})
	is("membership deactivated", "inactive")
	e.ana.must(http.StatusOK, "PATCH", member, map[string]any{"status": "active"})
	is("membership active", live)
	e.op.must(http.StatusOK, "PATCH", user, map[string]any{"status": "deactivated"})
	is("account deactivated", "inactive")
	e.op.must(http.StatusOK, "PATCH", user, map[string]any{"status": "active"})
	is("account active", live)
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":suspend", map[string]any{"reason": "unpaid"})
	is("organisation suspended", "inactive")
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":resume", nil)
	is("organisation resumed", live)
	e.ana.must(http.StatusOK, "PUT", e.base+"/security-policy", map[string]any{"require_mfa": false, "api_keys": "off"})
	is("keys forbidden", "inactive")
	e.ana.must(http.StatusOK, "PUT", e.base+"/security-policy", map[string]any{"require_mfa": false, "api_keys": "on"})
	is("keys allowed", live)
	asOperatorSQL(t, e.pool, `UPDATE api_key SET expires_at = now() + interval '20 seconds'`)
	if ttl := e.verify(e.canvas, key)["ttl"].(float64); ttl < 1 || ttl > 20 {
		t.Errorf("an answer outlives the key: ttl %v", ttl)
	}
	asOperatorSQL(t, e.pool, `UPDATE api_key SET expires_at = now() - interval '1 second'`)
	is("expired", "inactive")
	asOperatorSQL(t, e.pool, `UPDATE api_key SET expires_at = now() + interval '1 day'`)
	e.ana.must(http.StatusNoContent, "DELETE", e.base+"/apps/agentcanvas", nil)
	is("app disabled", "inactive")
	e.ana.must(http.StatusOK, "PUT", e.base+"/apps/agentcanvas", nil)

	// leaving revokes: coming back with the same role does not bring the key back
	_, key = e.key(nil)
	is("a second key", live)
	e.ana.must(http.StatusNoContent, "DELETE", member, nil)
	is("removed from the organisation", "inactive")
	e.ana.asOperator().must(http.StatusCreated, "POST", e.base+"/members", map[string]any{"user_id": e.ben.user})
	e.giveBen("editor")
	is("back again", "inactive")

	_, key = e.key(nil)
	is("a third key", live)
	e.op.must(http.StatusNoContent, "DELETE", user, nil)
	is("erased", "inactive")
	var alive int
	asOperator(t, e.pool, `SELECT count(*) FROM api_key WHERE holder_id = $1 AND revoked_at IS NULL`, []any{e.ben.user}, &alive)
	if alive != 0 {
		t.Errorf("an erased person has %d keys that are not revoked", alive)
	}
}

// TestAPIKeyOfAServiceAccount: owners and admins make keys for service accounts, which end with the account.
func TestAPIKeyOfAServiceAccount(t *testing.T) {
	e := setupAPIKeys(t)
	svc := e.service("service")
	path := e.base + "/agents/" + svc + "/api-keys"
	body := func(perms ...string) map[string]any {
		return map[string]any{"app": "agentcanvas", "name": "ci", "permissions": perms, "expires_in_days": 30}
	}
	e.refused(e.ben, http.StatusForbidden, "forbidden", path, body("run.start"))
	out := e.refused(e.ana, http.StatusUnprocessableEntity, "api-key-wider", path, body("workflow.write"))
	if want := "Report bot does not hold workflow.write in AgentCanvas, so its key cannot carry it."; out["detail"] != want {
		t.Errorf("detail: %v", out["detail"])
	}
	made := e.ana.must(http.StatusCreated, "POST", path, body("run.start"))
	key := made["key"].(string)
	p := e.verify(e.canvas, key)["principal"].(map[string]any)
	if p["sub"] != svc || p["kind"] != "service" || p["name"] != "Report bot" || p["email"] != nil {
		t.Errorf("principal: %v", p)
	}
	ag := e.base + "/agents/" + svc
	e.ana.must(http.StatusOK, "PATCH", ag, map[string]any{"status": "deactivated"})
	if got := e.perms(key); got != "inactive" {
		t.Errorf("deactivated: %s", got)
	}
	e.refused(e.ana, http.StatusNotFound, "not-found", path, body("run.start"))
	e.ana.must(http.StatusOK, "PATCH", ag, map[string]any{"status": "active", "expires_at": time.Now().Add(time.Hour)})
	if got := e.perms(key); got != "run.start" {
		t.Errorf("active again: %s", got)
	}
	asOperatorSQL(t, e.pool, `UPDATE agent SET expires_at = now() - interval '1 second'`)
	if got := e.perms(key); got != "inactive" {
		t.Errorf("the account expired: %s", got)
	}
	asOperatorSQL(t, e.pool, `UPDATE agent SET expires_at = NULL`)
	e.ana.must(http.StatusNoContent, "DELETE", ag, nil)
	if got := e.perms(key); got != "inactive" {
		t.Errorf("removed: %s", got)
	}
	var alive int
	asOperator(t, e.pool, `SELECT count(*) FROM api_key WHERE revoked_at IS NULL`, nil, &alive)
	if alive != 0 {
		t.Errorf("a removed service account has %d keys that are not revoked", alive)
	}
}

// TestAPIKeyForAgentKindRefused: an AI agent gets no key, nor does a person through the agents' route.
func TestAPIKeyForAgentKindRefused(t *testing.T) {
	e := setupAPIKeys(t)
	for _, id := range []string{e.service("agent"), e.ben.user.String(), ids.New().String()} {
		out := e.refused(e.ana, http.StatusNotFound, "not-found", e.base+"/agents/"+id+"/api-keys",
			map[string]any{"app": "agentcanvas", "name": "x", "permissions": []string{"run.start"}})
		if d, _ := out["detail"].(string); !strings.Contains(d, "service account") {
			t.Errorf("detail: %v", out["detail"])
		}
	}
}

// TestAPIKeyOtherApp: a key works at its own app only, and only an app with its secret can ask.
func TestAPIKeyOtherApp(t *testing.T) {
	e := setupAPIKeys(t)
	_, key := e.key(nil)
	if out := e.verify(e.notes, key); out["active"] != false || len(out) != 1 {
		t.Errorf("another app: %v", out)
	}
	flipped := "A"
	if key[10] == 'A' {
		flipped = "B"
	}
	if out := e.verify(e.canvas, key[:10]+flipped+key[11:]); out["active"] != false {
		t.Errorf("another key: %v", out)
	}
	if e.events("api_key.used_first") != 0 {
		t.Error("another app's question counts as the key's first use")
	}
	if code, _ := e.notes.post("/v1/apps/agentcanvas/api-keys:verify", map[string]any{"key": key}); code != http.StatusNotFound {
		t.Errorf("another app on this app's path: %d", code)
	}
}

func TestAPIKeyVerifyNeedsTheAppSecret(t *testing.T) {
	e := setupAPIKeys(t)
	_, key := e.key(nil)
	bad := e.canvas
	bad.pass = "mts_wrong"
	if code, _ := bad.post("/v1/apps/agentcanvas/api-keys:verify", map[string]any{"key": key}); code != http.StatusUnauthorized {
		t.Errorf("a wrong secret: %d", code)
	}
	if code, _ := e.ana.do("POST", "/v1/apps/agentcanvas/api-keys:verify", map[string]any{"key": key}); code != http.StatusNotFound {
		t.Errorf("a person: %d", code)
	}
	// a key is no credential of maturad's own API
	if code, _ := withToken(t, e.srv, key, "GET", "/v1/me", nil); code != http.StatusUnauthorized {
		t.Errorf("the key at maturad: %d", code)
	}
	for _, body := range []map[string]any{{}, {"key": ""}, {"key": strings.Repeat("x", 5000)}} {
		if code, out := e.canvas.post("/v1/apps/agentcanvas/api-keys:verify", body); code != http.StatusOK || out["active"] != false {
			t.Errorf("%.40v: %d %v", body, code, out)
		}
	}
}

func TestAPIKeyLimits(t *testing.T) {
	e := setupAPIKeys(t)
	many := []string{}
	for range 51 {
		many = append(many, "workflow.read")
	}
	for name, change := range map[string]map[string]any{
		"no name":            {"name": " "},
		"a long name":        {"name": strings.Repeat("n", 101)},
		"two lines":          {"name": "a\nb"},
		"no permission":      {"permissions": []string{}},
		"51 permissions":     {"permissions": many},
		"everything":         {"permissions": []string{"*"}},
		"no such permission": {"permissions": []string{"workflow.burn"}},
		"366 days":           {"expires_in_days": 366},
		"no days":            {"expires_in_days": 0},
	} {
		t.Run(name, func(t *testing.T) {
			e.refused(e.ben, http.StatusUnprocessableEntity, "invalid", "/v1/me/api-keys", e.ask(change))
		})
	}
	e.refused(e.ben, http.StatusNotFound, "not-found", "/v1/me/api-keys", e.ask(map[string]any{"app": "nope"}))
	e.refused(e.ben, http.StatusNotFound, "not-found", "/v1/me/api-keys", e.ask(map[string]any{"tenant_id": ids.New()}))
	stranger := client{t: t, srv: e.srv, user: ids.New()}
	e.refused(stranger, http.StatusNotFound, "not-found", "/v1/me/api-keys", e.ask(nil))
	e.key(map[string]any{"expires_in_days": 365})

	// the organisation's shorter maximum cuts the default and refuses more
	e.ana.must(http.StatusOK, "PUT", e.base+"/security-policy", map[string]any{"require_mfa": false, "api_key_max_days": 7})
	out := e.refused(e.ben, http.StatusUnprocessableEntity, "invalid", "/v1/me/api-keys", e.ask(map[string]any{"expires_in_days": 8}))
	if d, _ := out["detail"].(string); !strings.Contains(d, "7 days") {
		t.Errorf("detail: %v", d)
	}
	short := e.ben.must(http.StatusCreated, "POST", "/v1/me/api-keys", e.ask(nil))
	if exp, _ := time.Parse(time.RFC3339, short["expires_at"].(string)); time.Until(exp) > 7*24*time.Hour+time.Minute {
		t.Errorf("expires %v, want in 7 days", exp)
	}
	for range store.MaxAPIKeysPerHolder - 2 {
		e.key(nil)
	}
	out = e.refused(e.ben, http.StatusConflict, "api-key-limit", "/v1/me/api-keys", e.ask(nil))
	if want := "You have 20 keys in this organisation. Revoke one first."; out["detail"] != want {
		t.Errorf("detail: %v", out["detail"])
	}
	// an expired key takes no place
	e.ben.must(http.StatusNoContent, "DELETE", "/v1/me/api-keys/"+short["id"].(string), nil)
	e.key(nil)
}

// TestAPIKeyPolicy: what an organisation says about keys, which a client that does not know the fields leaves alone.
func TestAPIKeyPolicy(t *testing.T) {
	e := setupAPIKeys(t)
	path := e.base + "/security-policy"
	is := func(step string, p map[string]any, keys string, days any) {
		t.Helper()
		if p["api_keys"] != keys || p["api_key_max_days"] != days {
			t.Errorf("%s: %v %v, want %v %v", step, p["api_keys"], p["api_key_max_days"], keys, days)
		}
	}
	is("never set", e.ana.must(http.StatusOK, "GET", path, nil), "on", nil)
	for _, bad := range []map[string]any{{"api_keys": "maybe"}, {"api_keys": nil}, {"api_key_max_days": 0}, {"api_key_max_days": 366}} {
		bad["require_mfa"] = false
		e.ana.must(http.StatusUnprocessableEntity, "PUT", path, bad)
	}
	is("off and 30", e.ana.must(http.StatusOK, "PUT", path, map[string]any{"require_mfa": false, "api_keys": "off",
		"api_key_max_days": 30}), "off", 30.0)
	is("left out", e.ana.must(http.StatusOK, "PUT", path, map[string]any{"require_mfa": true, "idle_timeout": 600}), "off", 30.0)
	is("read", e.ana.must(http.StatusOK, "GET", path, nil), "off", 30.0)
	is("null removes the limit", e.ana.must(http.StatusOK, "PUT", path, map[string]any{"require_mfa": true,
		"api_key_max_days": nil}), "off", nil)

	out := e.refused(e.ben, http.StatusForbidden, "api-keys-off", "/v1/me/api-keys", e.ask(nil))
	if out["detail"] != "This organisation does not allow API keys." {
		t.Errorf("detail: %v", out["detail"])
	}
	e.refused(e.ana, http.StatusForbidden, "api-keys-off", e.base+"/agents/"+e.service("service")+"/api-keys",
		map[string]any{"app": "agentcanvas", "name": "x", "permissions": []string{"run.start"}})

	// an admin turns keys off; allowing them again is the owners' decision, as for the second-factor rule
	e.ana.must(http.StatusOK, "PATCH", e.base+"/members/"+e.ben.user.String(), map[string]any{"tenant_role": "admin"})
	e.ben.must(http.StatusForbidden, "PUT", path, map[string]any{"require_mfa": true, "api_keys": "on"})
	e.ana.must(http.StatusOK, "PUT", path, map[string]any{"require_mfa": true, "api_keys": "on"})
	e.ben.must(http.StatusOK, "PUT", path, map[string]any{"require_mfa": true, "api_keys": "off"})
}

// TestAPIKeyDelegatedTokenRefused: an agent acting for a person makes, lists and revokes none of their keys, and an
// agent acting for an owner makes none for a service account.
func TestAPIKeyDelegatedTokenRefused(t *testing.T) {
	e := setupAPIKeys(t)
	id, _ := e.key(nil)
	agent, svc := e.service("agent"), e.service("service")
	as := func(person uuid.UUID, method, path string, body any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(b))
		req.Header.Set("X-Matura-Dev-User", person.String())
		req.Header.Set("X-Matura-Dev-Act", agent)
		req.Header.Set("X-Matura-Dev-Tenant", e.tid)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	for _, c := range []struct {
		person       uuid.UUID
		method, path string
		body         any
	}{
		{e.ben.user, "POST", "/v1/me/api-keys", e.ask(nil)},
		{e.ben.user, "GET", "/v1/me/api-keys", nil},
		{e.ben.user, "DELETE", "/v1/me/api-keys/" + id, nil},
		{e.ben.user, "GET", e.base + "/api-key-options", nil},
		{e.ana.user, "GET", e.base + "/api-keys", nil},
		{e.ana.user, "DELETE", e.base + "/api-keys/" + id, nil},
		{e.ana.user, "POST", e.base + "/agents/" + svc + "/api-keys", map[string]any{"app": "agentcanvas", "name": "x",
			"permissions": []string{"run.start"}}},
	} {
		if code := as(c.person, c.method, c.path, c.body); code != http.StatusForbidden {
			t.Errorf("%s %s through an agent: %d", c.method, c.path, code)
		}
	}
}

// TestAPIKeySecondFactor: where the organisation requires a second factor, a sign-in without one makes no key, which
// would work without it from then on.
func TestAPIKeySecondFactor(t *testing.T) {
	e := setupAPIKeys(t)
	e.ana.must(http.StatusOK, "PUT", e.base+"/security-policy", map[string]any{"require_mfa": true})
	b, _ := json.Marshal(e.ask(nil))
	post := func(factor string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/me/api-keys", bytes.NewReader(b))
		req.Header.Set("X-Matura-Dev-User", e.ben.user.String())
		req.Header.Set("X-Matura-Dev-Second-Factor", factor)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	if res := post("false"); res.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(res.Header.Get("WWW-Authenticate"), `error="insufficient_user_authentication"`) ||
		!strings.Contains(res.Header.Get("WWW-Authenticate"), `acr_values="2"`) {
		t.Errorf("without a second factor: %d %s", res.StatusCode, res.Header.Get("WWW-Authenticate"))
	}
	if res := post("true"); res.StatusCode != http.StatusCreated {
		t.Errorf("with one: %d", res.StatusCode)
	}
}

// TestAPIKeyAdminSeesAndRevokes: owners and admins see every key of the organisation, of one holder too, and revoke any.
func TestAPIKeyAdminSeesAndRevokes(t *testing.T) {
	e := setupAPIKeys(t)
	id, key := e.key(nil)
	svc := e.service("service")
	made := e.ana.must(http.StatusCreated, "POST", e.base+"/agents/"+svc+"/api-keys", map[string]any{"app": "agentcanvas",
		"name": "ci", "permissions": []string{"run.start"}})
	e.ben.must(http.StatusForbidden, "GET", e.base+"/api-keys", nil)
	e.ben.must(http.StatusForbidden, "DELETE", e.base+"/api-keys/"+made["id"].(string), nil)
	list := e.ana.must(http.StatusOK, "GET", e.base+"/api-keys", nil)["items"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["id"] != made["id"] {
		t.Fatalf("list: %v", list)
	}
	if k := list[1].(map[string]any); k["holder_id"] != e.ben.user.String() || k["holder_name"] != "Ben Roy" ||
		k["holder_kind"] != "human" || k["name"] != "nightly export" || k["key"] != nil {
		t.Errorf("Ben's key: %v", k)
	}
	first := e.ana.must(http.StatusOK, "GET", e.base+"/api-keys?limit=1", nil)
	next, _ := first["next_cursor"].(string)
	if rest := e.ana.must(http.StatusOK, "GET", e.base+"/api-keys?limit=1&cursor="+next, nil)["items"].([]any); next == "" ||
		len(rest) != 1 || rest[0].(map[string]any)["id"] != id {
		t.Errorf("the second page: %v", rest)
	}
	if of := e.ana.must(http.StatusOK, "GET", e.base+"/api-keys?holder="+svc, nil)["items"].([]any); len(of) != 1 ||
		of[0].(map[string]any)["id"] != made["id"] {
		t.Errorf("one holder's: %v", of)
	}
	e.ana.must(http.StatusBadRequest, "GET", e.base+"/api-keys?holder=x", nil)

	// another organisation's owner reaches neither
	eve := client{t: t, srv: e.srv, user: ids.New()}
	other := "/v1/tenants/" + eve.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex",
		"name": "Globex"})["id"].(string)
	eve.must(http.StatusNotFound, "DELETE", other+"/api-keys/"+id, nil)
	eve.must(http.StatusNotFound, "GET", e.base+"/api-keys", nil)

	e.ana.must(http.StatusNoContent, "DELETE", e.base+"/api-keys/"+id, nil)
	if got := e.perms(key); got != "inactive" {
		t.Errorf("revoked by an owner: %s", got)
	}
}

// TestAPIKeyOptions: what a key of the caller, or of a service account, could carry.
func TestAPIKeyOptions(t *testing.T) {
	e := setupAPIKeys(t)
	names := func(out map[string]any) string {
		var l []string
		for _, a := range out["apps"].([]any) {
			app := a.(map[string]any)
			l = append(l, app["app"].(string)+":")
			for _, p := range app["permissions"].([]any) {
				l = append(l, p.(map[string]any)["name"].(string))
			}
		}
		return strings.Join(l, " ")
	}
	path := e.base + "/api-key-options"
	out := e.ben.must(http.StatusOK, "GET", path, nil)
	if got := names(out); got != "agentcanvas: run.start workflow.read workflow.write" || out["allowed"] != true || out["max_days"] != 365.0 {
		t.Errorf("Ben: %v", out)
	}
	if got := names(e.ana.must(http.StatusOK, "GET", path, nil)); got != "agentcanvas: run.start workflow.read workflow.write" {
		t.Errorf("the owner, who holds everything where the app has an owner role: %s", got)
	}
	svc := e.service("service")
	if got := names(e.ana.must(http.StatusOK, "GET", path+"?holder="+svc, nil)); got != "agentcanvas: run.start workflow.read" {
		t.Errorf("the service account: %s", got)
	}
	e.ben.must(http.StatusForbidden, "GET", path+"?holder="+svc, nil)
	e.ana.must(http.StatusNotFound, "GET", path+"?holder="+e.ben.user.String(), nil)
	e.ana.must(http.StatusOK, "PUT", e.base+"/security-policy", map[string]any{"require_mfa": false, "api_keys": "off",
		"api_key_max_days": 14})
	if out := e.ben.must(http.StatusOK, "GET", path, nil); out["allowed"] != false || out["max_days"] != 14.0 {
		t.Errorf("forbidden: %v", out)
	}
}

// TestAPIKeyFirstUseAudited: the first use is recorded once, by the app, and the last use at most once a minute.
func TestAPIKeyFirstUseAudited(t *testing.T) {
	e := setupAPIKeys(t)
	id, key := e.key(nil)
	for range 3 {
		e.verify(e.canvas, key)
	}
	items := e.ana.must(http.StatusOK, "GET", e.base+"/audit?action=api_key.used_first", nil)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("first use recorded %d times", len(items))
	}
	ev := items[0].(map[string]any)
	data := ev["data"].(map[string]any)
	if ev["actor"].(map[string]any)["kind"] != "app" || data["name"] != "nightly export" || data["app"] != "agentcanvas" ||
		data["holder_id"] != e.ben.user.String() || ev["target"] != "tenants/"+e.tid+"/api-keys/"+id {
		t.Errorf("event: %v", ev)
	}
	var recent bool
	asOperatorSQL(t, e.pool, `UPDATE api_key SET last_used_at = now() - interval '30 seconds'`)
	e.verify(e.canvas, key)
	asOperator(t, e.pool, `SELECT last_used_at > now() - interval '10 seconds' FROM api_key`, nil, &recent)
	if recent {
		t.Error("written again within the minute")
	}
	asOperatorSQL(t, e.pool, `UPDATE api_key SET last_used_at = now() - interval '2 minutes'`)
	e.verify(e.canvas, key)
	asOperator(t, e.pool, `SELECT last_used_at > now() - interval '10 seconds' FROM api_key`, nil, &recent)
	if !recent {
		t.Error("not written after two minutes")
	}
}

// TestAPIKeyVerifyRateLimit: wrong keys are answered 429 once there were too many, and a right key is served all the
// same, so nobody can keep an app's users out by sending it rubbish.
func TestAPIKeyVerifyRateLimit(t *testing.T) {
	e := setupAPIKeys(t, func(s *api.Server) {
		s.SetRateLimits(api.RateLimits{AuthFailures: ratelimit.Limit{Rate: 0.001, Burst: 60}})
	})
	_, key := e.key(nil)
	path := "/v1/apps/agentcanvas/api-keys:verify"
	wrong := map[string]any{"key": "mk_" + strings.Repeat("x", 43)}
	for i := range 60 {
		if code, out := e.canvas.post(path, wrong); code != http.StatusOK || out["active"] != false {
			t.Fatalf("wrong key %d: %d %v", i+1, code, out)
		}
	}
	if code, out := e.canvas.post(path, wrong); code != http.StatusTooManyRequests || problemOf(out) != "rate-limited" {
		t.Errorf("the 61st: %d %v", code, out)
	}
	if got := e.perms(key); got != "workflow.read workflow.write" {
		t.Errorf("a right key while wrong ones are refused: %s", got)
	}
}
