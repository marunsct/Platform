// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

const (
	outsideID       = "https://claude.example.test/oauth/client.json"
	canvasResource  = "https://canvas.example.test/mcp"
	drawingResource = "https://drawing.example.test"
)

// outsideWorld is an installation that lets clients of claude.example.test in, with two apps and the organisation Acme,
// owned by alice, in which bob is an editor of both.
type outsideWorld struct {
	t               *testing.T
	op, alice, bob  client
	acme, base, url string
}

func newOutsideWorld(t *testing.T, hosts ...string) *outsideWorld {
	srv, _, _ := setupAgentsPool(t, func(s *api.Server) { s.SetMCPClientHosts(hosts) })
	w := &outsideWorld{t: t, op: client{t: t, srv: srv, user: ids.New(), op: true},
		alice: client{t: t, srv: srv, user: ids.New()}, bob: client{t: t, srv: srv, user: ids.New()}, url: srv.URL}
	drawing := maps.Clone(agentCanvasManifest)
	drawing["slug"], drawing["name"] = "drawing", "Drawing"
	drawing["auth"] = map[string]any{"redirect_uris": []string{"http://localhost:7778/cb"}, "public_client": true,
		"resources": []string{drawingResource}}
	w.op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	w.op.must(http.StatusOK, "PUT", "/admin/v1/apps/drawing", drawing)
	w.bob.must(http.StatusOK, "GET", "/v1/me", nil)
	w.acme, w.base = w.organisation("acme")
	return w
}

// organisation makes one with bob as an editor of both apps.
func (w *outsideWorld) organisation(slug string) (id, base string) {
	id = w.alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
	base = "/v1/tenants/" + id
	w.alice.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": w.bob.user})
	for _, app := range []string{"agentcanvas", "drawing"} {
		w.alice.must(http.StatusOK, "PUT", base+"/apps/"+app, nil)
		w.alice.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": app, "user_id": w.bob.user,
			"role": "editor"})
	}
	return id, base
}

func (w *outsideWorld) allow(base, onOff string) {
	w.t.Helper()
	w.alice.must(http.StatusOK, "PUT", base+"/security-policy", map[string]any{"require_mfa": false, "outside_clients": onOff})
}

func (w *outsideWorld) ask(user uuid.UUID, clientID, resource string) (int, map[string]any) {
	return internalCall(w.t, w.url, "/internal/v1/outside-client", map[string]any{"user_id": user, "client_id": clientID,
		"resource": resource})
}

func (w *outsideWorld) consent(resource, tenant string, days int, perms ...string) (int, map[string]any) {
	return internalCall(w.t, w.url, "/internal/v1/outside-consent", map[string]any{"user_id": w.bob.user,
		"client_id": outsideID, "client_name": "Claude", "resource": resource, "tenant_id": tenant, "permissions": perms,
		"days": days})
}

func (w *outsideWorld) token(resource string) (int, map[string]any) {
	return tokenContext(w.t, w.url, internalToken, map[string]any{"user_id": w.bob.user, "client_id": outsideID,
		"email": "bob@example.test", "audience": resource})
}

func (w *outsideWorld) refused(what, want string, code int, body map[string]any) {
	w.t.Helper()
	if code != http.StatusForbidden || body["error"] != "access_denied" || body["error_description"] != want {
		w.t.Errorf("%s: %d %v, want 403 %s", what, code, body, want)
	}
}

// TestOutsideClientsOffByDefault: neither an installation that names no host nor an organisation whose owner said nothing
// lets an outside client in.
func TestOutsideClientsOffByDefault(t *testing.T) {
	w := newOutsideWorld(t)
	w.allow(w.base, "on")
	code, out := w.ask(w.bob.user, outsideID, canvasResource)
	w.refused("installation off, sign-in", "outside_clients_off", code, out)
	code, out = w.consent(canvasResource, w.acme, 30, "workflow.read")
	w.refused("installation off, consent", "outside_clients_off", code, out)
	code, out = w.token(canvasResource)
	w.refused("installation off, token", "outside_clients_off", code, out)

	w = newOutsideWorld(t, "claude.example.test")
	if p := w.alice.must(http.StatusOK, "GET", w.base+"/security-policy", nil); p["outside_clients"] != "off" {
		t.Errorf("a new organisation: %v", p)
	}
	code, out = w.ask(w.bob.user, outsideID, canvasResource)
	w.refused("organisation off, sign-in", "no_organisation", code, out)
	code, out = w.consent(canvasResource, w.acme, 30, "workflow.read")
	w.refused("organisation off, consent", "no_organisation", code, out)
	code, out = w.token(canvasResource)
	w.refused("organisation off, token", "consent_required", code, out)
}

// TestOutsideClientConsentAndToken: a token holds what was ticked and the person still may do, names the program, and is
// for the one app.
func TestOutsideClientConsentAndToken(t *testing.T) {
	w := newOutsideWorld(t, "*.example.test")
	w.allow(w.base, "on")
	code, q := w.ask(w.bob.user, outsideID, canvasResource+"/")
	orgs, _ := q["organisations"].([]any)
	if code != http.StatusOK || q["consent"] != "needed" || q["app"] != "agentcanvas" ||
		q["client_host"] != "claude.example.test" || len(orgs) != 1 {
		t.Fatalf("the question: %d %v", code, q)
	}
	if perms := orgs[0].(map[string]any)["permissions"].([]any); len(perms) != 3 {
		t.Fatalf("an editor's permissions: %v", perms)
	}
	code, out := w.token(canvasResource)
	w.refused("a token before consent", "consent_required", code, out)

	for what, c := range map[string]struct {
		days  int
		perms []string
	}{"nothing ticked": {30, nil}, "everything": {30, []string{"*"}}, "not theirs": {30, []string{"org.admin"}},
		"for ever": {365, []string{"workflow.read"}}} {
		code, out := w.consent(canvasResource, w.acme, c.days, c.perms...)
		w.refused(what, "invalid_answer", code, out)
	}
	if code, out := w.consent(canvasResource, w.acme, 30, "workflow.read", "run.start"); code != http.StatusOK {
		t.Fatalf("consent: %d %v", code, out)
	}
	if code, q := w.ask(w.bob.user, outsideID, canvasResource); code != http.StatusOK || q["consent"] != "present" {
		t.Errorf("asked again: %d %v", code, q)
	}
	code, c := w.token(canvasResource)
	act, _ := c["act"].(map[string]any)
	if code != http.StatusOK || !slices.Equal(strs(c["perms"]), []string{"run.start", "workflow.read"}) ||
		len(strs(c["roles"])) != 0 || len(strs(c["troles"])) != 0 || c["tid"] != w.acme || c["aud"] != "agentcanvas" ||
		c["kind"] != "human" || act["kind"] != "client" || act["client_id"] != outsideID ||
		act["sub"] != store.OutsideActor(outsideID).String() {
		t.Fatalf("token: %d %v", code, c)
	}
	// no resource: the one app they allowed it
	if code, c := w.token(""); code != http.StatusOK || c["aud"] != "agentcanvas" {
		t.Errorf("no resource: %d %v", code, c)
	}
	// a consent is for one app, and an app is found by its resource alone
	code, c = w.token(drawingResource)
	w.refused("another app's resource", "consent_required", code, c)
	for _, wrong := range []string{"agentcanvas", "https://canvas.example.test", "https://nowhere.example.test/mcp"} {
		code, c = w.token(wrong)
		w.refused("resource "+wrong, "unknown_resource", code, c)
	}
	if code, out := w.consent(drawingResource+"/", w.acme, 1, "workflow.write"); code != http.StatusOK {
		t.Fatalf("consent for the other app: %d %v", code, out)
	}
	if code, c := w.token(drawingResource); code != http.StatusOK || c["aud"] != "drawing" ||
		!slices.Equal(strs(c["perms"]), []string{"workflow.write"}) {
		t.Errorf("the other app: %d %v", code, c)
	}
	code, c = w.token("")
	w.refused("no resource, two apps", "resource_required", code, c)

	// what the person may no longer do, the program may not either
	grants := w.alice.must(http.StatusOK, "GET", w.base+"/grants?limit=100", nil)["items"].([]any)
	for _, g := range grants {
		if g := g.(map[string]any); g["app"] == "agentcanvas" && g["subject_id"] == w.bob.user.String() {
			w.alice.must(http.StatusNoContent, "DELETE", w.base+"/grants/"+g["id"].(string), nil)
		}
	}
	if code, c := w.token(canvasResource); code != http.StatusOK || c["perms"] != nil {
		t.Errorf("after the role went: %d %v", code, c)
	}
}

// TestOutsideTokenRefusals: everything a consent rested on is asked again at every token.
func TestOutsideTokenRefusals(t *testing.T) {
	w := newOutsideWorld(t, "claude.example.test")
	w.allow(w.base, "on")
	if code, out := w.consent(canvasResource, w.acme, 30, "workflow.read"); code != http.StatusOK {
		t.Fatalf("consent: %d %v", code, out)
	}
	works := func(what string) {
		t.Helper()
		if code, c := w.token(canvasResource); code != http.StatusOK {
			t.Fatalf("%s: %d %v", what, code, c)
		}
	}
	works("at first")
	w.allow(w.base, "off")
	code, c := w.token(canvasResource)
	w.refused("the organisation turned it off", "outside_clients_off", code, c)
	w.allow(w.base, "on")
	works("on again")

	body := map[string]any{"user_id": w.bob.user, "client_id": outsideID, "email": "bob@example.test", "acr_level": 1,
		"audience": canvasResource}
	w.alice.asOperator().must(http.StatusOK, "PUT", w.base+"/security-policy", map[string]any{"require_mfa": true})
	code, c = tokenContext(t, w.url, internalToken, body)
	w.refused("a second factor required and absent", "mfa_required", code, c)
	body["acr_level"] = 2
	if code, c := tokenContext(t, w.url, internalToken, body); code != http.StatusOK {
		t.Errorf("with a second factor: %d %v", code, c)
	}
	w.alice.asOperator().must(http.StatusOK, "PUT", w.base+"/security-policy", map[string]any{"require_mfa": false})

	w.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+w.acme+":suspend", map[string]any{"reason": "a test"})
	code, c = w.token(canvasResource)
	w.refused("organisation suspended", "tenant_suspended", code, c)
	w.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+w.acme+":resume", nil)
	works("resumed")

	// leaving the organisation ends the consent: coming back does not bring it back
	w.alice.must(http.StatusNoContent, "DELETE", w.base+"/members/"+w.bob.user.String(), nil)
	code, c = w.token(canvasResource)
	w.refused("no longer a member", "consent_required", code, c)
	w.alice.asOperator().must(http.StatusCreated, "POST", w.base+"/members", map[string]any{"user_id": w.bob.user})
	code, c = w.token(canvasResource)
	w.refused("a member again", "consent_required", code, c)

	// where a program comes from is its document's host, exactly
	for id, want := range map[string]string{
		"https://claude.example.test.evil.test/c.json": "host_not_allowed",
		"https://evil.test/claude.example.test":        "host_not_allowed",
		"https://claude.example.test@evil.test/c.json": "unknown_client",
		"https://sub.claude.example.test/c.json":       "host_not_allowed",
	} {
		code, c := w.ask(w.bob.user, id, canvasResource)
		w.refused(id, want, code, c)
	}
	code, c = w.ask(ids.New(), outsideID, canvasResource)
	w.refused("a stranger", "no_organisation", code, c)
}

// TestOutsideConsentWithdraw: the person, and an owner or admin of the organisation, see a consent and end it at once,
// with its tokens; nobody else does.
func TestOutsideConsentWithdraw(t *testing.T) {
	w := newOutsideWorld(t, "claude.example.test")
	w.allow(w.base, "on")
	grant := func() string {
		t.Helper()
		code, out := w.consent(canvasResource, w.acme, 30, "workflow.read")
		if code != http.StatusOK {
			t.Fatalf("consent: %d %v", code, out)
		}
		return out["id"].(string)
	}
	ended := func(what string) {
		t.Helper()
		code, c := w.token(canvasResource)
		w.refused(what, "consent_required", code, c)
	}
	revoked := func() int {
		t.Helper()
		n := 0
		for _, e := range w.alice.must(http.StatusOK, "GET", w.base+"/audit?limit=100", nil)["items"].([]any) {
			if e.(map[string]any)["action"] == "outside_client.consent_withdrawn" {
				n++
			}
		}
		return n
	}
	id := grant()
	mine := w.bob.must(http.StatusOK, "GET", "/v1/me/client-consents", nil)["items"].([]any)
	if len(mine) != 1 || mine[0].(map[string]any)["client_host"] != "claude.example.test" ||
		mine[0].(map[string]any)["client_name"] != "Claude" {
		t.Fatalf("mine: %v", mine)
	}
	eve := client{t: t, srv: w.bob.srv, user: ids.New()}
	other := eve.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "other", "name": "Other"})["id"].(string)
	for _, path := range []string{"/v1/me/client-consents/" + id, "/v1/tenants/" + other + "/client-consents/" + id} {
		eve.must(http.StatusNotFound, "DELETE", path, nil)
	}
	if code, _ := w.bob.do("GET", w.base+"/client-consents", nil); code != http.StatusForbidden {
		t.Errorf("a member lists the organisation's: %d", code)
	}
	w.bob.must(http.StatusNoContent, "DELETE", "/v1/me/client-consents/"+id, nil)
	ended("withdrawn by the person")

	id = grant()
	if l := w.alice.must(http.StatusOK, "GET", w.base+"/client-consents", nil)["items"].([]any); len(l) != 1 {
		t.Errorf("the organisation's: %v", l)
	}
	w.alice.must(http.StatusNoContent, "DELETE", w.base+"/client-consents/"+id, nil)
	ended("withdrawn by the owner")
	if n := revoked(); n != 2 {
		t.Errorf("%d withdrawals in the audit log", n)
	}

	// a new consent takes the place of the last, also of one in another organisation
	grant()
	beta, base := w.organisation("beta")
	w.allow(base, "on")
	if code, out := w.consent(canvasResource, beta, 7, "run.start"); code != http.StatusOK {
		t.Fatalf("consent in beta: %d %v", code, out)
	}
	if code, c := w.token(canvasResource); code != http.StatusOK || c["tid"] != beta ||
		!slices.Equal(strs(c["perms"]), []string{"run.start"}) {
		t.Errorf("after consenting in beta: %d %v", code, c)
	}
}

// TestOutsideClientRevokesItsTokens: ending a consent revokes the tokens of that program for that person, and no others.
func TestOutsideClientRevokesItsTokens(t *testing.T) {
	srv, _, pool := setupAgentsPool(t, func(s *api.Server) { s.SetMCPClientHosts([]string{"claude.example.test"}) })
	st := store.New(pool)
	st.SetMCPClientHosts([]string{"claude.example.test"})
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + acme
	alice.must(http.StatusOK, "PUT", base+"/apps/agentcanvas", nil)
	alice.must(http.StatusOK, "PUT", base+"/security-policy", map[string]any{"require_mfa": false, "outside_clients": "on"})
	c, err := st.GrantOutsideConsent(context.Background(), store.NewOutsideConsent{ClientName: strings.Repeat("ä ", 90),
		OutsideRequest: store.OutsideRequest{UserID: alice.user, ClientID: outsideID, Resource: canvasResource},
		TenantID:       uuid.MustParse(acme), Permissions: []string{"workflow.read"}, Days: 1})
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(c.ClientName)); n > 80 {
		t.Errorf("a name of %d characters", n)
	}
	alice.must(http.StatusNoContent, "DELETE", "/v1/me/client-consents/"+c.ID.String(), nil)
	all, err := st.RecentRevocations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].UserID != alice.user || all[0].ActorID == nil || *all[0].ActorID != store.OutsideActor(outsideID) {
		t.Errorf("revocations: %+v", all)
	}
}
