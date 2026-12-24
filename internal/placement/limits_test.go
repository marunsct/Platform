// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/store"
)

func (e *env) cappedPlan(id, mode, limits string) {
	e.t.Helper()
	p := store.Plan{ID: id, Limits: json.RawMessage(limits)}
	if mode != "" {
		p.DataModeRequired = &mode
	}
	if _, err := e.st.PutPlan(ctx, operator, p); err != nil {
		e.t.Fatal(err)
	}
}

// roleSettings is what pg_roles shows of a role: its connection limit and its settings, search_path left out.
func (e *env) roleSettings(role string) (int, []string) {
	e.t.Helper()
	var limit int
	var config []string
	if err := e.su.QueryRow(ctx, `SELECT rolconnlimit, coalesce(rolconfig, '{}') FROM pg_roles WHERE rolname = $1`, role).
		Scan(&limit, &config); err != nil {
		e.t.Fatal(err)
	}
	slices.Sort(config)
	return limit, config
}

func (e *env) wantRole(role string, limit int, config ...string) {
	e.t.Helper()
	got, settings := e.roleSettings(role)
	if got != limit || !slices.Equal(settings, config) {
		e.t.Errorf("role %s: connection limit %d, settings %q; want %d, %q", role, got, settings, limit, config)
	}
}

// TestPlanLimitsOnTenantRoles: a tenant's own role carries its plan's limits from the start, follows the plan and the
// tenant's overrides, and loses a limit the plan no longer has; the shared roles are left alone.
func TestPlanLimitsOnTenantRoles(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			capped := `{"postgres": {"connection_limit": 2, "statement_timeout_ms": 5000,
				"idle_in_transaction_session_timeout_ms": 60000}}`
			// plan ids are per control-plane database, which each test has to itself
			e.cappedPlan("small-db", "database", capped)
			e.cappedPlan("small-schema", "schema", capped)
			e.cappedPlan("small-shared", "shared", capped)
			da := e.tenant("da-"+e.sfx, "small-db")
			sa := e.tenant("sa-"+e.sfx, "small-schema")
			sh := e.tenant("sh-"+e.sfx, "small-shared")
			free := e.tenant("free-"+e.sfx, "database")
			e.round(4) // limited as they are created: nothing is left to change
			e.round(0)
			creds := map[uuid.UUID]store.Credentials{}
			for _, tid := range []uuid.UUID{da, sa, sh, free} {
				creds[tid] = e.credentials(tid, false)
			}
			want := []string{"idle_in_transaction_session_timeout=60000", "statement_timeout=5000"}
			for _, tid := range []uuid.UUID{da, sa} {
				e.wantRole(creds[tid].User, 2, want...)
				var timeout string
				conn := e.connect(creds[tid])
				if err := conn.QueryRow(ctx, `SHOW statement_timeout`).Scan(&timeout); err != nil || timeout != "5s" {
					t.Errorf("a session's statement_timeout: %q %v", timeout, err)
				}
				e.connect(creds[tid])
				third, err := dial(creds[tid])
				var pg *pgconn.PgError
				if err == nil {
					third.Close(ctx)
					t.Error("a third connection past the limit of 2")
				} else if !errors.As(err, &pg) || pg.Code != "53300" {
					t.Errorf("third connection: %v", err)
				}
			}
			for tid, limit := range map[uuid.UUID]int{da: 2, sa: 2, sh: 0, free: 0} { // 0: none said
				if creds[tid].ConnectionLimit != limit {
					t.Errorf("the credentials say a connection limit of %d, want %d", creds[tid].ConnectionLimit, limit)
				}
			}
			e.wantRole(creds[sh].User, -1)
			e.wantRole(creds[free].User, -1)
			// the timeout is a default: the session may change it, as a long migration does
			if _, err := e.connect(creds[free]).Exec(ctx, `SET statement_timeout = 0`); err != nil {
				t.Error(err)
			}

			// an override replaces the plan's value key by key
			if _, err := e.st.SetTenantPlan(ctx, operator, da, "small-db",
				json.RawMessage(`{"postgres": {"connection_limit": 7, "statement_timeout_ms": -1}}`)); err != nil {
				t.Fatal(err)
			}
			e.round(1)
			e.wantRole(creds[da].User, 7, "idle_in_transaction_session_timeout=60000")
			// a changed plan reaches the roles of the tenants on it; one without limits takes them off
			e.cappedPlan("small-schema", "schema", `{"postgres": {"statement_timeout_ms": 100}}`)
			e.round(1)
			e.wantRole(creds[sa].User, -1, "statement_timeout=100")
			if n := e.credentials(sa, false).ConnectionLimit; n != 0 {
				t.Errorf("a limit taken off is still said: %d", n)
			}
			if _, err := e.connect(creds[sa]).Exec(ctx, `SELECT pg_sleep(2)`); err == nil {
				t.Error("a statement ran past the timeout")
			}
			e.cappedPlan("small-schema", "schema", `{}`)
			e.round(1)
			e.wantRole(creds[sa].User, -1)
			var schema string
			if err := e.connect(creds[sa]).QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil ||
				schema != creds[sa].SearchPath {
				t.Errorf("search_path after the limits changed: %q %v", schema, err)
			}
			if _, err := e.st.SetTenantPlan(ctx, operator, free, "small-db", nil); err != nil {
				t.Fatal(err)
			}
			e.round(1)
			e.wantRole(creds[free].User, 2, want...)
			e.round(0)

			// a suspension and a changed limit together
			e.act(free, "suspend")
			e.cappedPlan("small-db", "database", `{"postgres": {"connection_limit": 3}}`)
			e.round(2)
			e.wantRole(creds[free].User, 3)
			e.refused(creds[free])
		})
	}
}

func TestPostgresLimitsAreChecked(t *testing.T) {
	e := newEnv(t, false)
	for _, bad := range []string{`{"postgres": {"connection_limit": 0}}`, `{"postgres": {"conection_limit": 5}}`,
		`{"postgres": {"statement_timeout_ms": "5s"}}`, `{"postgres": {"statement_timeout_ms": 9999999999}}`,
		`{"postgres": 5}`} {
		if _, err := e.st.PutPlan(ctx, operator, store.Plan{ID: "bad", Limits: json.RawMessage(bad)}); !isInvalid(err) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// extensionEnv is an app that lists extensions, and a provisioner whose operator allows them.
func extensionEnv(t *testing.T, listed, allowed []string) *env {
	t.Helper()
	e := newEnv(t, false)
	m := e.app.Manifest
	m.Tenancy.Extensions = listed
	app, _, err := e.st.ApplyApp(ctx, operator, m)
	if err != nil {
		t.Fatal(err)
	}
	e.app, e.prov.Extensions = app, allowed
	return e
}

// TestAllowedExtensionsAreCreated: an allowed extension the app lists exists in new storage of every mode, and the
// tenant's role can use it.
func TestAllowedExtensionsAreCreated(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			// trusted extensions of the stock image, one with a hyphen in its name
			list := []string{"pg_trgm", "uuid-ossp"}
			e := extensionEnv(t, list, append([]string{"vector"}, list...))
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			var tenants []uuid.UUID
			for _, mode := range []string{"", "schema", "database"} {
				for _, n := range []string{"a", "b"} { // the second of a mode finds the extensions there
					tenants = append(tenants, e.tenant(n+mode+"-"+e.sfx, mode))
					e.round(1)
				}
			}
			for _, tid := range tenants {
				p := e.provisioned(tid)
				c := e.credentials(tid, true)
				conn := e.connect(c)
				if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS ext_`+tid.String()[24:]+
					` (id uuid DEFAULT uuid_generate_v4(), name text);
					CREATE INDEX ON ext_`+tid.String()[24:]+` USING gin (name gin_trgm_ops)`); err != nil {
					t.Errorf("%s mode uses the extensions: %v", p.Mode, err)
				}
				if p.Mode == "schema" {
					if _, err := conn.Exec(ctx, `CREATE TABLE public.leak (id int)`); err == nil {
						t.Error("a schema tenant creates in public")
					}
				}
			}
			e.deleteTenant(tenants[2]) // schema mode: the grant on public goes with the role
			e.deleteTenant(tenants[4])
		})
	}
}

// TestUnlistedExtensionIsRefused: an extension the operator does not allow, or no longer allows, is not created, and
// nothing else is either.
func TestUnlistedExtensionIsRefused(t *testing.T) {
	e := extensionEnv(t, []string{"pg_trgm"}, []string{"vector"})
	e.server("")
	tid := e.tenant("refused-"+e.sfx, "database")
	e.round(1)
	p := e.placement(tid)
	if p.State != "failed" || p.Error == nil || !strings.Contains(*p.Error, "allow-list") {
		t.Fatalf("placement with an extension not allowed: %+v", p)
	}
	var made int
	if err := e.su.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_database WHERE datname LIKE $1)
		+ (SELECT count(*) FROM pg_roles WHERE rolname LIKE $1)`, e.app.Slug+"%").Scan(&made); err != nil || made != 0 {
		t.Fatalf("%d databases and roles were made (%v)", made, err)
	}
	e.prov.Extensions = []string{"pg_trgm"}
	e.due()
	e.round(1)
	e.provisioned(tid)
	var found bool
	if err := e.connect(e.credentials(tid, false)).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension
		WHERE extname = $1)`, "pg_trgm").Scan(&found); err != nil || !found {
		t.Fatalf("the extension in the new database: %v %v", found, err)
	}
	m := e.app.Manifest
	for _, bad := range [][]string{{"Vector"}, {`x"; DROP`}, {"a", "a"}} {
		m.Tenancy.Extensions = bad
		if _, _, err := e.st.ApplyApp(ctx, operator, m); !isInvalid(err) {
			t.Errorf("extensions %q: %v", bad, err)
		}
	}
}

// TestExtensionsAreCreatedWithStorage: an extension listed after a tenant's storage was made is not added to it; in
// shared mode the next shared tenant's provisioning creates it in the shared database.
func TestExtensionsAreCreatedWithStorage(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	e.prov.Extensions = []string{"pg_trgm"}
	own, shared := e.tenant("own-"+e.sfx, "database"), e.tenant("sh1-"+e.sfx, "")
	e.round(2)
	m := e.app.Manifest
	m.Tenancy.Extensions = []string{"pg_trgm"}
	if _, _, err := e.st.ApplyApp(ctx, operator, m); err != nil {
		t.Fatal(err)
	}
	has := func(tid uuid.UUID) (ok bool) {
		t.Helper()
		if err := e.connect(e.credentials(tid, false)).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension
			WHERE extname = 'pg_trgm')`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	e.round(0)
	if has(own) || has(shared) {
		t.Fatal("an extension appeared without provisioning")
	}
	e.tenant("sh2-"+e.sfx, "")
	e.round(1)
	if has(own) || !has(shared) {
		t.Fatalf("after another shared tenant: own database %v, shared %v", has(own), has(shared))
	}
}
