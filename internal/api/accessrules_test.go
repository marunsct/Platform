// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
)

func appsSeen(items any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, it := range items.([]any) {
		a := it.(map[string]any)
		out[a["slug"].(string)] = a
	}
	return out
}

// TestAppCatalogue: who is not an operator sees the apps their organisations use or used, and of a manifest what the
// portal's pages show; owners and admins also see that the other apps exist, to enable them; an operator sees every app
// whole.
func TestAppCatalogue(t *testing.T) {
	srv, _ := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", map[string]any{
		"slug": "devflow", "name": "DevFlow",
		"auth":        map[string]any{"redirect_uris": []string{"http://localhost:8000/cb"}, "public_client": true},
		"permissions": []map[string]any{{"name": "run.start", "description": "Start a run"}},
		"roles": []map[string]any{{"name": "admin", "permissions": []string{"*"}},
			{"name": "operator", "permissions": []string{"run.start"}}},
		"default_role": "operator", "owner_role": "admin",
		"tenancy": map[string]any{"workspace_scoped": true, "modes": []string{"shared"}, "managers": []string{"platform"}},
		"launch":  map[string]any{"url": "http://localhost:8000/start", "description": "Runs"},
	})
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	alice, carl := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	globex := carl.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+acme+"/apps/devflow", nil)
	carl.must(http.StatusOK, "PUT", "/v1/tenants/"+globex+"/apps/notes", nil)

	bob := client{t: t, srv: srv, user: ids.New()} // a plain member of acme
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/members", map[string]any{"user_id": bob.user})

	seen := appsSeen(bob.must(http.StatusOK, "GET", "/v1/apps", nil)["items"])
	if got := slices.Sorted(maps.Keys(seen)); !slices.Equal(got, []string{"devflow"}) {
		t.Fatalf("a member sees %v", got)
	}
	bob.must(http.StatusNotFound, "GET", "/v1/apps/notes/roles", nil)
	app := seen["devflow"]
	m := app["manifest"].(map[string]any)
	if got := slices.Sorted(maps.Keys(m)); !slices.Equal(got, []string{"default_role", "launch", "name", "owner_role",
		"permissions", "roles", "slug", "tenancy"}) {
		t.Fatalf("a member sees of the manifest: %v", got)
	}
	// what the portal's organisation pages read (web/portal/src: Apps, Roles, Members, Collection, MemberAccess)
	if app["id"] == "" || app["name"] != "DevFlow" || app["status"] != "active" || app["client_id"] != "" ||
		m["default_role"] != "operator" || m["owner_role"] != "admin" ||
		m["tenancy"].(map[string]any)["workspace_scoped"] != true || len(m["tenancy"].(map[string]any)) != 1 ||
		m["permissions"].([]any)[0].(map[string]any)["description"] != "Start a run" {
		t.Fatalf("a member sees: %v", app)
	}

	// an owner, and an admin, also see that notes can be enabled, and nothing its manifest says
	for role, c := range map[string]client{"owner": alice, "admin": bob} {
		if role == "admin" {
			alice.must(http.StatusOK, "PATCH", "/v1/tenants/"+acme+"/members/"+bob.user.String(), map[string]any{"tenant_role": "admin"})
		}
		seen := appsSeen(c.must(http.StatusOK, "GET", "/v1/apps", nil)["items"])
		if len(seen) != 2 || seen["devflow"]["manifest"].(map[string]any)["owner_role"] != "admin" {
			t.Fatalf("an %s sees %v", role, seen)
		}
		other := seen["notes"]
		if other["id"] == "" || other["name"] != "Notes" || other["client_id"] != "" || !reflect.DeepEqual(other["manifest"],
			map[string]any{"slug": "notes", "name": "Notes", "default_role": "", "tenancy": map[string]any{"workspace_scoped": false}}) {
			t.Fatalf("an %s sees of an app never enabled: %v", role, other)
		}
	}
	// what enabling it and then giving its roles reads; disabled again, it stays readable
	tenantNotes := "/v1/tenants/" + acme + "/apps/notes"
	alice.must(http.StatusOK, "PUT", tenantNotes, nil)
	for range 2 {
		m := appsSeen(alice.must(http.StatusOK, "GET", "/v1/apps", nil)["items"])["notes"]["manifest"].(map[string]any)
		if m["default_role"] == "" || len(alice.must(http.StatusOK, "GET", "/v1/apps/notes/roles", nil)["items"].([]any)) == 0 {
			t.Fatalf("an app enabled once: %v", m)
		}
		alice.do("DELETE", tenantNotes, nil)
	}

	stranger := client{t: t, srv: srv, user: ids.New()}
	if got := stranger.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any); len(got) != 0 {
		t.Fatalf("a member of nothing sees %v", got)
	}
	all := appsSeen(op.must(http.StatusOK, "GET", "/v1/apps", nil)["items"])
	if len(all) != 2 || all["devflow"]["manifest"].(map[string]any)["auth"] == nil || all["devflow"]["client_id"] == "" {
		t.Fatalf("an operator sees %v", all)
	}

	alice.must(http.StatusOK, "GET", "/v1/apps/devflow/roles", nil)
	carl.must(http.StatusNotFound, "GET", "/v1/apps/devflow/roles", nil)
	stranger.must(http.StatusNotFound, "GET", "/v1/apps/devflow/roles", nil)
	op.must(http.StatusOK, "GET", "/v1/apps/notes/roles", nil)

	// an agent's token, delegated or its own, sees the apps of the organisation it is for, whatever else the person has
	side := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "side", "name": "Side"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+side+"/apps/devflow", nil)
	agent := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+side+"/agents",
		map[string]any{"kind": "agent", "name": "Bot"})["id"].(string)
	for name, d := range map[string]devToken{
		"delegated": {t: t, srv: srv.URL, sub: alice.user, act: agent, tid: side},
		"agent":     {t: t, srv: srv.URL, sub: uuid.MustParse(agent), tid: side},
	} {
		code, out := d.do("GET", "/v1/apps", nil)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %v", name, code, out)
		}
		if got := slices.Sorted(maps.Keys(appsSeen(out["items"]))); !slices.Equal(got, []string{"devflow"}) {
			t.Errorf("%s sees %v", name, got)
		}
		if code, _ := d.do("GET", "/v1/apps/notes/roles", nil); code != http.StatusNotFound {
			t.Errorf("%s reads another organisation's app's roles: %d", name, code)
		}
	}
}

// TestRevokedInATenant: a member's tokens an organisation revoked are refused on its routes whatever organisation
// they name, and stay good elsewhere.
func TestRevokedInATenant(t *testing.T) {
	srv := setup(t)
	alice, bob := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	own := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "bobs", "name": "Bobs"})["id"].(string)
	alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/members", map[string]any{"user_id": bob.user})
	alice.must(http.StatusNoContent, "POST", "/v1/tenants/"+acme+"/members/"+bob.user.String()+":revoke-tokens", nil)
	old := time.Now().Add(-time.Minute)
	for _, tid := range []string{"", own, acme} {
		if code := tokenCall(t, bob, old, tid, "GET", "/v1/tenants/"+acme); code != http.StatusUnauthorized {
			t.Errorf("an older token for %q: %d", tid, code)
		}
	}
	if code := tokenCall(t, bob, old, "", "GET", "/v1/portal/acme"); code != http.StatusUnauthorized {
		t.Errorf("an older token on the organisation's Portal API: %d", code)
	}
	for path, tid := range map[string]string{"/v1/me": "", "/v1/tenants/" + own: "", "/v1/portal/bobs": ""} {
		if code := tokenCall(t, bob, old, tid, "GET", path); code != http.StatusOK {
			t.Errorf("%s with an older token: %d", path, code)
		}
	}
	if code := tokenCall(t, bob, time.Now().Add(10*time.Second), "", "GET", "/v1/tenants/"+acme); code != http.StatusOK {
		t.Errorf("a token issued afterwards: %d", code)
	}
}

// failRevocations makes the database refuse to store revocations until the function it returns is called.
func failRevocations(t *testing.T, pool *pgxpool.Pool) func() {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = pool.Config().ConnConfig.Database
	su, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE FUNCTION test_refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''refused''; END'`,
		`CREATE TRIGGER refuse BEFORE INSERT ON token_revocation FOR EACH ROW EXECUTE FUNCTION test_refuse()`,
	} {
		if _, err := su.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		defer su.Close(ctx)
		if _, err := su.Exec(ctx, `DROP FUNCTION test_refuse() CASCADE`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestEndSessionAfterAFailure: when a session's revocation cannot be written the session is still there, so that
// asking again ends it.
func TestEndSessionAfterAFailure(t *testing.T) {
	srv, fake, _, pool := setupIdentityPool(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	alice.must(http.StatusOK, "GET", "/v1/me", nil)
	keep := fake.AddSession(alice.user.String(), "203.0.113.1")
	for _, path := range []string{"/v1/me/sessions/{id}", "/v1/me/sessions?keep_current=true"} {
		id := fake.AddSession(alice.user.String(), "203.0.113.2")
		url := path
		if path == "/v1/me/sessions/{id}" {
			url = "/v1/me/sessions/" + id
		}
		restore := failRevocations(t, pool)
		if code, _ := withSession(alice, keep, "DELETE", url); code != http.StatusInternalServerError {
			t.Fatalf("%s with a database that refuses: %d", path, code)
		}
		restore()
		if code, out := withSession(alice, keep, "DELETE", url); code != http.StatusNoContent {
			t.Fatalf("%s asked again: %d %v", path, code, out)
		}
		req, _ := http.NewRequest("GET", srv.URL+"/v1/me", nil)
		req.Header.Set("X-Matura-Dev-User", alice.user.String())
		req.Header.Set("X-Matura-Dev-Session", id)
		req.Header.Set("X-Matura-Dev-Issued-At", strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: a token of the ended session: %d", path, res.StatusCode)
		}
	}
}
