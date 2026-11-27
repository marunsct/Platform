// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// driftDue makes every drift check due now.
func (e *env) driftDue() {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE binding SET drift_check_at = now()`); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) drifted(tid uuid.UUID) string {
	e.t.Helper()
	b, err := e.st.AppBinding(ctx, e.app, tid, "main")
	if err != nil {
		e.t.Fatal(err)
	}
	if b.Drift == nil {
		return ""
	}
	return *b.Drift
}

// TestDriftIsRepairedOrReported: the hourly pass finds storage and logins that were changed behind Matura's back. What
// closes them again is repaired and audited; what is missing is reported and not made again. With a superuser admin
// and with a managed server's admin.
func TestDriftIsRepairedOrReported(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			tenants := map[string]uuid.UUID{}
			for name, plan := range map[string]string{"sh1": "", "sh2": "", "sa": "schema", "sb": "schema",
				"da": "database", "db": "database"} {
				tenants[name] = e.tenant(name+"-"+e.sfx, plan)
			}
			e.round(6)
			e.act(tenants["sb"], "suspend")
			e.round(1)
			e.round(0) // nothing is due for an hour

			e.driftDue()
			e.round(5) // sa, sb, da, db and the shared namespace once
			actions := func() (out []string) {
				t.Helper()
				// a tenant's finding is in its own log, without the text, and in the installation's, with it
				rows, err := e.su.Query(ctx, `SELECT action || ' ' || coalesce(target, '') FROM audit_event
					WHERE action LIKE '%.drift.%' AND (tenant_id IS NOT NULL OR target LIKE 'apps/%')
					ORDER BY action, target`)
				if err == nil {
					out, err = pgx.CollectRows(rows, pgx.RowTo[string])
				}
				if err != nil {
					t.Fatal(err)
				}
				return out
			}
			if got := actions(); len(got) != 0 {
				t.Fatalf("a healthy installation drifted: %v", got)
			}

			shared, sa := e.credentials(tenants["sh1"], false), e.credentials(tenants["sa"], false)
			da, dbc := e.credentials(tenants["da"], false), e.credentials(tenants["db"], false)
			var sbRole string
			if err := e.su.QueryRow(ctx, `SELECT role_name FROM binding WHERE tenant_id = $1`, tenants["sb"]).
				Scan(&sbRole); err != nil {
				t.Fatal(err)
			}
			q := func(n string) string { return pgx.Identifier{n}.Sanitize() }
			run := func(c *pgx.Conn, statements ...string) {
				t.Helper()
				for _, s := range statements {
					if _, err := c.Exec(ctx, s); err != nil {
						t.Fatalf("%s: %v", s, err)
					}
				}
			}
			run(e.su, "GRANT CONNECT ON DATABASE "+q(da.Database)+" TO PUBLIC",
				"REVOKE CONNECT ON DATABASE "+q(shared.Database)+" FROM "+q(shared.User),
				"ALTER ROLE "+q(sa.User)+" NOLOGIN",
				"ALTER ROLE "+q(sbRole)+" LOGIN",
				"DROP DATABASE "+q(dbc.Database)+" WITH (FORCE)")
			bridge := e.superIn(sa.Database)
			run(bridge, "GRANT USAGE ON SCHEMA public TO PUBLIC",
				"GRANT USAGE ON SCHEMA "+q(sa.SearchPath)+" TO PUBLIC")
			e.refused(sa)
			if c, err := dial(shared); err == nil {
				c.Close(ctx)
				t.Fatal("the revoke did nothing")
			}

			e.driftDue()
			// the suspended tenant's check and its role step, the others' checks, and sa's role step
			e.round(7)
			open := func(sql string, args ...any) (b bool) {
				t.Helper()
				if err := bridge.QueryRow(ctx, sql, args...).Scan(&b); err != nil {
					t.Fatal(err)
				}
				return b
			}
			if open(`SELECT has_database_privilege('public', $1::text, 'CONNECT')`, da.Database) ||
				open(`SELECT has_schema_privilege('public', 'public', 'USAGE')`) ||
				open(`SELECT has_schema_privilege('public', $1::text, 'USAGE')`, sa.SearchPath) {
				t.Error("something is still open to PUBLIC")
			}
			e.connect(shared).Close(ctx)
			e.connect(sa).Close(ctx)
			if open(`SELECT rolcanlogin FROM pg_roles WHERE rolname = $1`, sbRole) {
				t.Error("the suspended tenant's role can still log in")
			}
			if db, _ := e.exists(dbc.Database, ""); db {
				t.Error("a missing database was created again")
			}
			if got := e.drifted(tenants["db"]); !strings.Contains(got, "is missing") {
				t.Errorf("the missing database is not reported: %q", got)
			}
			for _, name := range []string{"sh1", "sh2", "sa", "sb", "da"} {
				if got := e.drifted(tenants[name]); got != "" {
					t.Errorf("%s: unrepaired %q", name, got)
				}
			}
			sub := func(name string) string {
				return "tenants/" + tenants[name].String() + "/apps/" + e.app.Slug + "/placement"
			}
			want := []string{"binding.drift.repaired apps/" + e.app.Slug + "/services/main",
				"placement.drift.found " + sub("db"), "placement.drift.repaired " + sub("da"),
				"placement.drift.repaired " + sub("sa"), "placement.drift.repaired " + sub("sb")}
			slices.Sort(want)
			first := actions()
			if !slices.Equal(first, want) {
				t.Errorf("audited:\n%v\nwant\n%v", first, want)
			}

			var theirs, installation string
			if err := e.su.QueryRow(ctx, `SELECT
					coalesce(string_agg(data::text, ' ') FILTER (WHERE tenant_id IS NOT NULL), ''),
					coalesce(string_agg(data::text, ' ') FILTER (WHERE tenant_id IS NULL AND target LIKE 'tenants/%'), '')
				FROM audit_event WHERE action LIKE '%.drift.%'`).Scan(&theirs, &installation); err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{sa.User, dbc.Database, sa.Database, "instance_id", "is missing", "PUBLIC"} {
				if strings.Contains(theirs, secret) {
					t.Errorf("the tenants' logs say %q: %s", secret, theirs)
				}
				if !strings.Contains(installation, secret) {
					t.Errorf("the installation's log does not say %q: %s", secret, installation)
				}
			}

			// what is still wrong is not audited every hour
			e.driftDue()
			e.round(5)
			if got := actions(); !slices.Equal(got, first) {
				t.Errorf("audited again: %v", got)
			}

			// an instance that cannot be reached is tried again, soon
			if _, err := e.su.Exec(ctx, `UPDATE service_instance SET port = 1`); err != nil {
				t.Fatal(err)
			}
			e.driftDue()
			e.round(5)
			e.round(0)
			var soon bool
			if err := e.su.QueryRow(ctx, `SELECT bool_and(drift_check_at < now() + interval '6 minutes') FROM binding`).
				Scan(&soon); err != nil || !soon {
				t.Errorf("retry: %v %v", soon, err)
			}
		})
	}
}

// superIn is a superuser connection to a database of the data server.
func (e *env) superIn(database string) *pgx.Conn {
	e.t.Helper()
	cfg := e.su.Config().Copy()
	cfg.Database = database
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close(ctx) })
	return c
}
