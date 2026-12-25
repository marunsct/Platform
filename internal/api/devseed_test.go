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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// quickstartSeed is the file the quick start gives maturad.
const quickstartSeed = "../../deploy/compose/quickstart-seed.json"

type seedSetup struct {
	server *api.Server
	srv    *httptest.Server
	kc     *keycloaktest.Server
	st     *store.Store
	pool   *pgxpool.Pool
	log    *bytes.Buffer
}

// quickstartInstall is an installation as the quick start runs it, with a fake Keycloak.
func quickstartInstall() readiness.Install {
	return readiness.Install{Env: "development", Auth: "oidc", PublicURL: "http://localhost:6001"}
}

// setupSeed is an empty installation of the given kind.
func setupSeed(t *testing.T, install readiness.Install) seedSetup {
	t.Helper()
	pool := testdb.New(t)
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	st := store.New(pool)
	server := api.New(st, api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(&log, nil)))
	server.SetKeycloak(kc, "http://localhost:6002/realms/matura")
	server.SetReadiness(install)
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return seedSetup{server: server, srv: srv, kc: fake, st: st, pool: pool, log: &log}
}

// state is all the seed could have changed: how much maturad's tables hold, and the realm's accounts, roles and clients.
func (s seedSetup) state(t *testing.T) string {
	t.Helper()
	var rows string
	if err := s.pool.QueryRow(context.Background(), `WITH scope AS MATERIALIZED
		(SELECT set_config('matura.scope', 'operator', false))
		SELECT concat_ws(' ', (SELECT count(*) FROM scope), (SELECT count(*) FROM tenant), (SELECT count(*) FROM app_user),
		(SELECT count(*) FROM app), (SELECT count(*) FROM membership), (SELECT count(*) FROM audit_event))`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	s.kc.Lock()
	defer s.kc.Unlock()
	raw, err := json.Marshal([]any{rows, s.kc.Accounts, s.kc.RealmRoles, s.kc.Clients})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (s seedSetup) person(t *testing.T, email string) client {
	t.Helper()
	s.kc.Lock()
	defer s.kc.Unlock()
	for id, a := range s.kc.Accounts {
		if a["email"] == email {
			return client{t: t, srv: s.srv, user: uuid.MustParse(id), email: email, name: a["firstName"].(string) + " " +
				a["lastName"].(string)}
		}
	}
	t.Fatalf("no account of %s", email)
	return client{}
}

// TestSeedDevelopmentEmptyInstallation: the quick start's own file gives an empty installation three people who can
// sign in, an organisation, and an app its member can open.
func TestSeedDevelopmentEmptyInstallation(t *testing.T) {
	s := setupSeed(t, quickstartInstall())
	if err := s.server.SeedDevelopment(context.Background(), quickstartSeed); err != nil {
		t.Fatal(err)
	}
	passwords := map[string]string{"olga@quickstart.test": "quickstart-olga-1", "ana@quickstart.test": "quickstart-ana-1",
		"ben@quickstart.test": "quickstart-ben-1"}
	for email, password := range passwords {
		p := s.person(t, email)
		raw, _ := json.Marshal(s.kc.Account(p.user.String()))
		var a keycloak.Account
		if err := json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}
		if a.Username != email || !a.EmailVerified || !a.Enabled || a.FirstName == "" || a.LastName == "" ||
			len(a.RequiredActions) != 0 || len(a.Credentials) != 1 ||
			a.Credentials[0] != (keycloak.PasswordCredential{Type: "password", Value: password}) {
			t.Errorf("account: %+v", a)
		}
		var want []string
		if strings.HasPrefix(email, "olga") {
			want = []string{"matura-operator"}
		}
		if got := s.kc.RealmRoles[p.user.String()]; !slices.Equal(got, want) {
			t.Errorf("%s has the roles %v", email, got)
		}
	}
	if len(s.kc.Accounts) != 3 {
		t.Errorf("%d accounts", len(s.kc.Accounts))
	}

	ana, ben, olga := s.person(t, "ana@quickstart.test"), s.person(t, "ben@quickstart.test"),
		s.person(t, "olga@quickstart.test").asOperator()
	role := func(c client) (tenant, role string) {
		items := c.must(http.StatusOK, "GET", "/v1/me/tenants", nil)["items"].([]any)
		if len(items) != 1 {
			t.Fatalf("%s: memberships %v", c.email, items)
		}
		m := items[0].(map[string]any)
		return m["id"].(string), m["tenant_role"].(string)
	}
	tid, r := role(ana)
	if r != "owner" {
		t.Errorf("Ana is %s", r)
	}
	if of, r := role(ben); of != tid || r != "member" {
		t.Errorf("Ben is %s of %s", r, of)
	}
	if org := ana.must(http.StatusOK, "GET", "/v1/tenants/"+tid, nil); org["slug"] != "acme" || org["name"] != "Acme" {
		t.Errorf("organisation: %v", org)
	}
	apps := ana.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps", nil)["items"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["everyone_role"] == nil {
		t.Errorf("apps: %v", apps)
	}
	grants := ana.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/grants?app=notes&user_id="+ben.user.String(), nil)["items"].([]any)
	if len(grants) != 1 || grants[0].(map[string]any)["role"] != "reader" {
		t.Errorf("Ben's roles: %v", grants)
	}
	made := s.kc.ClientByClientID("notes")
	if made == nil || made["publicClient"] != true || made["redirectUris"].([]any)[0] != "http://localhost:6010/*" {
		t.Errorf("the app's client: %v", made)
	}

	events := olga.must(http.StatusOK, "GET", "/admin/v1/audit?action=installation.seeded", nil)["items"].([]any)
	if len(events) != 1 {
		t.Fatalf("events: %v", events)
	}
	event := events[0].(map[string]any)
	data, _ := json.Marshal(event["data"])
	if event["actor"].(map[string]any)["kind"] != "system" || string(data) != `{"apps":["notes"],`+
		`"operators":["olga@quickstart.test"],"organisation":"acme",`+
		`"people":["olga@quickstart.test","ana@quickstart.test","ben@quickstart.test"]}` {
		t.Errorf("event: %v, data %s", event, data)
	}
	var kept string
	if err := s.pool.QueryRow(context.Background(), `WITH scope AS MATERIALIZED
		(SELECT set_config('matura.scope', 'operator', false))
		SELECT coalesce(string_agg(data::text, ''), '') FROM scope, audit_event`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	for _, password := range passwords {
		if strings.Contains(s.log.String(), password) || strings.Contains(kept, password) {
			t.Errorf("the password %s is in the log or the audit log", password)
		}
	}
}

// TestSeedDevelopmentNeverTouchesData: whatever the installation or its realm holds, nothing is added to it.
func TestSeedDevelopmentNeverTouchesData(t *testing.T) {
	ctx := context.Background()
	for name, fill := range map[string]func(s seedSetup) error{
		"a person": func(s seedSetup) error {
			_, err := s.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "real@example.test", EmailVerified: true})
			return err
		},
		"an organisation": func(s seedSetup) error {
			_, err := s.st.CreateTenantAwaitingOwner(ctx, store.Scope{Operator: true}, store.NewTenant{Slug: "real", Name: "Real"},
				store.NewInvitation{Email: "real@example.test", Token: "t", TTL: time.Hour},
				func(store.Tenant, store.Invitation) store.Email { return store.Email{} })
			return err
		},
		"a deleted organisation": func(s seedSetup) error {
			_, err := s.pool.Exec(ctx, `WITH scope AS MATERIALIZED (SELECT set_config('matura.scope', 'operator', false))
				INSERT INTO tenant (id, slug, name, kind, status, data_mode_default, version, access_v2_at)
				SELECT gen_random_uuid(), 'gone', 'Gone', 'company', 'deleted', 'shared', 1, now() FROM scope`)
			return err
		},
		"an app": func(s seedSetup) error {
			_, err := s.st.ApplyManifest(ctx, store.Scope{Operator: true}, store.Manifest{Slug: "notes", Name: "Real notes",
				Auth: store.ManifestAuth{RedirectURIs: []string{"https://notes.example.test/cb"}}, DefaultRole: "reader",
				Roles: []store.RoleDef{{Name: "reader", Permissions: []string{"note.read"}}}}, false)
			return err
		},
		// registered, and never came to maturad
		"an account in Keycloak": func(s seedSetup) error {
			s.kc.AddAccount("real@example.test", "Real", "Person")
			return nil
		},
		"an account with a seeded address": func(s seedSetup) error {
			s.kc.AddAccount("olga@quickstart.test", "Real", "Olga")
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := setupSeed(t, quickstartInstall())
			if err := fill(s); err != nil {
				t.Fatal(err)
			}
			before := s.state(t)
			if err := s.server.SeedDevelopment(ctx, quickstartSeed); err != nil {
				t.Fatal(err)
			}
			if after := s.state(t); after != before {
				t.Fatalf("changed:\n%s\nwas\n%s", after, before)
			}
			if strings.Count(s.log.String(), "not seeding") != 1 {
				t.Errorf("log: %s", s.log)
			}
		})
	}
}

// TestSeedDevelopmentTwice: a restart changes nothing, also after people changed what was seeded; and two replicas
// that start together seed once.
func TestSeedDevelopmentTwice(t *testing.T) {
	ctx := context.Background()
	s := setupSeed(t, quickstartInstall())
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { errs[i] = s.server.SeedDevelopment(ctx, quickstartSeed) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(s.kc.Accounts) != 3 {
		t.Fatalf("%d accounts", len(s.kc.Accounts))
	}
	olga := s.person(t, "olga@quickstart.test")
	s.kc.Lock()
	delete(s.kc.RealmRoles, olga.user.String())
	s.kc.Unlock()
	before := s.state(t)
	if err := s.server.SeedDevelopment(ctx, quickstartSeed); err != nil {
		t.Fatal(err)
	}
	if after := s.state(t); after != before {
		t.Fatalf("changed:\n%s\nwas\n%s", after, before)
	}
}

// TestSeedChecksAgainItself: a server whose own settings are not the quick start's does not seed, whoever calls it,
// and does not even ask Keycloak.
func TestSeedChecksAgainItself(t *testing.T) {
	for name, change := range map[string]func(*readiness.Install){
		"production":        func(in *readiness.Install) { in.Env = "production" },
		"staging":           func(in *readiness.Install) { in.Env = "staging" },
		"no settings":       func(in *readiness.Install) { *in = readiness.Install{} },
		"simulated sign-in": func(in *readiness.Install) { in.Auth = "dev" },
		"a public address":  func(in *readiness.Install) { in.PublicURL = "https://id.example.com" },
	} {
		t.Run(name, func(t *testing.T) {
			install := quickstartInstall()
			change(&install)
			s := setupSeed(t, install)
			before := s.state(t)
			err := s.server.SeedDevelopment(context.Background(), quickstartSeed)
			if err == nil || !strings.Contains(err.Error(), "MATURA_DEV_SEED is for the quick start") {
				t.Fatalf("seeded: %v", err)
			}
			if s.state(t) != before || s.kc.TokenCalls != 0 {
				t.Fatalf("Keycloak was asked %d times; now %s", s.kc.TokenCalls, s.state(t))
			}
		})
	}
	t.Run("Keycloak on a server", func(t *testing.T) {
		s := setupSeed(t, quickstartInstall())
		s.server.SetKeycloak(nil, "https://login.example.com/realms/matura")
		if err := s.server.SeedDevelopment(context.Background(), quickstartSeed); err == nil ||
			!strings.Contains(err.Error(), "MATURA_ISSUER on localhost") {
			t.Fatalf("seeded: %v", err)
		}
	})
}

// TestSeedFileRefused: a file that says something maturad does not know, or that does not fit together, seeds nothing.
func TestSeedFileRefused(t *testing.T) {
	raw, err := os.ReadFile(quickstartSeed)
	if err != nil {
		t.Fatal(err)
	}
	s := setupSeed(t, quickstartInstall())
	before := s.state(t)
	for name, c := range map[string]struct{ from, to, want string }{
		"unknown field":          {`"operator": true`, `"admin": true`, "admin"},
		"unknown manifest field": {`"public_client": true`, `"public": true`, "public"},
		"unknown owner":          {`"owner": "ana@quickstart.test"`, `"owner": "eve@quickstart.test"`, "eve@quickstart.test"},
		"unknown member":         {`["ben@quickstart.test"]`, `["eve@quickstart.test"]`, "eve@quickstart.test"},
		"no password":            {`"quickstart-ana-1"`, `""`, "password"},
		"the same person twice":  {`"email": "ben@quickstart.test"`, `"email": "Ana@quickstart.test"`, "ana@quickstart.test"},
		"not JSON":               {`{`, `[`, "quickstart"},
	} {
		t.Run(name, func(t *testing.T) {
			changed := strings.Replace(string(raw), c.from, c.to, 1)
			if changed == string(raw) {
				t.Fatal("the test changed nothing")
			}
			file := filepath.Join(t.TempDir(), "quickstart.json")
			if err := os.WriteFile(file, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := s.server.SeedDevelopment(context.Background(), file); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v", err)
			}
			if s.state(t) != before {
				t.Fatal("something was made")
			}
		})
	}
	file := filepath.Join(t.TempDir(), "two.json")
	_ = os.WriteFile(file, append(slices.Clone(raw), raw...), 0o600)
	if err := s.server.SeedDevelopment(context.Background(), file); err == nil {
		t.Error("a file with two values was taken")
	}
	if err := s.server.SeedDevelopment(context.Background(), filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("no file, no error")
	}
}

// TestSeedMatchesTheSample: the quick start registers the sample app as its own manifest says.
func TestSeedMatchesTheSample(t *testing.T) {
	raw, err := os.ReadFile("../../examples/fastapi/matura.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var sample any
	if err := yaml.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	if raw, err = os.ReadFile(quickstartSeed); err != nil {
		t.Fatal(err)
	}
	var seed struct{ Apps []struct{ Manifest any } }
	if err := json.Unmarshal(raw, &seed); err != nil || len(seed.Apps) != 1 {
		t.Fatalf("%v, %d apps", err, len(seed.Apps))
	}
	want, _ := json.Marshal(sample)
	if got, _ := json.Marshal(seed.Apps[0].Manifest); string(got) != string(want) {
		t.Fatalf("the seed registers\n%s\nthe sample's manifest is\n%s", got, want)
	}
}

// TestSeedDevelopmentWaitsAndUndoes: the seed waits for a Keycloak that is starting, and accounts made before a
// failure are taken back, so that the next start tries again.
func TestSeedDevelopmentWaitsAndUndoes(t *testing.T) {
	s := setupSeed(t, quickstartInstall())
	s.kc.RefuseRoles = true
	err := s.server.SeedDevelopment(context.Background(), quickstartSeed)
	if err == nil || !strings.Contains(err.Error(), "olga@quickstart.test") || len(s.kc.Accounts) != 0 {
		t.Fatalf("%v, %d accounts left", err, len(s.kc.Accounts))
	}
	s.kc.Lock()
	s.kc.RefuseRoles, s.kc.Down = false, true
	s.kc.Unlock()
	time.AfterFunc(time.Second, func() {
		s.kc.Lock()
		defer s.kc.Unlock()
		s.kc.Down = false
	})
	if err := s.server.SeedDevelopment(context.Background(), quickstartSeed); err != nil || len(s.kc.Accounts) != 3 {
		t.Fatalf("%v, %d accounts", err, len(s.kc.Accounts))
	}
	empty := setupSeed(t, quickstartInstall())
	empty.kc.Down = true
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := empty.server.SeedDevelopment(ctx, quickstartSeed); err == nil {
		t.Fatal("no Keycloak, no error")
	}
}
