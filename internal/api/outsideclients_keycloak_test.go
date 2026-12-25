// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestOutsideClientsAgainstKeycloak plays an outside MCP client, which nobody registered, against a real Keycloak with
// this repository's image and extension and a real maturad: it finds the server's metadata, names the address of its own
// document as client id, sends a person through the sign-in pages, and asks for tokens. The realm is made from the shipped
// file and opened by keycloak/update_realm.py, as an operator would. Needs what TestAgentsAgainstKeycloak needs, and a
// certificate for claude.probe.test that Keycloak trusts (scripts/ci/test-keycloak.sh).
func TestOutsideClientsAgainstKeycloak(t *testing.T) {
	base := strings.TrimRight(os.Getenv("MATURA_TEST_KEYCLOAK_URL"), "/")
	addr, itok := os.Getenv("MATURA_TEST_KEYCLOAK_MATURA_ADDR"), os.Getenv("MATURA_TEST_KEYCLOAK_INTERNAL_TOKEN")
	certFile, keyFile := os.Getenv("MATURA_TEST_CLIENT_CERT"), os.Getenv("MATURA_TEST_CLIENT_KEY")
	if base == "" || addr == "" || itok == "" || certFile == "" || keyFile == "" {
		t.Skip("needs MATURA_TEST_KEYCLOAK_URL, _MATURA_ADDR and _INTERNAL_TOKEN, MATURA_TEST_CLIENT_CERT and _KEY")
	}
	const host, password = "claude.probe.test", "ana-password-123"
	adm := kcMaster(t, base)
	realm := "matura-outside-" + hexOf(4)
	raw, err := os.ReadFile("../../keycloak/realm/matura-realm.json")
	if err != nil {
		t.Fatal(err)
	}
	var export map[string]any
	filled := regexp.MustCompile(`\$\{(MATURA_[A-Z0-9_]+)(:([^}]*))?\}`).ReplaceAllStringFunc(string(raw), func(p string) string {
		switch _, value, given := strings.Cut(strings.Trim(p, "${}"), ":"); {
		case given:
			return value
		case strings.Contains(p, "PUBLIC_URL"):
			return "http://localhost:6001"
		}
		return "integration-test-value-0123456789abcdef"
	})
	if err := json.Unmarshal([]byte(filled), &export); err != nil {
		t.Fatal(err)
	}
	export["realm"] = realm
	users := export["users"].([]any)
	for _, name := range []string{"ana", "bob"} {
		users = append(users, map[string]any{"username": name + "@acme.test", "email": name + "@acme.test",
			"emailVerified": true, "enabled": true, "firstName": name, "lastName": "Test",
			"credentials": []any{map[string]any{"type": "password", "value": password, "temporary": false}}})
	}
	export["users"] = users
	adm.call(t, "POST", "/admin/realms", export, nil, http.StatusCreated)
	t.Cleanup(func() { kcMaster(t, base).call(t, "DELETE", "/admin/realms/"+realm, nil, nil, http.StatusNoContent) })

	// maturad on the address Keycloak's extension calls
	keys, _ := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	kc, err := keycloak.New(keycloak.Config{BaseURL: base, Realm: realm, ClientID: "matura-admin",
		ClientSecret: "integration-test-value-0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(testdb.New(t)), api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.SetMCPClientHosts([]string{host})
	server.EnableInternal(itok)
	server.SetKeycloak(kc, base+"/realms/"+realm)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen on %s: %v", addr, err)
	}
	srv := httptest.NewUnstartedServer(server.Handler())
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	// the programs' documents: one goes back to its own host, one to the person's computer, and asks for every grant
	docs := newDocuments(t, host, certFile, keyFile)
	web, local := docs.url+"/web.json", docs.url+"/local.json"
	const webBack, localBack = "https://" + host + "/callback", "http://127.0.0.1:45671/callback"
	docs.put("/web.json", map[string]any{"client_name": "Claude", "redirect_uris": []string{webBack},
		"grant_types": []string{"authorization_code", "refresh_token"}})
	docs.put("/local.json", map[string]any{"client_name": "Local <b>agent</b>", "redirect_uris": []string{"http://127.0.0.1/callback"},
		"grant_types": []string{"authorization_code", "refresh_token", "password", "implicit",
			"urn:ietf:params:oauth:grant-type:device_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"}})

	// two apps with an MCP server each; ana may read and write in both, bob too
	const notes, tasks = "https://notes.probe.test/mcp", "https://tasks.probe.test"
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	owner := client{t: t, srv: srv, user: ids.New()}
	tb := "/v1/tenants/" + owner.must(http.StatusCreated, "POST", "/v1/tenants",
		map[string]any{"slug": "acme-" + hexOf(3), "name": "Acme"})["id"].(string)
	people := map[string]client{}
	for _, name := range []string{"ana", "bob"} {
		var found []struct{ ID string }
		adm.call(t, "GET", "/admin/realms/"+realm+"/users?exact=true&username="+name+"@acme.test", nil, &found, 200)
		people[name] = client{t: t, srv: srv, user: uuidOf(t, found[0].ID)}
		people[name].must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", tb+"/members", map[string]any{"user_id": found[0].ID})
	}
	for slug, resource := range map[string]string{"notes": notes, "tasks": tasks} {
		m := map[string]any{"slug": slug, "name": slug, "tenancy": map[string]any{"modes": []string{"shared"}, "managers": []string{"app"}},
			"auth": map[string]any{"redirect_uris": []string{"http://localhost:7777/" + slug}, "public_client": true,
				"resources": []string{resource}},
			"permissions": []map[string]any{{"name": slug + ".read", "description": "Read " + slug}, {"name": slug + ".write"}},
			"roles":       []map[string]any{{"name": "editor", "permissions": []string{slug + ".read", slug + ".write"}}}}
		op.must(http.StatusOK, "PUT", "/admin/v1/apps/"+slug, m)
		owner.must(http.StatusOK, "PUT", tb+"/apps/"+slug, nil)
		for _, p := range people {
			owner.must(http.StatusCreated, "POST", tb+"/grants", map[string]any{"app": slug, "user_id": p.user, "role": "editor"})
		}
	}
	allow := func(onOff string) {
		t.Helper()
		owner.must(http.StatusOK, "PUT", tb+"/security-policy", map[string]any{"require_mfa": false, "outside_clients": onOff})
	}
	issuer := base + "/realms/" + realm
	announced := func() []any {
		t.Helper()
		var out []any
		for _, at := range []string{issuer + "/.well-known/openid-configuration",
			issuer + "/.well-known/oauth-authorization-server",
			base + "/.well-known/oauth-authorization-server/realms/" + realm} {
			res, err := http.Get(at)
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			err = json.NewDecoder(res.Body).Decode(&doc)
			res.Body.Close()
			if err != nil || doc["issuer"] != issuer {
				t.Fatalf("%s: %d %v %v", at, res.StatusCode, err, doc["issuer"])
			}
			out = append(out, doc["client_id_metadata_document_supported"])
		}
		return out
	}
	update := func(hosts string) {
		t.Helper()
		cmd := exec.Command("python3", "-I", "-B", "../../keycloak/update_realm.py", "--url", base, "--realm", realm,
			"--mcp-hosts="+hosts, "--apply")
		cmd.Env = append(os.Environ(), "KC_ADMIN_USER=admin", "KC_ADMIN_PASSWORD=admin")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("update_realm.py --mcp-hosts=%s: %v\n%s", hosts, err, out)
		}
	}
	at := func(clientID, back string) *outsideBrowser { return newOutsideBrowser(t, issuer, clientID, back) }

	// 1. the realm as shipped: not announced, not accepted, nothing fetched
	if got := announced(); !slices.Equal(got, []any{nil, nil, nil}) {
		t.Errorf("a realm that accepts no documents announces them: %v", got)
	}
	b := at(web, webBack)
	if b.start(notes); b.status != http.StatusBadRequest || b.back() != nil || docs.hits() != 0 {
		t.Fatalf("a realm that sets nothing: %d %v, %d documents fetched", b.status, b.back(), docs.hits())
	}

	// 2. opened for the one host
	update(host)
	if got := announced(); !slices.Equal(got, []any{true, true, true}) {
		t.Errorf("announced after the realm update: %v", got)
	}
	b = at("https://evil.probe.test/web.json", webBack)
	if b.start(notes); b.status != http.StatusBadRequest || b.back() != nil {
		t.Errorf("a document of another host: %d %v", b.status, b.back())
	}

	// 3. an organisation whose owner said nothing: the person learns why, the program gets no code
	refused := func(what string, b *outsideBrowser, resource, reason string) {
		t.Helper()
		b.start(resource)
		b.signIn("ana@acme.test", password)
		if !strings.Contains(b.text(), reason) {
			t.Errorf("%s: the page does not say %q: %d %s", what, reason, b.status, b.text())
		}
		b.submit("decision", url.Values{"decision": {"refuse"}})
		if got := b.back(); got == nil || got.Get("error") != "access_denied" || got.Has("code") {
			t.Errorf("%s: the program got %v", what, got)
		}
	}
	refused("organisation off", at(web, webBack), notes, "lets outside programs use notes")
	allow("on")
	refused("an app nobody knows", at(web, webBack), "https://elsewhere.probe.test/mcp", "does not know")
	refused("no resource", at(web, webBack), "", "did not say which app")

	// 4. what the document asked for is not what the client is, from the first request on
	b = at(local, localBack)
	b.start(notes)
	if !strings.Contains(b.page, `name="password"`) {
		t.Fatalf("no sign-in page: %d %s", b.status, b.text())
	}
	narrow := func(when, clientID string) {
		t.Helper()
		var found []map[string]any
		kcMaster(t, base).call(t, "GET", "/admin/realms/"+realm+"/clients?clientId="+url.QueryEscape(clientID), nil, &found, 200)
		if len(found) != 1 {
			t.Fatalf("%s: %d clients", when, len(found))
		}
		c := found[0]
		attributes, _ := c["attributes"].(map[string]any)
		for name, want := range map[string]any{"standardFlowEnabled": true, "implicitFlowEnabled": false,
			"directAccessGrantsEnabled": false, "serviceAccountsEnabled": false, "fullScopeAllowed": false, "consentRequired": false} {
			if c[name] != want {
				t.Errorf("%s: %s is %v", when, name, c[name])
			}
		}
		if attributes["pkce.code.challenge.method"] != "S256" || attributes["oauth2.device.authorization.grant.enabled"] != "false" {
			t.Errorf("%s: attributes %v", when, attributes)
		}
		mappers, _ := c["protocolMappers"].([]any)
		if len(mappers) != 1 || mappers[0].(map[string]any)["protocolMapper"] != keycloak.MapperID {
			t.Errorf("%s: mappers %v", when, mappers)
		}
	}
	narrow("after the first request", local)
	tokenURL := issuer + "/protocol/openid-connect/token"
	if code, out := postForm(t, tokenURL, url.Values{"grant_type": {"password"}, "client_id": {local},
		"username": {"ana@acme.test"}, "password": {password}}); code == 200 {
		t.Errorf("the password grant: %v", out)
	}
	if code, out := postForm(t, issuer+"/protocol/openid-connect/auth/device", url.Values{"client_id": {local}}); code == 200 {
		t.Errorf("the device grant: %v", out)
	}
	plain := at(local, localBack)
	plain.noPKCE = true
	if plain.start(notes); plain.back() == nil || plain.back().Get("error") != "invalid_request" {
		t.Errorf("without PKCE: %d %v", plain.status, plain.back())
	}

	// 5. the page, and a token for what was ticked
	b = at(web, webBack)
	b.start(notes)
	b.signIn("ana@acme.test", password)
	for _, want := range []string{host, "Claude", "Read notes", "notes.write", "Acme"} {
		if !strings.Contains(b.text(), want) {
			t.Errorf("the page does not show %q: %s", want, b.text())
		}
	}
	b.submit("permission", url.Values{"decision": {"allow"}, "days": {"30"}})
	if b.back() != nil || !strings.Contains(b.text(), "at least one permission") {
		t.Errorf("nothing ticked: %v %s", b.back(), b.text())
	}
	b.submit("permission", url.Values{"decision": {"allow"}, "days": {"30"}, "permission": {"notes.read"}})
	code := b.back().Get("code")
	if code == "" || b.back().Get("iss") != issuer {
		t.Fatalf("allowed: %d %v %s", b.status, b.back(), b.text())
	}
	if status, out := b.exchange(code, tasks); status != 400 || out["error"] != "invalid_target" {
		t.Errorf("a code for notes used for tasks: %d %v", status, out)
	}
	// the same browser and the same program: allowed already, so no page, and no password either
	b.start(notes)
	status, tok := b.exchange(b.back().Get("code"), notes)
	if status != 200 {
		t.Fatalf("token: %d %v (sent back with %v)", status, tok, b.back())
	}
	ana := people["ana"]
	c := jwtClaims(t, tok["access_token"].(string))
	act, _ := c["act"].(map[string]any)
	if c["sub"] != ana.user.String() || c["aud"] != "notes" || !slices.Equal(strs(c["perms"]), []string{"notes.read"}) ||
		len(strs(c["roles"])) != 0 || len(strs(c["troles"])) != 0 || act["kind"] != "client" || act["client_id"] != web {
		t.Fatalf("the token: %v", c)
	}
	// that token names one app, so another app's verifier refuses it; one for the other app needs its own consent
	if audHas(c["aud"], "tasks") {
		t.Errorf("the token is good at another app: %v", c["aud"])
	}
	refresh := func(from map[string]any, resource string) (int, map[string]any) {
		t.Helper()
		form := url.Values{"grant_type": {"refresh_token"}, "client_id": {web}, "refresh_token": {from["refresh_token"].(string)}}
		if resource != "" {
			form.Set("resource", resource)
		}
		return postForm(t, tokenURL, form)
	}
	if status, out := refresh(tok, tasks); status != 400 || out["error"] != "invalid_target" {
		t.Errorf("refreshed for another app: %d %v", status, out)
	}
	newToken := func(what string) map[string]any {
		t.Helper()
		b.start(notes)
		if b.back() == nil {
			t.Fatalf("%s: %d %s", what, b.status, b.text())
		}
		status, tok := b.exchange(b.back().Get("code"), "")
		if status != 200 {
			t.Fatalf("%s: %d %v", what, status, tok)
		}
		return tok
	}
	tok = newToken("the resource at the sign-in only")
	if status, tok = refresh(tok, ""); status != 200 || jwtClaims(t, tok["access_token"].(string))["aud"] != "notes" {
		t.Fatalf("a refresh that names no resource: %d %v", status, tok)
	}

	// 6. nobody else is let in by ana's answer; a refusal gives no code
	other := at(web, webBack)
	other.start(notes)
	other.signIn("bob@acme.test", password)
	if other.back() != nil || !strings.Contains(other.page, `name="permission"`) {
		t.Fatalf("bob was not asked: %d %v", other.status, other.back())
	}
	other.submit("permission", url.Values{"decision": {"refuse"}})
	if got := other.back(); got == nil || got.Get("error") != "access_denied" || got.Has("code") {
		t.Errorf("bob refused, and the program got %v", got)
	}

	// 7. a program on the person's computer is asked about every time, with a warning, and its name is only text
	for range 2 {
		b2 := at(local, localBack)
		b2.start(notes)
		b2.signIn("ana@acme.test", password)
		if !strings.Contains(b2.page, "matura-outside-loopback") || strings.Contains(b2.page, "<b>agent</b>") {
			t.Fatalf("the page of a local program: %d %s", b2.status, b2.page)
		}
		b2.submit("permission", url.Values{"decision": {"allow"}, "days": {"1"}, "permission": {"notes.write"}})
		if b2.back().Get("code") == "" {
			t.Fatalf("local program: %d %v", b2.status, b2.back())
		}
	}

	// 8. Keycloak reads a document again and again: what it asks for then changes nothing either
	docs.put("/web.json", map[string]any{"client_name": "Claude two", "redirect_uris": []string{webBack},
		"grant_types": []string{"authorization_code", "refresh_token", "password"}, "scope": "openid"})
	read := docs.hits()
	time.Sleep(2500 * time.Millisecond)
	tok = newToken("after the document changed")
	if docs.hits() == read {
		t.Error("the document was not read again")
	}
	narrow("after the document changed", web)

	// 9. the organisation turns it off, and on again
	allow("off")
	if status, out := refresh(tok, notes); status != 400 || out["error"] != "invalid_grant" {
		t.Errorf("a refresh with the organisation off: %d %v", status, out)
	}
	allow("on")
	tok = newToken("on again")

	// 10. ana disconnects the program: its next refresh fails, and the next sign-in asks her
	for _, item := range ana.must(http.StatusOK, "GET", "/v1/me/client-consents", nil)["items"].([]any) {
		if item := item.(map[string]any); item["client_id"] == web {
			ana.must(http.StatusNoContent, "DELETE", "/v1/me/client-consents/"+item["id"].(string), nil)
		}
	}
	if status, out := refresh(tok, notes); status != 400 || out["error"] != "invalid_grant" {
		t.Errorf("a refresh after she disconnected it: %d %v", status, out)
	}
	if b.start(notes); b.back() != nil || !strings.Contains(b.page, `name="permission"`) {
		t.Errorf("after she disconnected it: %d %v", b.status, b.back())
	}

	// 11. closed again
	update("")
	if got := announced(); !slices.Equal(got, []any{nil, nil, nil}) {
		t.Errorf("announced after closing: %v", got)
	}
	docs.put("/late.json", map[string]any{"client_name": "Late", "redirect_uris": []string{webBack}})
	b = at(docs.url+"/late.json", webBack)
	if b.start(notes); b.status != http.StatusBadRequest || b.back() != nil {
		t.Errorf("a new document after closing: %d %v", b.status, b.back())
	}
}

// documents serves client metadata documents over TLS.
type documents struct {
	url   string
	mu    sync.Mutex
	docs  map[string]map[string]any
	reads int
}

func newDocuments(t *testing.T, host, certFile, keyFile string) *documents {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	d := &documents{docs: map[string]map[string]any{}}
	srv := httptest.NewUnstartedServer(d)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	d.url = "https://" + net.JoinHostPort(host, port)
	return d
}

func (d *documents) put(path string, doc map[string]any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	doc["client_id"], doc["token_endpoint_auth_method"] = d.url+path, "none"
	d.docs[path] = doc
}

func (d *documents) hits() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reads
}

func (d *documents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	doc := d.docs[r.URL.Path]
	if doc == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "max-age=1")
	_ = json.NewEncoder(w).Encode(doc)
}

// outsideBrowser is a person's browser at the sign-in of one outside client.
type outsideBrowser struct {
	t                      *testing.T
	issuer, clientID, redi string
	noPKCE                 bool
	http                   *http.Client
	verifier               string
	status                 int
	at                     *url.URL
	page                   string
}

// plainJar keeps cookies that are for https only too: Keycloak counts this machine as secure, over plain http.
type plainJar struct{ *cookiejar.Jar }

func (j plainJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	for _, c := range cookies {
		c.Secure = false
	}
	j.Jar.SetCookies(u, cookies)
}

func newOutsideBrowser(t *testing.T, issuer, clientID, redirect string) *outsideBrowser {
	jar, _ := cookiejar.New(nil)
	home, _ := url.Parse(issuer)
	return &outsideBrowser{t: t, issuer: issuer, clientID: clientID, redi: redirect, http: &http.Client{Jar: plainJar{jar},
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			if req.URL.Host != home.Host {
				return http.ErrUseLastResponse
			}
			return nil
		}}}
}

func (b *outsideBrowser) keep(res *http.Response, err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	b.status, b.at, b.page = res.StatusCode, res.Request.URL, string(raw)
	if to, err := res.Location(); err == nil {
		b.at = to
	}
}

// start sends the authorisation request, with the resource when there is one.
func (b *outsideBrowser) start(resource string) {
	b.t.Helper()
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	b.verifier = base64.RawURLEncoding.EncodeToString(secret)
	sum := sha256.Sum256([]byte(b.verifier))
	q := url.Values{"client_id": {b.clientID}, "redirect_uri": {b.redi}, "response_type": {"code"}, "scope": {"openid"},
		"state": {"s"}}
	if !b.noPKCE {
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	if resource != "" {
		q.Set("resource", resource)
	}
	b.keep(b.http.Get(b.issuer + "/protocol/openid-connect/auth?" + q.Encode()))
}

// back is what the program was sent back with; nil while the browser is at Keycloak.
func (b *outsideBrowser) back() url.Values {
	if strings.HasPrefix(b.at.String(), b.issuer) {
		return nil
	}
	return b.at.Query()
}

var (
	formRE   = regexp.MustCompile(`(?s)<form[^>]*>.*?</form>`)
	actionRE = regexp.MustCompile(`<form[^>]*\saction="([^"]*)"`)
	hiddenRE = regexp.MustCompile(`<input type="hidden" name="(organisation)" value="([^"]*)"`)
	tagRE    = regexp.MustCompile(`(?s)<(script|style).*?</(script|style)>|<[^>]*>`)
)

// text is what the page says.
func (b *outsideBrowser) text() string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRE.ReplaceAllString(b.page, " "))), " ")
}

// submit sends the page's form that has a field of this name.
func (b *outsideBrowser) submit(field string, values url.Values) {
	b.t.Helper()
	for _, form := range formRE.FindAllString(b.page, -1) {
		action := actionRE.FindStringSubmatch(form)
		if action == nil || !strings.Contains(form, `name="`+field+`"`) {
			continue
		}
		if m := hiddenRE.FindStringSubmatch(form); m != nil {
			values.Set(m[1], m[2])
		}
		b.keep(b.http.PostForm(html.UnescapeString(action[1]), values))
		return
	}
	b.t.Fatalf("no form with %s on the page (%d): %s", field, b.status, b.text())
}

func (b *outsideBrowser) signIn(email, password string) {
	b.t.Helper()
	b.submit("password", url.Values{"username": {email}, "password": {password}})
}

func (b *outsideBrowser) exchange(code, resource string) (int, map[string]any) {
	b.t.Helper()
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {b.clientID}, "code": {code},
		"redirect_uri": {b.redi}, "code_verifier": {b.verifier}}
	if resource != "" {
		form.Set("resource", resource)
	}
	return postForm(b.t, b.issuer+"/protocol/openid-connect/token", form)
}
