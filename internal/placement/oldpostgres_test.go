// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// TestOldPostgresIsRefused: nothing is provisioned on a server older than PostgreSQL 15, and what an earlier release
// provisioned there keeps being served: rotation, suspension, the drift pass (which closes public, open by default on
// such a server) and drops. It needs such a server: MATURA_TEST_OLD_POSTGRES_URL, a superuser on PostgreSQL 14.
func TestOldPostgresIsRefused(t *testing.T) {
	raw := os.Getenv("MATURA_TEST_OLD_POSTGRES_URL")
	if raw == "" {
		t.Skip("MATURA_TEST_OLD_POSTGRES_URL is not set (a superuser connection to a PostgreSQL 14 server)")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	old, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { old.Close(ctx) })
	e := newEnv(t, false)
	port, _ := strconv.Atoi(u.Port())
	pw, _ := u.User.Password()
	e.register(store.NewDBServer{Name: "old-" + e.sfx, AdminPassword: pw})
	if _, err := e.su.Exec(ctx, `UPDATE service_instance SET host = $1, port = $2, admin_user = $3`,
		u.Hostname(), port, u.User.Username()); err != nil {
		t.Fatal(err)
	}
	e.st.SetPasswordRotation(period)
	shared, own := e.tenant("sh-"+e.sfx, ""), e.tenant("da-"+e.sfx, "database")
	schema := e.tenant("sa-"+e.sfx, "schema")
	e.round(3)
	e.failedWith(shared, "PostgreSQL 15 or newer is required", "14.")
	e.failedWith(own, "PostgreSQL 15 or newer is required")
	e.failedWith(schema, "PostgreSQL 15 or newer is required")
	var made int
	if err := old.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_roles WHERE rolname LIKE $1)
		+ (SELECT count(*) FROM pg_database WHERE datname LIKE $1)`, e.app.Slug+"%").Scan(&made); err != nil || made != 0 {
		t.Fatalf("%d roles and databases were made on the old server (%v)", made, err)
	}

	// as provisioned by an earlier release
	driver := &placement.Postgres{Store: e.st, Keys: e.keys}
	placement.OnOldServers(driver)
	e.prov.Drivers = map[string]placement.Driver{"postgres": driver}
	e.due()
	e.round(3)
	e.provisioned(shared)
	e.provisioned(own)
	e.provisioned(schema)
	e.prov.Drivers = nil // this release's

	c := e.credentials(shared, false)
	cfg := old.Config().Copy()
	cfg.Database = c.Database
	in, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(ctx) })
	e.sql(in, `GRANT CREATE ON SCHEMA public TO PUBLIC`)
	e.driftDue()
	e.round(3)
	if got := e.drifted(shared) + e.drifted(own) + e.drifted(schema); got != "" {
		t.Errorf("drift on the old server: %q", got)
	}
	if _, err := e.connect(c).Exec(ctx, `CREATE TABLE planted (id int)`); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("the runtime role may create in public: %v", err)
	}
	e.age()
	e.round(3) // two logins of their own and the shared pair
	e.connect(e.credentials(shared, false))
	e.connect(e.credentials(own, false))
	e.act(own, "suspend")
	e.round(1)
	e.act(own, "resume")
	e.round(1)
	e.connect(e.credentials(own, false))
	e.deleteTenant(own)
	e.deleteTenant(schema)
	t.Cleanup(func() {
		for _, s := range []string{"DROP DATABASE IF EXISTS " + pgName(c.Database) + " WITH (FORCE)",
			"DROP ROLE IF EXISTS " + pgName(c.User), "DROP ROLE IF EXISTS " + pgName(e.app.Slug+"_owner")} {
			if _, err := old.Exec(ctx, s); err != nil {
				t.Log(err)
			}
		}
	})
}
