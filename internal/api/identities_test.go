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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/social"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// linking is a server whose social providers are those of settings, already on in the fake Keycloak.
type linking struct {
	srv  *httptest.Server
	fake *keycloaktest.Server
	pool *pgxpool.Pool
}

func setupLinking(t *testing.T, settings api.SocialSettings) linking {
	t.Helper()
	pool := testdb.New(t)
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	fake := keycloaktest.New(t)
	fake.Flows = append(fake.Flows, social.FirstLoginFlow, social.PostLoginFlow)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(pool), api.DevAuthenticator{}, keys, slog.New(slog.DiscardHandler))
	server.SetKeycloak(kc, "https://id.example.test/realms/matura")
	server.SetInvitations(api.Invitations{PublicURL: "https://matura.example.test"})
	server.SetSocial(settings)
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	want := map[string]string{"google": social.Off, "github": social.Off}
	if settings.Google.ClientID != "" {
		want["google"] = social.On
	}
	if settings.GitHub.ClientID != "" {
		want["github"] = social.On
	}
	if want["google"] == social.On || want["github"] == social.On {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { server.RunSocial(ctx, nil); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
	}
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := op.must(http.StatusOK, "GET", "/admin/v1/stats", nil)["social"].(map[string]any)
		if got["google"] == want["google"] && got["github"] == want["github"] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("providers never reached %v: %v", want, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return linking{srv: srv, fake: fake, pool: pool}
}

var bothProviders = api.SocialSettings{Google: api.SocialProvider{ClientID: "g.apps", ClientSecret: "g-secret"},
	GitHub: api.SocialProvider{ClientID: "gh-app", ClientSecret: "gh-secret"}}

// account gives the person an account in the fake Keycloak, under their Matura id.
func (l linking) account(c client) {
	l.fake.Lock()
	defer l.fake.Unlock()
	l.fake.Accounts[c.user.String()] = map[string]any{"id": c.user.String(), "username": emailOf(c),
		"email": emailOf(c), "emailVerified": true, "enabled": true}
}

// call is a request as c, with a sign-in that happened signedIn ago and, when secondFactor, showed a second factor.
func (l linking) call(c client, method, path string, signedIn time.Duration, secondFactor bool) (int, http.Header,
	map[string]any) {
	c.t.Helper()
	h := map[string]string{"X-Matura-Dev-Auth-Time": strconv.FormatInt(time.Now().Add(-signedIn).Unix(), 10)}
	if !secondFactor {
		h["X-Matura-Dev-Second-Factor"] = "false"
	}
	if c.email != "" { // raw sends the address made from the id otherwise
		h["X-Matura-Dev-Email"] = c.email
	}
	code, header, body := c.raw(method, path, h)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return code, header, out
}

func (l linking) identities(c client) map[string]any {
	c.t.Helper()
	code, _, out := l.call(c, "GET", "/v1/me/identities", 0, true)
	if code != http.StatusOK {
		c.t.Fatalf("GET /v1/me/identities: %d %v", code, out)
	}
	return out
}

// linkedProvider is the row of alias in a GET /v1/me/identities answer, or nil.
func linkedProvider(out map[string]any, alias string) map[string]any {
	for _, p := range out["providers"].([]any) {
		if p.(map[string]any)["alias"] == alias {
			return p.(map[string]any)
		}
	}
	return nil
}

// identityEvents are the account.identity.* records of the tenant's log (nil: the installation's), oldest first, as
// "<action> <provider> <external user name> <source>".
func (l linking) identityEvents(t *testing.T, tid string) []string {
	t.Helper()
	out := []string{}
	err := pgx.BeginFunc(context.Background(), l.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		q := `SELECT action || ' ' || (data->>'provider') || ' ' || (data->>'external_username') || ' ' ||
			(data->>'source') FROM audit_event WHERE action LIKE 'account.identity.%' AND tenant_id IS NULL ORDER BY id`
		args := []any{}
		if tid != "" {
			q = strings.Replace(q, "tenant_id IS NULL", "tenant_id = $1", 1)
			args = append(args, tid)
		}
		rows, err := tx.Query(context.Background(), q, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// mails are the subjects and bodies queued to the address, oldest first.
func (l linking) mails(t *testing.T, to string) []queued {
	t.Helper()
	var out []queued
	err := pgx.BeginFunc(context.Background(), l.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(context.Background(), `SELECT to_address, subject, body_text FROM email_outbox
			WHERE to_address = $1 ORDER BY id`, to)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (queued, error) {
			var q queued
			return q, r.Scan(&q.to, &q.subject, &q.body)
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestMyIdentities: the account page's list of sign-in methods, and what a link made at Keycloak (the portal's
// connect, or Keycloak's own page) leads to: one audit record in the installation's log and each organisation's,
// and one mail (docs/review/2026-11-30-portals-roles-linking.md §3.3).
func TestMyIdentities(t *testing.T) {
	l := setupLinking(t, bothProviders)
	alice := client{t: t, srv: l.srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	l.account(alice)
	l.fake.AddCredential(alice.user.String(), keycloak.CredentialPassword, "")

	out := l.identities(alice)
	if out["password"] != true || out["passkeys"] != 0.0 || out["can_link"] != true || out["reason"] != nil ||
		len(out["providers"].([]any)) != 2 || len(out["organisation_sso"].([]any)) != 0 {
		t.Fatalf("nothing linked: %v", out)
	}
	if g := linkedProvider(out, "google"); g["name"] != "Google" || g["linked"] != false || g["enabled"] != true ||
		g["can_unlink"] != false || g["username"] != nil || g["since"] != nil {
		t.Fatalf("google, not linked: %v", g)
	}

	// connected at Keycloak (kc_action=idp_link:google); the portal syncs on its return
	l.fake.Link(alice.user.String(), "google", "g-123", "alice@gmail.com")
	code, _, out := l.call(alice, "POST", "/v1/me/identities:sync", time.Hour, false)
	if code != http.StatusOK {
		t.Fatalf("sync: %d %v", code, out)
	}
	g := linkedProvider(out, "google")
	if g["linked"] != true || g["username"] != "alice@gmail.com" || g["since"] == nil || g["can_unlink"] != true ||
		g["reason"] != nil {
		t.Fatalf("google, linked: %v", g)
	}
	l.identities(alice) // seen again: nothing new
	for _, chain := range []string{tid, ""} {
		if got := l.identityEvents(t, chain); strings.Join(got, ";") != "account.identity.linked google alice@gmail.com keycloak" {
			t.Fatalf("log %q: %v", chain, got)
		}
	}
	mails := l.mails(t, emailOf(alice))
	if len(mails) != 1 || mails[0].subject != "Google was connected to your Matura account" ||
		!strings.Contains(mails[0].body, "alice@gmail.com") ||
		!strings.Contains(mails[0].body, "If this was not you, change your password and sign out everywhere") ||
		!strings.Contains(mails[0].body, "https://matura.example.test/portal/account") {
		t.Fatalf("mail: %+v", mails)
	}

	// a link made and another removed on Keycloak's own page are recorded when next seen
	l.fake.Link(alice.user.String(), "github", "gh-9", "alice-gh")
	l.identities(alice)
	l.fake.Unlink(alice.user.String(), "github")
	if out := l.identities(alice); linkedProvider(out, "github")["linked"] != false {
		t.Fatalf("github after it was removed elsewhere: %v", out)
	}
	if got := l.identityEvents(t, tid); strings.Join(got, ";") != "account.identity.linked google alice@gmail.com keycloak;"+
		"account.identity.linked github alice-gh keycloak;account.identity.unlinked github alice-gh keycloak" {
		t.Fatalf("log: %v", got)
	}
	if got := l.mails(t, emailOf(alice)); len(got) != 3 || got[2].subject != "GitHub was disconnected from your Matura account" {
		t.Fatalf("mails: %+v", got)
	}

	// passkeys are counted; an organisation's own provider is not one of the providers
	l.fake.AddCredential(alice.user.String(), keycloak.CredentialPasskey, "laptop")
	l.fake.Link(alice.user.String(), "t-acme", "x", "alice@acme.test")
	out = l.identities(alice)
	if out["passkeys"] != 1.0 || len(out["providers"].([]any)) != 2 {
		t.Fatalf("passkey and an organisation's provider: %v", out)
	}
	if got := l.identityEvents(t, tid); len(got) != 3 {
		t.Fatalf("an organisation's provider was recorded as a social link: %v", got)
	}

	// agents and delegated tokens may not read or change a person's sign-in methods
	code, _, body := alice.raw("GET", "/v1/me/identities", map[string]string{"X-Matura-Dev-Act": ids.New().String()})
	if code != http.StatusForbidden {
		t.Fatalf("an agent read sign-in methods: %d %s", code, body)
	}
	code, _, body = alice.raw("DELETE", "/v1/me/identities/google", map[string]string{"X-Matura-Dev-Act": ids.New().String()})
	if code != http.StatusForbidden || len(l.fake.Links(alice.user.String())) != 2 {
		t.Fatalf("an agent disconnected google: %d %s", code, body)
	}

	// the person's export lists the links as Matura last saw them
	export := alice.must(http.StatusOK, "GET", "/v1/me/export", nil)
	if list, _ := export["identities"].([]any); len(list) != 1 || list[0].(map[string]any)["alias"] != "google" {
		t.Fatalf("export: %v", export["identities"])
	}
}

// TestUnlinkMyIdentity: disconnecting needs a sign-in from the last five minutes, the second factor when the account
// has one, and another way in; it is recorded and announced, and only the caller's own link goes (decision D7).
func TestUnlinkMyIdentity(t *testing.T) {
	l := setupLinking(t, bothProviders)
	alice := client{t: t, srv: l.srv, user: ids.New()}
	bob := client{t: t, srv: l.srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	for _, c := range []client{alice, bob} {
		l.account(c)
	}
	l.fake.AddCredential(alice.user.String(), keycloak.CredentialPassword, "")
	l.fake.Link(alice.user.String(), "google", "g-1", "alice@gmail.com")
	l.fake.Link(alice.user.String(), "github", "gh-1", "alice-gh")

	// only Google and GitHub, and only what is linked
	for _, alias := range []string{"t-acme", "keycloak-oidc", "GOOGLE"} {
		if code, _, out := l.call(alice, "DELETE", "/v1/me/identities/"+alias, 0, true); code != http.StatusNotFound {
			t.Fatalf("DELETE %s: %d %v", alias, code, out)
		}
	}
	// bob has no google link of his own; alice's stays
	if code, _, out := l.call(bob, "DELETE", "/v1/me/identities/google", 0, true); code != http.StatusNotFound ||
		len(l.fake.Links(alice.user.String())) != 2 {
		t.Fatalf("bob's DELETE: %d %v", code, out)
	}

	// a sign-in older than five minutes, or none known: sign in again
	for _, age := range []time.Duration{6 * time.Minute, 24 * time.Hour} {
		code, h, out := l.call(alice, "DELETE", "/v1/me/identities/google", age, true)
		if code != http.StatusUnauthorized || out["type"] != "https://matura.dev/problems/insufficient-user-authentication" ||
			out["max_age"] != 300.0 || out["acr_values"] != nil {
			t.Fatalf("stale sign-in (%s): %d %v", age, code, out)
		}
		if w := h.Get("WWW-Authenticate"); !strings.Contains(w, `error="insufficient_user_authentication"`) ||
			!strings.Contains(w, `max_age="300"`) || strings.Contains(w, "acr_values") {
			t.Fatalf("challenge: %s", w)
		}
	}
	if len(l.fake.Links(alice.user.String())) != 2 {
		t.Fatal("a stale sign-in disconnected google")
	}

	// with a second factor on the account, the sign-in must have used it
	l.fake.AddCredential(alice.user.String(), keycloak.CredentialOTP, "phone")
	code, h, out := l.call(alice, "DELETE", "/v1/me/identities/google", time.Minute, false)
	if code != http.StatusUnauthorized || out["acr_values"] != "2" || out["max_age"] != 300.0 ||
		!strings.Contains(h.Get("WWW-Authenticate"), `acr_values="2"`) {
		t.Fatalf("no second factor shown: %d %v %s", code, out, h.Get("WWW-Authenticate"))
	}
	code, _, out = l.call(alice, "DELETE", "/v1/me/identities/google", 4*time.Minute, true)
	if code != http.StatusNoContent {
		t.Fatalf("disconnect: %d %v", code, out)
	}
	if got := l.fake.Links(alice.user.String()); strings.Join(got, ",") != "github" {
		t.Fatalf("links after disconnecting google: %v", got)
	}
	if got := l.identityEvents(t, tid); strings.Join(got, ";") != "account.identity.linked github alice-gh keycloak;"+
		"account.identity.linked google alice@gmail.com keycloak;account.identity.unlinked google alice@gmail.com matura" {
		t.Fatalf("log: %v", got)
	}
	mails := l.mails(t, emailOf(alice))
	if last := mails[len(mails)-1]; len(mails) != 3 || last.subject != "Google was disconnected from your Matura account" ||
		!strings.Contains(last.body, "alice@gmail.com") {
		t.Fatalf("mails: %+v", mails)
	}
	if code, _, _ := l.call(alice, "DELETE", "/v1/me/identities/google", 0, true); code != http.StatusNotFound {
		t.Fatalf("disconnecting it again: %d", code)
	}
}

// TestLastSignInMethod: nobody disconnects the last way into their account: a password, a passkey, or another linked
// provider that is on. A provider the operator turned off is shown, can be disconnected, and is no way in.
func TestLastSignInMethod(t *testing.T) {
	l := setupLinking(t, api.SocialSettings{Google: bothProviders.Google}) // GitHub is off
	bob := client{t: t, srv: l.srv, user: ids.New()}
	l.account(bob)
	l.fake.Link(bob.user.String(), "google", "g-2", "bob@gmail.com") // an account Google made: no password

	out := l.identities(bob)
	if out["password"] != false || len(out["providers"].([]any)) != 1 {
		t.Fatalf("google only: %v", out)
	}
	if g := linkedProvider(out, "google"); g["can_unlink"] != false || g["reason"] != "last-sign-in-method" {
		t.Fatalf("google, the only way in: %v", g)
	}
	// refused whatever the sign-in: re-authenticating would not help
	for _, age := range []time.Duration{0, time.Hour} {
		code, _, out := l.call(bob, "DELETE", "/v1/me/identities/google", age, true)
		if code != http.StatusConflict || out["type"] != "https://matura.dev/problems/last-sign-in-method" {
			t.Fatalf("last method (signed in %s ago): %d %v", age, code, out)
		}
	}

	// GitHub, turned off, is listed and can go, but does not let bob in
	l.fake.Link(bob.user.String(), "github", "gh-2", "bob-gh")
	out = l.identities(bob)
	gh := linkedProvider(out, "github")
	if gh == nil || gh["enabled"] != false || gh["linked"] != true || gh["can_unlink"] != true {
		t.Fatalf("github, off: %v", out)
	}
	if g := linkedProvider(out, "google"); g["can_unlink"] != false {
		t.Fatalf("an off provider counted as a way in: %v", g)
	}
	if code, _, out := l.call(bob, "DELETE", "/v1/me/identities/google", 0, true); code != http.StatusConflict {
		t.Fatalf("google with github off: %d %v", code, out)
	}

	// a passkey is a way in
	l.fake.AddCredential(bob.user.String(), keycloak.CredentialPasskey, "phone")
	if g := linkedProvider(l.identities(bob), "google"); g["can_unlink"] != true {
		t.Fatalf("google with a passkey: %v", g)
	}
	if code, _, out := l.call(bob, "DELETE", "/v1/me/identities/github", 0, true); code != http.StatusNoContent {
		t.Fatalf("github, off: %d %v", code, out)
	}
	if code, _, out := l.call(bob, "DELETE", "/v1/me/identities/google", 0, true); code != http.StatusNoContent {
		t.Fatalf("google, with a passkey: %d %v", code, out)
	}
	if got := l.fake.Links(bob.user.String()); len(got) != 0 {
		t.Fatalf("links: %v", got)
	}
}

// TestIdentitiesSSOOnlyAndNoProviders: an address an organisation keeps to its own sign-in cannot connect Google or
// GitHub, and sees that organisation's sign-in read-only; with no provider on, there is nothing to connect.
func TestIdentitiesSSOOnlyAndNoProviders(t *testing.T) {
	l := setupLinking(t, bothProviders)
	owner := client{t: t, srv: l.srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	ann := client{t: t, srv: l.srv, user: ids.New(), email: "ann@acme.test"}
	ann.must(http.StatusOK, "GET", "/v1/me", nil)
	err := pgx.BeginFunc(context.Background(), l.pool, func(tx pgx.Tx) error {
		ctx := context.Background()
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
			VALUES ($1, 'acme.test', 'challenge', now(), 1)`, tid); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, config, version,
			sso_only) VALUES ($1, 't-acme', 'oidc', 'Acme', '{}', 1, true)`, tid); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
			VALUES ($1, $2, 'member', 'active', 1)`, tid, ann.user)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	l.account(ann)
	l.fake.Link(ann.user.String(), "t-acme", "acme-ann", "ann@acme.test")
	out := l.identities(ann)
	orgs := out["organisation_sso"].([]any)
	if out["can_link"] != false || out["reason"] != "sso-only" || len(orgs) != 1 ||
		orgs[0].(map[string]any)["organisation"] != "Acme" || orgs[0].(map[string]any)["organisation_id"] != tid ||
		orgs[0].(map[string]any)["linked"] != true {
		t.Fatalf("single sign-on only: %v", out)
	}
	if code, _, _ := l.call(ann, "DELETE", "/v1/me/identities/t-acme", 0, true); code != http.StatusNotFound ||
		len(l.fake.Links(ann.user.String())) != 1 {
		t.Fatal("an organisation's provider was disconnected")
	}

	none := setupLinking(t, api.SocialSettings{})
	carl := client{t: t, srv: none.srv, user: ids.New()}
	none.account(carl)
	none.fake.AddCredential(carl.user.String(), keycloak.CredentialPassword, "")
	if out := none.identities(carl); len(out["providers"].([]any)) != 0 || out["password"] != true {
		t.Fatalf("no provider on: %v", out)
	}
}

// TestIdentitiesKeycloakFailing: when Keycloak does not answer, nothing is recorded or disconnected, and the answer
// says the identity service failed.
func TestIdentitiesKeycloakFailing(t *testing.T) {
	l := setupLinking(t, bothProviders)
	alice := client{t: t, srv: l.srv, user: ids.New()}
	l.account(alice)
	l.fake.AddCredential(alice.user.String(), keycloak.CredentialPassword, "")
	l.fake.Link(alice.user.String(), "google", "g-1", "alice@gmail.com")
	l.fake.Lock()
	l.fake.FederatedDown = true
	l.fake.Unlock()
	for _, m := range []string{"GET /v1/me/identities", "POST /v1/me/identities:sync", "DELETE /v1/me/identities/google"} {
		method, path, _ := strings.Cut(m, " ")
		if code, _, out := l.call(alice, method, path, 0, true); code < 500 {
			t.Fatalf("%s with Keycloak failing: %d %v", m, code, out)
		}
	}
	if got := l.identityEvents(t, ""); len(got) != 0 || len(l.fake.Links(alice.user.String())) != 1 {
		t.Fatalf("recorded %v", got)
	}
}

// TestDisconnectsAtOnce: Google and GitHub disconnected at the same time by someone with no other way in: one goes,
// the other is refused, since each would otherwise count the other as the way in that remains.
func TestDisconnectsAtOnce(t *testing.T) {
	l := setupLinking(t, bothProviders)
	bob := client{t: t, srv: l.srv, user: ids.New()}
	l.account(bob)
	l.fake.Link(bob.user.String(), "google", "g-3", "bob@gmail.com")
	l.fake.Link(bob.user.String(), "github", "gh-3", "bob-gh")
	l.identities(bob)
	codes := make(chan int, 2)
	for _, alias := range []string{"google", "github"} {
		go func() {
			code, _, _ := l.call(bob, "DELETE", "/v1/me/identities/"+alias, 0, true)
			codes <- code
		}()
	}
	got := []int{<-codes, <-codes}
	if got[0]+got[1] != http.StatusNoContent+http.StatusConflict || len(l.fake.Links(bob.user.String())) != 1 {
		t.Fatalf("answers %v, links left %v", got, l.fake.Links(bob.user.String()))
	}
}
