// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// Names are not proof of ownership (technical specification §7.1): a database, schema or role that is already there is
// taken over only when it is the placement's own.

func pgName(n string) string { return pgx.Identifier{n}.Sanitize() }

func (e *env) sql(c *pgx.Conn, statements ...string) {
	e.t.Helper()
	for _, s := range statements {
		if _, err := c.Exec(ctx, s); err != nil {
			e.t.Fatalf("%s: %v", s, err)
		}
	}
}

// otherApp applies a second app; its tenants are created with e.as.
func (e *env) otherApp(slug string) store.App {
	e.t.Helper()
	a, _, err := e.st.ApplyApp(ctx, operator, store.Manifest{
		Slug: slug, Name: "Other",
		Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:9001/cb"}, PublicClient: true},
		Roles: []store.RoleDef{{Name: "user", Permissions: []string{"thing.read"}}}, DefaultRole: "user",
		Tenancy: store.Tenancy{Modes: []string{"shared", "schema", "database"}, Managers: []string{"platform"}},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

// as is the same environment, seen by another app.
func (e *env) as(app store.App) *env {
	c := *e
	c.app = app
	return &c
}

// failedWith checks that the tenant's placement failed and that its error says all of this.
func (e *env) failedWith(tid uuid.UUID, want ...string) {
	e.t.Helper()
	p := e.placement(tid)
	msg := ""
	if p.Error != nil {
		msg = *p.Error
	}
	if p.State != "failed" {
		e.t.Fatalf("placement is %s %q, want failed with %q", p.State, msg, want)
	}
	for _, w := range want {
		if !strings.Contains(msg, w) {
			e.t.Fatalf("placement failed with %q, want %q", msg, w)
		}
	}
}

func (e *env) keeps(c store.Credentials) {
	e.t.Helper()
	conn, err := dial(c)
	if err != nil {
		e.t.Fatalf("%s can no longer connect to %s: %v", c.User, c.Database, err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM keep`).Scan(&n); err != nil || n != 1 {
		e.t.Fatalf("%s: its data: %d %v", c.User, n, err)
	}
}

func (e *env) fill(tid uuid.UUID) store.Credentials {
	e.t.Helper()
	c := e.credentials(tid, false)
	e.sql(e.connect(c), `CREATE TABLE keep (id int)`, `INSERT INTO keep VALUES (1)`)
	return c
}

// TestTenantDatabaseIsNeverABridge: tenant "x-bridge" of app "a" and the bridge database of app "a-t-x" do not get
// one name, so deleting that tenant leaves the other app's tenants alone.
func TestTenantDatabaseIsNeverABridge(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	x := "y" + e.sfx
	d := e.tenant(x+"-bridge", "database")
	e.round(1)
	e.provisioned(d)
	other := e.as(e.otherApp(e.app.Slug + "-t-" + x))
	s := other.tenant("s-"+e.sfx, "schema")
	e.round(1)
	other.provisioned(s)
	if a, b := e.credentials(d, false).Database, other.credentials(s, false).Database; a == b {
		t.Fatalf("a tenant's database is another app's bridge database: %s", a)
	}
	c := other.fill(s)
	e.deleteTenant(d)
	other.keeps(c)
}

// legacyBridgeTenant gives a database-mode tenant of e's app a database of the name another app's bridge would have,
// as releases before this one named it.
func (e *env) legacyBridgeTenant(bridge string) uuid.UUID {
	e.t.Helper()
	d := e.tenant("old-"+ids.New().String()[24:], "database")
	e.round(1)
	was := e.credentials(d, false).Database
	e.sql(e.su, "ALTER DATABASE "+pgName(was)+" RENAME TO "+pgName(bridge))
	if _, err := e.su.Exec(ctx, `UPDATE binding SET database_name = $2, location_label = $2 WHERE tenant_id = $1`,
		d, bridge); err != nil {
		e.t.Fatal(err)
	}
	return d
}

// TestATenantsDatabaseIsNotTakenAsBridge: an installation that already holds a tenant database under an app's bridge
// name does not put that app's schemas into it.
func TestATenantsDatabaseIsNotTakenAsBridge(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	other := e.as(e.otherApp(e.app.Slug + "-o"))
	bridge := strings.ReplaceAll(other.app.Slug, "-", "_") + "_bridge"
	d := e.legacyBridgeTenant(bridge)
	c := e.fill(d)
	s := other.tenant("s-"+e.sfx, "schema")
	e.round(1)
	other.failedWith(s, bridge, "database-mode")
	var schemas int
	if err := e.superIn(bridge).QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname LIKE 't\_%'`).
		Scan(&schemas); err != nil || schemas != 0 {
		t.Fatalf("%d schemas were put into a tenant's database (%v)", schemas, err)
	}
	e.keeps(c)
}

// TestAnAdoptedBridgeSurvivesItsOwnersDeletion: where an earlier release already put an app's schemas into another
// app's tenant database, the drift pass says so, no schema is added, and deleting that tenant removes only its own.
func TestAnAdoptedBridgeSurvivesItsOwnersDeletion(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			other := e.as(e.otherApp(e.app.Slug + "-o"))
			s := other.tenant("s-"+e.sfx, "schema")
			e.round(1)
			sc := other.fill(s)
			d := e.tenant("d-"+e.sfx, "database")
			e.round(1)
			dc := e.credentials(d, false)
			// what the earlier release left: the bridge database is the tenant's, and its record names it
			e.sql(e.su, "DROP DATABASE "+pgName(dc.Database)+" WITH (FORCE)",
				"ALTER DATABASE "+pgName(sc.Database)+" OWNER TO "+pgName(dc.User),
				"COMMENT ON DATABASE "+pgName(sc.Database)+" IS NULL")
			if _, err := e.su.Exec(ctx, `UPDATE binding SET database_name = $2, location_label = $2 WHERE tenant_id = $1`,
				d, sc.Database); err != nil {
				t.Fatal(err)
			}
			dc.Database = sc.Database
			e.sql(e.connect(dc), `CREATE TABLE public.own (id int)`)

			e.driftDue()
			e.round(2)
			if got := e.drifted(d); !strings.Contains(got, "more than one") {
				t.Errorf("the tenant whose database holds another app's schemas: %q", got)
			}
			if got := other.drifted(s); !strings.Contains(got, "belongs to role") {
				t.Errorf("the schema tenant inside another tenant's database: %q", got)
			}
			s2 := other.tenant("s2-"+e.sfx, "schema")
			e.round(1)
			other.failedWith(s2, sc.Database, "database-mode")

			e.deleteTenant(d)
			other.keeps(sc)
			if db, r := e.exists(sc.Database, dc.User); !db || r {
				t.Errorf("after the deletion: database %v, the deleted tenant's role %v", db, r)
			}
			var left int
			if err := e.superIn(sc.Database).QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname = 'own'`).
				Scan(&left); err != nil || left != 0 {
				t.Errorf("the deleted tenant's table is still there: %d %v", left, err)
			}
			var audited int
			if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action = 'binding.database.kept'`).
				Scan(&audited); err != nil || audited != 1 {
				t.Errorf("audited %d (%v)", audited, err)
			}
		})
	}
}

// TestAnOperatorsDatabaseIsNotTakenAsBridge: a database the operator already has under the bridge's name, or one
// another installation made, is left as it is until the operator says it is the app's.
func TestAnOperatorsDatabaseIsNotTakenAsBridge(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			var server store.DBServer
			if admin == "managed" {
				server = e.managedServer()
			} else {
				server = e.server("")
			}
			bridge := e.app.Slug + "_bridge"
			e.sql(e.su, "CREATE DATABASE "+pgName(bridge)+" OWNER "+pgName(server.AdminUser))
			mine := e.superIn(bridge)
			e.sql(mine, `CREATE TABLE ledger (id int)`, "ALTER TABLE ledger OWNER TO "+pgName(server.AdminUser))
			tid := e.tenant("s-"+e.sfx, "schema")
			e.round(1)
			e.failedWith(tid, bridge, "COMMENT ON DATABASE")
			var open bool
			if err := mine.QueryRow(ctx, `SELECT has_database_privilege('public', current_database(), 'CONNECT')`).
				Scan(&open); err != nil || !open {
				t.Fatalf("the operator's database was closed: %v %v", open, err)
			}
			e.sql(e.su, "COMMENT ON DATABASE "+pgName(bridge)+" IS 'matura bridge app="+ids.New().String()+" service=main'")
			e.due()
			e.round(1)
			e.failedWith(tid, bridge)

			// the statement the error gives hands the database to the app
			e.sql(e.su, "COMMENT ON DATABASE "+pgName(bridge)+" IS 'matura bridge app="+e.app.ID.String()+" service=main'")
			e.due()
			e.round(1)
			e.provisioned(tid)
			e.connect(e.credentials(tid, false))
		})
	}
}

// TestBridgeDatabasesOfBefore: a bridge database made by an earlier release carries no mark; the placements on record
// say whose it is, also after the server's admin role was changed. One left empty by an interrupted attempt is
// finished.
func TestBridgeDatabasesOfBefore(t *testing.T) {
	e := newEnv(t, false)
	e.managedServer()
	bridge := e.app.Slug + "_bridge"
	admin := e.app.Slug + "zz_admin"
	// what an attempt that stopped right after creating it left
	e.sql(e.su, "CREATE DATABASE "+pgName(bridge)+" OWNER "+pgName(admin))
	first := e.tenant("a-"+e.sfx, "schema")
	e.round(1)
	e.provisioned(first)
	var mark string
	if err := e.su.QueryRow(ctx, `SELECT coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database
		WHERE datname = $1`, bridge).Scan(&mark); err != nil || !strings.Contains(mark, e.app.ID.String()) {
		t.Fatalf("the bridge database is marked %q (%v)", mark, err)
	}
	c := e.fill(first)
	// as an earlier release left it, and owned by an admin role since replaced
	previous := e.app.Slug + "zz_previous"
	e.sql(e.su, "COMMENT ON DATABASE "+pgName(bridge)+" IS NULL", "CREATE ROLE "+pgName(previous),
		"ALTER DATABASE "+pgName(bridge)+" OWNER TO "+pgName(previous),
		"GRANT "+pgName(previous)+" TO "+pgName(admin)+" WITH ADMIN OPTION")
	second := e.tenant("b-"+e.sfx, "schema")
	e.round(1)
	e.provisioned(second)
	e.connect(e.credentials(second, false))
	e.keeps(c)
}

// TestSharedRolesAreNotAdopted: shared mode's roles have names an operator may use already. Matura takes such a role
// over only when it made it, by its mark or its own records.
func TestSharedRolesAreNotAdopted(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			var server store.DBServer
			if admin == "managed" {
				server = e.managedServer()
			} else {
				server = e.server("")
			}
			role := e.app.Slug + "_app"
			e.sql(e.su, "CREATE ROLE "+pgName(role)+" LOGIN PASSWORD 'theirs'")
			if admin == "managed" {
				e.sql(e.su, "GRANT "+pgName(role)+" TO "+pgName(server.AdminUser)+" WITH ADMIN OPTION")
			}
			tid := e.tenant("a-"+e.sfx, "")
			e.round(1)
			e.failedWith(tid, role, "COMMENT ON ROLE")
			theirs := store.Credentials{Host: server.Host, Port: server.Port, Database: "postgres", User: role,
				Password: "theirs"}
			e.connect(theirs).Close(ctx) // its password is as it was

			e.sql(e.su, "COMMENT ON ROLE "+pgName(role)+" IS 'matura role app="+e.app.ID.String()+" service=main'")
			e.due()
			e.round(1)
			e.provisioned(tid)

			// roles of an earlier release carry no mark: the placements on record vouch for them
			e.sql(e.su, "COMMENT ON ROLE "+pgName(role)+" IS NULL",
				"COMMENT ON ROLE "+pgName(e.app.Slug+"_owner")+" IS NULL")
			second := e.tenant("b-"+e.sfx, "")
			e.round(1)
			e.provisioned(second)
			e.connect(e.credentials(second, false))
		})
	}
}

// TestAnotherRolesSchemaIsNotAdopted: a schema of a tenant's name that belongs to another role is not handed to the
// tenant.
func TestAnotherRolesSchemaIsNotAdopted(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	first := e.tenant("a-"+e.sfx, "schema")
	e.round(1)
	bridge := e.credentials(first, false).Database
	in := e.superIn(bridge)
	e.sql(in, `CREATE SCHEMA t_b_`+e.sfx)
	tid := e.tenant("b-"+e.sfx, "schema")
	e.round(1)
	e.failedWith(tid, "t_b_"+e.sfx, "belongs to role")
}
