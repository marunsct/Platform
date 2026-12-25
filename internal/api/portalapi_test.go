// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/store"
)

// raw sends a request with the given headers and returns the status, headers and body.
func raw(t *testing.T, srv *httptest.Server, method, path string, headers map[string]string, body any) (
	int, http.Header, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, srv.URL+path, r)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, res.Header, out
}

type portalEnv struct {
	t      *testing.T
	dev    *httptest.Server // development sign-in, Keycloak's fake as admin API
	jwt    *httptest.Server // verifies real tokens, sharing the database
	jwtAPI *api.Server
	st     *store.Store
	fake   *keycloaktest.Server
	key    *ecdsa.PrivateKey
}

const portalIssuer = "https://id.example.test/realms/matura"

func newPortalEnv(t *testing.T, opts ...func(*api.Server)) portalEnv {
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	dev, st, keys, _ := setupPool(t, func(s *api.Server) { s.SetKeycloak(kc, portalIssuer) })
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(st, api.JWTAuthenticator{Keyfunc: func(*jwt.Token) (any, error) { return &key.PublicKey, nil },
		Issuer: portalIssuer, Audience: "matura-api", OperatorRole: "matura-operator"}, keys,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.SetInvitations(api.Invitations{PublicURL: "http://matura.test", Issuer: portalIssuer, ClientID: "matura-console"})
	server.EnableInternal(internalToken)
	for _, o := range opts {
		o(server)
	}
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return portalEnv{t: t, dev: dev, jwt: srv, jwtAPI: server, st: st, fake: fake, key: key}
}

// token signs an access token of the organisation's own portal client for user in tenant tid.
func (e portalEnv) token(user uuid.UUID, tid string, mod func(jwt.MapClaims)) string {
	client := "matura-portal-" + tid
	c := jwt.MapClaims{"iss": portalIssuer, "aud": client, "azp": client, "typ": "Bearer", "sub": user.String(),
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "tid": tid, "sid": "s-1",
		"preferred_username": "someone", "kind": "human",
		"realm_access": map[string]any{"roles": []string{"matura-operator"}}}
	if mod != nil {
		mod(c)
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodES256, c).SignedString(e.key)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e portalEnv) call(token, method, path, origin string) (int, http.Header, map[string]any) {
	e.t.Helper()
	h := map[string]string{"Authorization": "Bearer " + token}
	if origin != "" {
		h["Origin"] = origin
	}
	return raw(e.t, e.jwt, method, path, h, nil)
}

// kcClient is a copy of the fake's client with this client id, read under its lock.
func (e portalEnv) kcClient(clientID string) map[string]any {
	e.fake.Lock()
	defer e.fake.Unlock()
	for _, c := range e.fake.Clients {
		if c["clientId"] == clientID {
			b, _ := json.Marshal(c)
			var out map[string]any
			_ = json.Unmarshal(b, &out)
			return out
		}
	}
	return nil
}

func (e portalEnv) kcSecret(id string) string {
	e.fake.Lock()
	defer e.fake.Unlock()
	return e.fake.Secrets[id]
}

func (e portalEnv) kcClients() int {
	e.fake.Lock()
	defer e.fake.Unlock()
	return len(e.fake.Clients)
}

var pngLogo = "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake"))

// TestPortalSettings: who reads and changes an organisation's portal, the rules of each field, the Keycloak client of
// its own portal, and the operator's switch (docs/review/2026-11-30-portals-roles-linking.md §1.2, §1.3).
func TestPortalSettings(t *testing.T) {
	e := newPortalEnv(t)
	owner := client{t: t, srv: e.dev, user: ids.New()}
	admin := client{t: t, srv: e.dev, user: ids.New()}
	member := client{t: t, srv: e.dev, user: ids.New()}
	stranger := client{t: t, srv: e.dev, user: ids.New()}
	op := client{t: t, srv: e.dev, user: ids.New(), op: true}
	for _, c := range []client{admin, member, stranger} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	gid := stranger.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": admin.user, "tenant_role": "admin"})
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": member.user})
	path := "/v1/tenants/" + tid + "/portal"

	// never changed: the built-in portal without branding
	got := owner.must(http.StatusOK, "GET", path, nil)
	if got["mode"] != "builtin" || got["address"] != "http://matura.test/portal/o/acme" || got["allowed"] != true ||
		got["connected"] != false || got["logo"] != nil || got["version"] != float64(0) {
		t.Fatalf("never changed: %v", got)
	}
	// a member reads the address and the branding only
	got = member.must(http.StatusOK, "GET", path, nil)
	for k := range got {
		if !slices.Contains([]string{"tenant_id", "mode", "address", "logo", "accent", "welcome", "support_url",
			"send_members", "version"}, k) {
			t.Errorf("a member reads %q: %v", k, got)
		}
	}
	// another organisation's people learn nothing
	for _, c := range []struct {
		method string
		body   any
	}{{"GET", nil}, {"PUT", map[string]any{"accent": "#2563eb"}}} {
		if code, out := stranger.do(c.method, path, c.body); code != http.StatusNotFound {
			t.Errorf("%s by globex's owner: %d %v", c.method, code, out)
		}
	}
	for _, p := range []string{path + ":rotate-secret", path + "/external"} {
		method := "POST"
		if strings.HasSuffix(p, "external") {
			method = "DELETE"
		}
		if code, out := stranger.do(method, p, nil); code != http.StatusNotFound {
			t.Errorf("%s %s by globex's owner: %d %v", method, p, code, out)
		}
	}
	if code, _ := member.do("PUT", path, map[string]any{"accent": "#2563eb"}); code != http.StatusForbidden {
		t.Errorf("a member changes the branding: %d", code)
	}

	// branding: owners and admins, each rule refused
	got = admin.must(http.StatusOK, "PUT", path, map[string]any{"logo": pngLogo, "accent": "#2563eb",
		"welcome": "Welcome to Acme", "support_url": "mailto:help@acme.test"})
	if got["accent"] != "#2563eb" || got["logo"] != pngLogo || got["version"] == float64(0) || got["connection"] != nil {
		t.Fatalf("branding: %v", got)
	}
	version := int64(got["version"].(float64))
	for name, body := range map[string]map[string]any{
		"logo of another type":   {"logo": "data:text/html;base64,PHNjcmlwdD4="},
		"logo by address":        {"logo": "https://evil.test/x.png"},
		"pale accent":            {"accent": "#fefefe"},
		"accent not hex":         {"accent": "red"},
		"two-line welcome":       {"welcome": "a\nb"},
		"long welcome":           {"welcome": strings.Repeat("x", 141)},
		"javascript support":     {"support_url": "javascript:alert(1)"},
		"http support":           {"support_url": "http://help.acme.test"},
		"mode of another kind":   {"mode": "iframe"},
		"client of another kind": {"mode": "external", "client": "bearer"},
	} {
		if code, out := owner.do("PUT", path, body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := owner.do("PUT", path, map[string]any{"accent": "#2563eb", "frame": true}); code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d %v", code, out)
	}
	// null clears, a left-out field keeps its value
	got = owner.must(http.StatusOK, "PUT", path, map[string]any{"welcome": nil})
	if got["welcome"] != nil || got["accent"] != "#2563eb" {
		t.Errorf("null welcome: %v", got)
	}
	// a stale version
	if code, _ := ifMatch(owner, "PUT", path, "999999999", map[string]any{"accent": "#0d7d72"}); code != http.StatusPreconditionFailed {
		t.Errorf("stale If-Match: %d", code)
	}
	if code, out := ifMatch(owner, "PUT", path, strconv.FormatInt(version, 10)+"0", nil); code != http.StatusPreconditionFailed &&
		code != http.StatusBadRequest {
		t.Errorf("another stale If-Match: %d %v", code, out)
	}

	// the organisation's own portal: owners only, and its addresses checked
	connect := map[string]any{"mode": "external", "external_url": "https://www.acme.test/apps",
		"redirect_uris": []string{"https://www.acme.test/auth/callback"}, "client": "public",
		"post_logout_redirect_uris": []string{"https://www.acme.test/"}}
	if code, out := admin.do("PUT", path, connect); code != http.StatusForbidden {
		t.Errorf("an admin connects a portal: %d %v", code, out)
	}
	if code, out := admin.do("PUT", path, map[string]any{"send_members": true}); code != http.StatusForbidden {
		t.Errorf("an admin sends members away: %d %v", code, out)
	}
	for name, mod := range map[string]func(map[string]any){
		"wildcard":              func(m map[string]any) { m["redirect_uris"] = []string{"https://www.acme.test/*"} },
		"http on a public host": func(m map[string]any) { m["external_url"] = "http://www.acme.test/apps" },
		"no redirect":           func(m map[string]any) { m["redirect_uris"] = []string{} },
		"no client":             func(m map[string]any) { delete(m, "client") },
		"no address":            func(m map[string]any) { delete(m, "external_url") },
		"fragment":              func(m map[string]any) { m["redirect_uris"] = []string{"https://www.acme.test/cb#x"} },
		"user name":             func(m map[string]any) { m["external_url"] = "https://a@www.acme.test/" },
		"send members while builtin": func(m map[string]any) {
			for k := range m {
				delete(m, k)
			}
			m["send_members"] = true
		},
		"addresses without connecting": func(m map[string]any) { m["mode"] = "builtin" },
	} {
		body := map[string]any{}
		for k, v := range connect {
			body[k] = v
		}
		mod(body)
		if code, out := owner.do("PUT", path, body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if e.kcClients() != 0 {
		t.Fatal("a refused registration made a client")
	}

	got = owner.must(http.StatusOK, "PUT", path, connect)
	conn, _ := got["connection"].(map[string]any)
	clientID := "matura-portal-" + tid
	if got["mode"] != "external" || got["connected"] != true || got["client_id"] != clientID ||
		got["send_members"] != false || conn == nil || conn["client_id"] != clientID || conn["client_secret"] != nil ||
		conn["issuer"] != portalIssuer || conn["api_url"] != "http://matura.test" || conn["organisation"] != "acme" ||
		strings.Join(toStrings(got["origins"]), " ") != "https://www.acme.test" {
		t.Fatalf("connected: %v", got)
	}
	kc := e.kcClient(clientID)
	attrs, _ := kc["attributes"].(map[string]any)
	mappers, _ := kc["protocolMappers"].([]any)
	if kc == nil || kc["enabled"] != true || kc["publicClient"] != true || kc["standardFlowEnabled"] != true ||
		kc["directAccessGrantsEnabled"] != false || kc["implicitFlowEnabled"] != false ||
		kc["serviceAccountsEnabled"] != false || kc["fullScopeAllowed"] != false ||
		attrs["pkce.code.challenge.method"] != "S256" || attrs["matura.portal"] != tid ||
		attrs["standard.token.exchange.enabled"] != "false" || len(mappers) != 1 ||
		strings.Join(toStrings(kc["webOrigins"]), " ") != "https://www.acme.test" ||
		strings.Join(toStrings(kc["redirectUris"]), " ") != "https://www.acme.test/auth/callback" ||
		attrs["post.logout.redirect.uris"] != "https://www.acme.test/" {
		t.Fatalf("the client: %v", kc)
	}
	// the same again changes nothing
	again := owner.must(http.StatusOK, "PUT", path, connect)
	if again["version"] != got["version"] {
		t.Errorf("an unchanged PUT made a new version: %v", again)
	}
	// a public client has no secret to rotate; an admin rotates nothing
	if code, out := owner.do("POST", path+":rotate-secret", nil); code != http.StatusConflict {
		t.Errorf("rotating a public client's secret: %d %v", code, out)
	}
	// it becomes confidential: a secret, once, never stored for a replay
	connect["client"] = "confidential"
	code, h, out := raw(t, e.dev, "PUT", path, map[string]string{"X-Matura-Dev-User": owner.user.String()}, connect)
	conn, _ = out["connection"].(map[string]any)
	secret, _ := conn["client_secret"].(string)
	if code != http.StatusOK || secret == "" || h.Get("Cache-Control") != "no-store" || out["client"] != "confidential" ||
		e.kcSecret(kc["id"].(string)) != secret {
		t.Fatalf("to confidential: %d %v %v", code, h, out)
	}
	if code, out := admin.do("POST", path+":rotate-secret", nil); code != http.StatusForbidden {
		t.Errorf("an admin rotates the secret: %d %v", code, out)
	}
	code, h, out = raw(t, e.dev, "POST", path+":rotate-secret", map[string]string{"X-Matura-Dev-User": owner.user.String()}, nil)
	if code != http.StatusOK || out["client_secret"] == secret || out["client_secret"] == "" ||
		h.Get("Cache-Control") != "no-store" || e.kcSecret(kc["id"].(string)) != out["client_secret"] {
		t.Fatalf("rotate: %d %v", code, out)
	}
	// an admin may still change the branding of a connected portal, and sending the portal back unchanged is fine
	body := map[string]any{"accent": "#0d7d72"}
	for k, v := range connect {
		body[k] = v
	}
	admin.must(http.StatusOK, "PUT", path, body)

	// members are sent there: the lists of organisations say so
	owner.must(http.StatusOK, "PUT", path, map[string]any{"send_members": true})
	place := func(c client, list string) any {
		for _, it := range c.must(http.StatusOK, "GET", list, nil)["items"].([]any) {
			if it.(map[string]any)["id"] == tid {
				return it.(map[string]any)["portal"]
			}
		}
		return nil
	}
	want := map[string]any{"mode": "external", "url": "https://www.acme.test/apps"}
	for _, list := range []string{"/v1/me/tenants", "/v1/tenants"} {
		if p, _ := place(member, list).(map[string]any); p["mode"] != want["mode"] || p["url"] != want["url"] {
			t.Errorf("%s: %v", list, p)
		}
	}
	for _, it := range stranger.must(http.StatusOK, "GET", "/v1/me/tenants", nil)["items"].([]any) {
		if p := it.(map[string]any)["portal"].(map[string]any); p["mode"] != "builtin" || p["url"] != "http://matura.test/portal/o/globex" {
			t.Errorf("globex: %v", p)
		}
	}
	// Matura's portal again: only send_members, no mode
	owner.must(http.StatusOK, "PUT", path, map[string]any{"send_members": false})
	if p, _ := place(member, "/v1/me/tenants").(map[string]any); p["mode"] != "builtin" {
		t.Errorf("after send_members off: %v", p)
	}

	// the plan's switch
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+gid+"/plan", map[string]any{"plan": nil,
		"overrides": map[string]any{"features": map[string]any{"external_portal": false}}})
	globexPortal := map[string]any{"mode": "external", "external_url": "https://www.globex.test/apps",
		"redirect_uris": []string{"https://www.globex.test/cb"}, "client": "public"}
	if code, out := stranger.do("PUT", "/v1/tenants/"+gid+"/portal", globexPortal); code != http.StatusForbidden ||
		!strings.HasSuffix(out["type"].(string), ":external-portals-off") {
		t.Errorf("connecting against the plan: %d %v", code, out)
	}
	if got := stranger.must(http.StatusOK, "GET", "/v1/tenants/"+gid+"/portal", nil); got["allowed"] != false {
		t.Errorf("allowed against the plan: %v", got)
	}
	// branding is not the plan's business
	stranger.must(http.StatusOK, "PUT", "/v1/tenants/"+gid+"/portal", map[string]any{"accent": "#2563eb"})

	// the owner disconnects: the client is disabled, the addresses kept
	owner.must(http.StatusNoContent, "DELETE", path+"/external", nil)
	got = owner.must(http.StatusOK, "GET", path, nil)
	if got["mode"] != "builtin" || got["connected"] != false || got["external_url"] != "https://www.acme.test/apps" ||
		got["client_id"] != clientID || e.kcClient(clientID)["enabled"] != false {
		t.Fatalf("disconnected: %v %v", got, e.kcClient(clientID))
	}
	owner.must(http.StatusNoContent, "DELETE", path+"/external", nil) // again: nothing to do
	// connecting again enables the same client
	connect["mode"] = "external"
	owner.must(http.StatusOK, "PUT", path, connect)
	if c := e.kcClient(clientID); c["enabled"] != true || e.kcClients() != 1 {
		t.Fatalf("connected again: %v", c)
	}
	// an operator turns it off; an admin may not
	if code, _ := admin.do("DELETE", path+"/external", nil); code != http.StatusForbidden {
		t.Errorf("an admin disconnects: %d", code)
	}
	if code, _ := owner.do("DELETE", "/admin/v1/tenants/"+tid+"/portal/external", nil); code != http.StatusForbidden {
		t.Errorf("an owner uses the operator's route: %d", code)
	}
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/tenants/"+tid+"/portal/external", nil)
	if c := e.kcClient(clientID); c["enabled"] != false {
		t.Errorf("the operator's switch left the client on: %v", c)
	}
	op.must(http.StatusNotFound, "DELETE", "/admin/v1/tenants/"+uuid.NewString()+"/portal/external", nil)
	log := owner.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/audit?limit=200", nil)
	var actions []string
	for _, ev := range log["items"].([]any) {
		actions = append(actions, ev.(map[string]any)["action"].(string))
	}
	for _, a := range []string{"tenant.portal.updated", "tenant.portal.external.connected",
		"tenant.portal.external.disconnected", "tenant.portal.external.secret_rotated"} {
		if !slices.Contains(actions, a) {
			t.Errorf("no %s in %v", a, actions)
		}
	}
	if b, _ := json.Marshal(log); strings.Contains(string(b), secret) || strings.Contains(string(b), pngLogo[30:]) {
		t.Error("the client secret or the logo is in the audit log")
	}

	// a client with the portal's id that Matura did not make for this organisation is never taken over
	e.fake.Lock()
	for _, c := range e.fake.Clients {
		if c["clientId"] == clientID {
			c["attributes"] = map[string]any{"matura.portal": gid}
		}
	}
	e.fake.Unlock()
	connect["redirect_uris"] = []string{"https://www.acme.test/cb2"}
	if code, out := owner.do("PUT", path, connect); code != http.StatusConflict {
		t.Errorf("taking over a foreign client: %d %v", code, out)
	}
}

func toStrings(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// TestPortalAppsOmitUndeclaredIsolation: a tile says in a line how its app keeps organisations apart, whatever the
// level, and says nothing of an app that declared nothing; its admins still read that.
func TestPortalAppsOmitUndeclaredIsolation(t *testing.T) {
	e := newPortalEnv(t)
	op := client{t: t, srv: e.dev, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login"))
	declared := launchable("wiki", "https://wiki.example.com/login")
	declared["conformance"] = map[string]any{"resources": []any{map[string]any{"name": "pages"}}}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/wiki", declared)
	owner := client{t: t, srv: e.dev, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	for _, app := range []string{"notes", "wiki"} {
		owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+app, nil)
	}
	apps := owner.must(http.StatusOK, "GET", "/v1/portal/acme/apps", nil)["items"].([]any)
	if len(apps) != 2 {
		t.Fatalf("apps: %v", apps)
	}
	if notes := apps[0].(map[string]any); notes["app"] != "notes" || notes["isolation"] != nil {
		t.Errorf("an app that declared nothing: %v", notes)
	}
	iso, _ := apps[1].(map[string]any)["isolation"].(map[string]any)
	if len(iso) != 3 || iso["level"] != "door_only" || iso["label"] != "Door only" || iso["short"] != "Door only" {
		t.Errorf("the tile's isolation line: %v", apps[1])
	}
	data := owner.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/notes/data", nil)
	if iso, _ := data["isolation"].(map[string]any); iso["level"] != "not_declared" || iso["label"] != "Not declared" {
		t.Errorf("what admins read: %v", data)
	}
}

// TestPortalAPI: the Portal API with the console's token and with a portal client's token, the refusals of each, CORS
// and the short address (§1.3, §1.6).
func TestPortalAPI(t *testing.T) {
	e := newPortalEnv(t)
	op := client{t: t, srv: e.dev, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login?org={tenant}"))
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/other", launchable("other", "https://other.example.com/go"))
	plain := launchable("plain", "")
	delete(plain, "launch")
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/plain", plain)
	owner := client{t: t, srv: e.dev, user: ids.New(), name: "Olive Owner"}
	member := client{t: t, srv: e.dev, user: ids.New(), name: "Mo Member"}
	stranger := client{t: t, srv: e.dev, user: ids.New()}
	for _, c := range []client{member, stranger} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	gid := stranger.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	for _, app := range []string{"notes", "other", "plain"} {
		owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/"+app, nil)
	}
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members", map[string]any{"user_id": member.user})
	// the member holds viewer in notes and plain, nothing in other (whatever the default rule gives)
	for _, g := range owner.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/grants", nil)["items"].([]any) {
		g := g.(map[string]any)
		if g["subject_id"] == member.user.String() {
			owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/grants/"+g["id"].(string), nil)
		}
	}
	for _, app := range []string{"notes", "plain"} {
		owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/grants",
			map[string]any{"app": app, "user_id": member.user, "role": "viewer"})
	}
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/portal", map[string]any{"accent": "#2563eb",
		"welcome": "Hello", "logo": pngLogo})

	// the console's token: any organisation the person is an active member of, by name or id
	for _, org := range []string{"acme", tid} {
		got := member.must(http.StatusOK, "GET", "/v1/portal/"+org, nil)
		o := got["organisation"].(map[string]any)
		me := got["me"].(map[string]any)
		links := got["links"].(map[string]any)
		portal := got["portal"].(map[string]any)
		if o["id"] != tid || o["slug"] != "acme" || o["name"] != "Acme" || o["accent"] != "#2563eb" ||
			o["welcome"] != "Hello" || o["logo"] != pngLogo || o["support_url"] != nil ||
			me["id"] != member.user.String() || me["tenant_role"] != "member" || me["name"] != "Mo Member" ||
			links["account"] != "http://matura.test/portal/o/acme/account" ||
			links["organisations"] != "http://matura.test/portal/organisations" || links["manage"] != nil ||
			portal["mode"] != "builtin" || portal["url"] != "http://matura.test/portal/o/acme" {
			t.Errorf("GET /v1/portal/%s: %v", org, got)
		}
	}
	if links := owner.must(http.StatusOK, "GET", "/v1/portal/acme", nil)["links"].(map[string]any); links["manage"] != "http://matura.test/portal/t/"+tid {
		t.Errorf("owner's links: %v", links)
	}
	apps := member.must(http.StatusOK, "GET", "/v1/portal/acme/apps", nil)["items"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["app"] != "notes" ||
		strings.Join(toStrings(apps[0].(map[string]any)["roles"]), ",") != "viewer" {
		t.Errorf("member's apps: %v", apps)
	}
	// an app being set up has no address yet; a ready one has the launcher's
	launcher := launcherItems(member, tid)["notes"]
	switch a := apps[0].(map[string]any); a["state"] {
	case "setting-up":
		if a["url"] != nil || launcher["state"] != "setting-up" {
			t.Errorf("being set up: %v (launcher %v)", a, launcher)
		}
	case "ready":
		if a["url"] != "https://notes.example.com/login?org=acme" {
			t.Errorf("ready: %v", a)
		}
	default:
		t.Errorf("state: %v", a)
	}
	for _, it := range owner.must(http.StatusOK, "GET", "/v1/portal/acme/apps", nil)["items"].([]any) {
		if it.(map[string]any)["app"] == "plain" {
			t.Errorf("an app that cannot be opened is listed to the owner: %v", it)
		}
	}
	// someone else gets the answer of a name that does not exist, also with an operator's role
	for _, c := range []client{stranger, stranger.asOperator()} {
		for _, p := range []string{"/v1/portal/acme", "/v1/portal/acme/apps", "/v1/portal/" + tid, "/v1/portal/nothing",
			"/v1/portal/" + uuid.NewString()} {
			if code, out := c.do("GET", p, nil); code != http.StatusNotFound {
				t.Errorf("%s by a non-member: %d %v", p, code, out)
			}
		}
	}
	// agents are refused
	agent := ids.New()
	if _, err := e.st.UpsertUser(context.Background(), store.UserProfile{ID: agent}); err != nil {
		t.Fatal(err)
	}
	if code, _, out := raw(t, e.dev, "GET", "/v1/portal/acme", map[string]string{"X-Matura-Dev-User": member.user.String(),
		"X-Matura-Dev-Act": agent.String(), "X-Matura-Dev-Tenant": tid}, nil); code != http.StatusForbidden {
		t.Errorf("an agent acting for the member: %d %v", code, out)
	}
	if code, h, _ := raw(t, e.dev, "GET", "/v1/portal/acme", map[string]string{"X-Matura-Dev-User": member.user.String()}, nil); code != http.StatusOK || h.Get("Cache-Control") != "no-store" ||
		h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("headers of the console's answer: %d %v", code, h)
	}
	// the short address, whatever the name
	for slug, want := range map[string]string{"acme": "/portal/o/acme", "nothing": "/portal/o/nothing",
		"a%2F..%2F..%2Fv1": "/portal/o/a%2F..%2F..%2Fv1", "%2F%2Fevil.test": "/portal/o/%2F%2Fevil.test"} {
		code, h, _ := raw(t, e.dev, "GET", "/o/"+slug, nil, nil)
		if code != http.StatusFound || h.Get("Location") != want {
			t.Errorf("/o/%s: %d to %q, want %q", slug, code, h.Get("Location"), want)
		}
	}

	// a portal client's token: nothing until the portal is connected
	mine := e.token(member.user, tid, nil)
	if code, _, out := e.call(mine, "GET", "/v1/portal/acme", ""); code != http.StatusUnauthorized {
		t.Fatalf("before connecting: %d %v", code, out)
	}
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/portal", map[string]any{"mode": "external",
		"external_url": "https://www.acme.test/apps", "redirect_uris": []string{"https://www.acme.test/cb"},
		"client": "public"})
	const origin = "https://www.acme.test"
	for _, org := range []string{"acme", tid} {
		code, h, out := e.call(mine, "GET", "/v1/portal/"+org, origin)
		if code != http.StatusOK || out["me"].(map[string]any)["id"] != member.user.String() ||
			h.Get("Access-Control-Allow-Origin") != origin || h.Get("Access-Control-Allow-Credentials") != "" ||
			!slices.Contains(h.Values("Vary"), "Origin") || h.Get("Cache-Control") != "no-store" {
			t.Errorf("portal token on %s: %d %v %v", org, code, h, out)
		}
	}
	if code, _, out := e.call(mine, "GET", "/v1/portal/acme/apps", origin); code != http.StatusOK || len(out["items"].([]any)) != 1 {
		t.Errorf("portal token, apps: %d %v", code, out)
	}
	// another origin is not named
	if _, h, _ := e.call(mine, "GET", "/v1/portal/acme", "https://evil.test"); h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("another origin named: %v", h)
	}
	// a refusal before the token's portal is known (here a token that does not verify) can be read by a registered
	// origin, so that the portal knows to sign in again; never by another origin
	if code, h, _ := e.call("not-a-token", "GET", "/v1/portal/acme", origin); code != http.StatusUnauthorized ||
		h.Get("Access-Control-Allow-Origin") != origin || !strings.Contains(h.Get("Access-Control-Expose-Headers"), "WWW-Authenticate") {
		t.Errorf("a refused token from the portal's origin: %d %v", code, h)
	}
	if code, h, _ := e.call("not-a-token", "GET", "/v1/portal/acme", "https://evil.test"); code != http.StatusUnauthorized ||
		h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("a refused token from another origin: %d %v", code, h)
	}
	// reading with it records nothing about the person
	if u := member.must(http.StatusOK, "GET", "/v1/me", nil)["user"].(map[string]any); u["email"] == "" {
		t.Errorf("the portal's token changed the profile: %v", u)
	}

	// refused: another organisation, every other route, tokens not exactly this portal's
	stranger.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+gid+"/members", map[string]any{"user_id": member.user})
	for _, p := range []string{"/v1/portal/globex", "/v1/portal/" + gid, "/v1/portal/globex/apps", "/v1/portal/nothing"} {
		if code, _, out := e.call(mine, "GET", p, origin); code != http.StatusUnauthorized {
			t.Errorf("%s with acme's portal token: %d %v", p, code, out)
		}
	}
	tried := 0
	for _, pattern := range e.jwtAPI.Routes() {
		method, path, _ := strings.Cut(pattern, " ")
		if !strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/admin/v1/") &&
			!strings.HasPrefix(path, "/scim/") && !strings.HasPrefix(path, "/internal/") {
			continue
		}
		if pattern == "GET /v1/portal/{org}" || pattern == "GET /v1/portal/{org}/apps" ||
			pattern == "GET /v1/sso/discover" || pattern == "OPTIONS /v1/portal/" ||
			pattern == "GET /v1/launch" { // public: the ticket is the proof, no token is read (launch.go)
			continue
		}
		for strings.Contains(path, "{") {
			i, j := strings.Index(path, "{"), strings.Index(path, "}")
			value := uuid.Nil.String()
			if path[i:j+1] == "{tid}" || path[i:j+1] == "{tenantId}" {
				value = tid
			}
			path = path[:i] + value + path[j+1:]
		}
		tried++
		if code, _, out := e.call(mine, method, path, ""); code != http.StatusUnauthorized {
			t.Errorf("%s with a portal's token: %d %v", pattern, code, out)
		}
	}
	if tried < 100 {
		t.Fatalf("only %d routes tried", tried)
	}
	for _, c := range [][2]string{{"HEAD", "/v1/portal/acme"}, {"POST", "/v1/portal/acme"}, {"DELETE", "/v1/portal/acme"},
		{"GET", "/v1/me"}, {"GET", "/v1/me/tenants"}, {"GET", "/v1/tenants"}, {"GET", "/v1/tenants/" + tid + "/launcher"},
		{"GET", "/v1/tenants/" + tid + "/portal"}} {
		if code, _, out := e.call(mine, c[0], c[1], ""); code != http.StatusUnauthorized {
			t.Errorf("%s %s with a portal's token: %d %v", c[0], c[1], code, out)
		}
	}
	other := "matura-portal-" + gid
	for name, token := range map[string]string{
		"tid of another organisation": e.token(member.user, tid, func(c jwt.MapClaims) { c["tid"] = gid }),
		"no tid":                      e.token(member.user, tid, func(c jwt.MapClaims) { delete(c, "tid") }),
		"issued to another client":    e.token(member.user, tid, func(c jwt.MapClaims) { c["azp"] = "matura-console" }),
		"audience only":               e.token(member.user, tid, func(c jwt.MapClaims) { c["aud"] = []string{"account"} }),
		"another portal's client":     e.token(member.user, tid, func(c jwt.MapClaims) { c["aud"], c["azp"] = other, other }),
		"an app's token":              e.token(member.user, tid, func(c jwt.MapClaims) { c["aud"], c["azp"] = "notes", "notes" }),
		"an agent's":                  e.token(member.user, tid, func(c jwt.MapClaims) { c["kind"] = "agent" }),
		"an agent acting for the member": e.token(member.user, tid, func(c jwt.MapClaims) {
			c["act"] = map[string]any{"sub": agent.String(), "kind": "agent", "client_id": "agent-x"}
		}),
		"ID token":       e.token(member.user, tid, func(c jwt.MapClaims) { c["typ"] = "ID" }),
		"expired":        e.token(member.user, tid, func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }),
		"another issuer": e.token(member.user, tid, func(c jwt.MapClaims) { c["iss"] = "https://evil.test" }),
		"unsigned":       mine[:strings.LastIndex(mine, ".")+1],
	} {
		if code, _, out := e.call(token, "GET", "/v1/portal/acme", origin); code != http.StatusUnauthorized {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	// a person who is no member: the token context gives none, and a left-over one gets the unknown name's answer
	if code, _, out := e.call(e.token(stranger.user, tid, nil), "GET", "/v1/portal/acme", origin); code != http.StatusNotFound {
		t.Errorf("a non-member's token: %d %v", code, out)
	}

	// CORS preflight: a registered origin, any other, and none once disconnected
	pre := func(o string) http.Header {
		t.Helper()
		code, h, _ := raw(t, e.dev, "OPTIONS", "/v1/portal/acme", map[string]string{"Origin": o,
			"Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "authorization"}, nil)
		if code != http.StatusNoContent {
			t.Errorf("preflight from %s: %d", o, code)
		}
		return h
	}
	if h := pre(origin); h.Get("Access-Control-Allow-Origin") != origin || h.Get("Access-Control-Allow-Methods") != "GET" ||
		h.Get("Access-Control-Allow-Headers") != "Authorization" || h.Get("Access-Control-Max-Age") != "600" ||
		h.Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("preflight from the portal: %v", h)
	}
	for _, o := range []string{"https://evil.test", "null", "https://www.acme.test.evil.test", "http://www.acme.test",
		"https://www.acme.test:8443", ""} {
		if h := pre(o); h.Get("Access-Control-Allow-Origin") != "" || h.Get("Access-Control-Allow-Methods") != "" {
			t.Errorf("preflight from %q: %v", o, h)
		}
	}

	// a suspended organisation: its member is told, a non-member is not
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+tid+":suspend", map[string]any{"reason": "test"})
	if code, out := member.do("GET", "/v1/portal/acme", nil); code != http.StatusForbidden ||
		!strings.HasSuffix(out["type"].(string), ":tenant-suspended") {
		t.Errorf("suspended, member: %d %v", code, out)
	}
	if code, _ := stranger.do("GET", "/v1/portal/acme", nil); code != http.StatusNotFound {
		t.Errorf("suspended, non-member: %d", code)
	}
	// (the preflight follows a suspension within a minute, the origin set's refresh: the store's tests cover
	// PortalOrigins leaving suspended organisations out; the real answer above is refused at once)
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+tid+":resume", nil)

	// a deactivated account
	op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+member.user.String(), map[string]any{"status": "deactivated"})
	if code, _, out := e.call(e.token(member.user, tid, func(c jwt.MapClaims) {
		c["iat"] = time.Now().Add(time.Hour).Unix()
	}), "GET", "/v1/portal/acme", origin); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Errorf("deactivated: %d %v", code, out)
	}
	op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+member.user.String(), map[string]any{"status": "active"})

	// disconnected: its tokens stop at once, and so do the preflights
	owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/portal/external", nil)
	later := e.token(member.user, tid, func(c jwt.MapClaims) { c["iat"] = time.Now().Add(10 * time.Second).Unix() })
	if code, h, out := e.call(later, "GET", "/v1/portal/acme", origin); code != http.StatusUnauthorized ||
		h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("after disconnecting: %d %v %v", code, h, out)
	}
	if h := pre(origin); h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("preflight after disconnecting: %v", h)
	}
}

// TestPortalTokensOffInstallation: with MATURA_EXTERNAL_PORTALS=off, a connected portal's tokens are refused and no
// organisation connects one.
func TestPortalTokensOffInstallation(t *testing.T) {
	e := newPortalEnv(t, func(s *api.Server) { s.SetExternalPortals(false) })
	owner := client{t: t, srv: e.dev, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/portal", map[string]any{"mode": "external",
		"external_url": "https://www.acme.test/apps", "redirect_uris": []string{"https://www.acme.test/cb"},
		"client": "public"}) // the development server allows it
	if code, _, out := e.call(e.token(owner.user, tid, nil), "GET", "/v1/portal/acme", ""); code != http.StatusUnauthorized {
		t.Errorf("a token where portals are off: %d %v", code, out)
	}
	code, h, _ := raw(t, e.jwt, "OPTIONS", "/v1/portal/acme", map[string]string{"Origin": "https://www.acme.test"}, nil)
	if code != http.StatusNoContent || h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("preflight where portals are off: %d %v", code, h)
	}
	// and where it is off, connecting is refused
	off, _, _, _ := setupPool(t, func(s *api.Server) { s.SetExternalPortals(false) })
	o := client{t: t, srv: off, user: ids.New()}
	oid := o.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "initech", "name": "Initech"})["id"].(string)
	if code, out := o.do("PUT", "/v1/tenants/"+oid+"/portal", map[string]any{"mode": "external",
		"external_url": "https://www.initech.test/", "redirect_uris": []string{"https://www.initech.test/cb"},
		"client": "public"}); code != http.StatusForbidden {
		t.Errorf("connecting where portals are off: %d %v", code, out)
	}
	if got := o.must(http.StatusOK, "GET", "/v1/tenants/"+oid+"/portal", nil); got["allowed"] != false {
		t.Errorf("allowed where portals are off: %v", got)
	}
}
