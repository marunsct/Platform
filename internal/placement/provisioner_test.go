// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var (
	ctx      = context.Background()
	operator = store.Scope{Operator: true}
)

// env is a control-plane database, a provisioner and one app; the test Postgres server is also the data server.
type env struct {
	t     *testing.T
	st    *store.Store
	su    *pgx.Conn // superuser on the control-plane database
	keys  secrets.KeyManager
	prov  *placement.Provisioner
	app   store.App
	owner uuid.UUID
	sfx   string
}

// newEnv registers an app whose slug is unique on the shared test server (databases and roles are server-wide);
// longSlug gives it the longest slug allowed.
func newEnv(t *testing.T, longSlug bool) *env {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { su.Close(ctx) })
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: store.New(pool), su: su, keys: keys}
	e.prov = &placement.Provisioner{Store: e.st, Keys: keys}
	id := strings.ReplaceAll(ids.New().String(), "-", "")
	e.sfx = id[len(id)-10:]
	slug := "pv" + e.sfx
	if longSlug {
		slug += strings.Repeat("x", 40-len(slug))
	}
	e.app, _, err = e.st.ApplyApp(ctx, operator, store.Manifest{
		Slug: slug, Name: "Provisioned",
		Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:9000/cb"}, PublicClient: true},
		Roles: []store.RoleDef{{Name: "user", Permissions: []string{"thing.read"}}}, DefaultRole: "user",
		Tenancy: store.Tenancy{Modes: []string{"shared", "schema", "database"}, Managers: []string{"platform"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "o@" + e.sfx + ".test", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	e.owner = u.ID
	for _, m := range []string{"schema", "database"} {
		mode := m
		if _, err := e.st.PutPlan(ctx, operator, store.Plan{ID: m, DataModeRequired: &mode}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { dropStorage(t, "pv"+e.sfx) })
	return e
}

func dropStorage(t *testing.T, prefix string) {
	admin, err := pgx.Connect(ctx, os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	defer admin.Close(ctx)
	for _, kind := range []struct{ list, drop, suffix string }{
		{`SELECT datname::text FROM pg_database WHERE datname LIKE $1`, "DROP DATABASE IF EXISTS ", " WITH (FORCE)"},
		// ordered, so that the admin role managedServer makes (…zz_admin) goes after the roles it granted
		{`SELECT rolname::text FROM pg_roles WHERE rolname LIKE $1 ORDER BY rolname COLLATE "C"`, "DROP ROLE IF EXISTS ", ""},
	} {
		rows, _ := admin.Query(ctx, kind.list, prefix+"%")
		names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, n := range names {
			if _, err := admin.Exec(ctx, kind.drop+pgx.Identifier{n}.Sanitize()+kind.suffix); err != nil {
				t.Errorf("cleanup %s: %v", n, err)
			}
		}
	}
}

// server registers the test Postgres server with this admin password ("" the right one).
func (e *env) server(password string) store.DBServer {
	e.t.Helper()
	return e.register(store.NewDBServer{Name: "pg-" + e.sfx, AdminPassword: password})
}

// serverNamed registers the test Postgres server under a name of its own.
func (e *env) serverNamed(name string, dedicated bool) store.DBServer {
	e.t.Helper()
	return e.register(store.NewDBServer{Name: name, Dedicated: dedicated})
}

// register fills in the test server's address and, unless given, its admin credentials.
func (e *env) register(in store.NewDBServer) store.DBServer {
	e.t.Helper()
	u, err := url.Parse(os.Getenv("MATURA_TEST_DATABASE_URL"))
	if err != nil {
		e.t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = 5432
	}
	if in.AdminPassword == "" {
		var ok bool
		if in.AdminPassword, ok = u.User.Password(); !ok {
			in.AdminPassword = "unused-with-trust-auth"
		}
	}
	if in.AdminUser == "" {
		in.AdminUser = u.User.Username()
	}
	in.Host, in.Port, in.SSLMode = u.Hostname(), port, "disable"
	s, err := e.st.CreateDBServer(ctx, operator, e.keys, in)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// tenant creates a tenant on the plan ("" shared) and enables the app, which requests a placement.
func (e *env) tenant(slug, plan string) uuid.UUID {
	e.t.Helper()
	tn, err := e.st.CreateTenant(ctx, operator, store.NewTenant{Slug: slug, Name: slug, Plan: plan}, e.owner)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.EnableApp(ctx, operator, tn.ID, e.app.Slug); err != nil {
		e.t.Fatal(err)
	}
	return tn.ID
}

func (e *env) round(want int) {
	e.t.Helper()
	n, err := e.prov.Round(ctx)
	if err != nil || n != want {
		e.t.Fatalf("round handled %d placements (%v), want %d", n, err, want)
	}
}

func (e *env) placement(tid uuid.UUID) store.Placement {
	e.t.Helper()
	p, err := e.st.AppPlacement(ctx, e.app, tid)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) provisioned(tid uuid.UUID) store.Placement {
	e.t.Helper()
	p := e.placement(tid)
	if p.State != "provisioned" || p.Error != nil {
		msg := ""
		if p.Error != nil {
			msg = *p.Error
		}
		e.t.Fatalf("placement is %s %q, want provisioned", p.State, msg)
	}
	return p
}

func (e *env) credentials(tid uuid.UUID, migrate bool) store.Credentials {
	e.t.Helper()
	c, err := e.st.PlacementCredentials(ctx, e.keys, e.app, tid, migrate)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func dial(c store.Credentials) (*pgx.Conn, error) {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(c.User, c.Password),
		Host: fmt.Sprintf("%s:%d", c.Host, c.Port), Path: "/" + c.Database,
		RawQuery: "sslmode=disable&connect_timeout=5"}
	return pgx.Connect(ctx, u.String())
}

func (e *env) connect(c store.Credentials) *pgx.Conn {
	e.t.Helper()
	conn, err := dial(c)
	if err != nil {
		e.t.Fatalf("connect as %s to %s: %v", c.User, c.Database, err)
	}
	e.t.Cleanup(func() { conn.Close(ctx) })
	return conn
}

// exists says whether a database and a role of these names are on the data server.
func (e *env) exists(database, role string) (db, r bool) {
	e.t.Helper()
	if err := e.su.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1),
		EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $2)`, database, role).Scan(&db, &r); err != nil {
		e.t.Fatal(err)
	}
	return db, r
}

// due makes every placement due now, as after its retry wait.
func (e *env) due() {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE placement SET next_attempt_at = now()`); err != nil {
		e.t.Fatal(err)
	}
}

// deleteTenant deletes the tenant and has the app confirm its data is gone.
func (e *env) deleteTenant(tid uuid.UUID) {
	e.t.Helper()
	if _, err := e.st.ChangeTenantStatus(ctx, operator, tid, store.TenantAction{Do: "delete"}); err != nil {
		e.t.Fatal(err)
	}
	if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		e.t.Fatalf("purge: %d %v", n, err)
	}
	e.round(0) // nothing is dropped before the app confirms
	if _, err := e.st.PlacementDataDeleted(ctx, e.app, tid); err != nil {
		e.t.Fatal(err)
	}
	e.round(1)
	if p := e.placement(tid); p.State != "deleted" {
		e.t.Fatalf("placement after the drop is %s", p.State)
	}
}

// TestLongSlugsGetSeparateDatabases: slugs of 40 characters make a database name longer than Postgres keeps. Tenants
// whose slugs differ only past the cut still get a database each, and deleting one leaves the other's data.
func TestLongSlugsGetSeparateDatabases(t *testing.T) {
	e := newEnv(t, true)
	e.server("")
	common := "acme-corporation-europe-" + e.sfx[:4] // longer than what is left of 63 bytes after "<app>_t_"
	a := e.tenant(common+"-prod", "database")
	b := e.tenant(common+"-test", "database")
	e.round(2)
	e.provisioned(a)
	e.provisioned(b)
	ca, cb := e.credentials(a, false), e.credentials(b, false)
	if ca.Database == cb.Database {
		t.Fatalf("two tenants share database %s", ca.Database)
	}
	if len(ca.Database) > 63 || len(cb.Database) > 63 {
		t.Fatalf("names longer than Postgres keeps: %q %q", ca.Database, cb.Database)
	}
	if _, err := e.connect(ca).Exec(ctx, `CREATE TABLE keep (id int); INSERT INTO keep VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	conn := e.connect(cb) // B's credentials work
	conn.Close(ctx)
	e.deleteTenant(b)
	var n int
	if err := e.connect(ca).QueryRow(ctx, `SELECT count(*) FROM keep`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tenant A's data after tenant B was deleted: %d %v", n, err)
	}
}

// TestRefusesAnotherRolesDatabase: a database of the wanted name that belongs to some other role is not adopted (and
// so never dropped on this tenant's behalf).
func TestRefusesAnotherRolesDatabase(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	slug := "taken-" + e.sfx
	name := strings.ReplaceAll(e.app.Slug+"_t_"+slug, "-", "_")
	if _, err := e.su.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	tid := e.tenant(slug, "database")
	e.round(1)
	p := e.placement(tid)
	if p.State != "failed" || p.Error == nil || !strings.Contains(*p.Error, "belongs to") {
		t.Fatalf("placement over another role's database: %s %v", p.State, p.Error)
	}
	e.deleteTenant(tid)
	if db, _ := e.exists(name, ""); !db {
		t.Fatal("deleting the tenant dropped a database that was never its own")
	}
}

// TestRetryClosesADatabaseLeftOpen: an attempt that stopped between creating a database and revoking CONNECT from
// PUBLIC is closed by the next one.
func TestRetryClosesADatabaseLeftOpen(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	other := e.tenant("other-"+e.sfx, "database")
	e.round(1)
	slug := "open-" + e.sfx
	tid := e.tenant(slug, "database")
	// what the first attempt left: the role, and its database still open to PUBLIC
	hex := strings.ReplaceAll(tid.String(), "-", "")
	role := strings.ReplaceAll(e.app.Slug+"_t_"+hex[len(hex)-12:], "-", "_")
	name := strings.ReplaceAll(e.app.Slug+"_t_"+slug, "-", "_")
	for _, stmt := range []string{`CREATE ROLE ` + pgx.Identifier{role}.Sanitize() + ` LOGIN`,
		`CREATE DATABASE ` + pgx.Identifier{name}.Sanitize() + ` OWNER ` + pgx.Identifier{role}.Sanitize()} {
		if _, err := e.su.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	e.round(1)
	e.provisioned(tid)
	e.connect(e.credentials(tid, false))
	cross := e.credentials(other, false)
	cross.Database = name
	if c, err := dial(cross); err == nil {
		c.Close(ctx)
		t.Fatal("another tenant's role connected to the database")
	}
}

// TestSharedTenantsKeepWorkingCredentials: tenants in shared mode use the same roles, so provisioning one more leaves
// the credentials already handed out for the others working.
func TestSharedTenantsKeepWorkingCredentials(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	var tenants []uuid.UUID
	for _, name := range []string{"first", "second", "third"} {
		tid := e.tenant(name+"-"+e.sfx, "")
		e.round(1)
		e.provisioned(tid)
		tenants = append(tenants, tid)
		for i, earlier := range tenants {
			for _, migrate := range []bool{false, true} {
				c, err := dial(e.credentials(earlier, migrate))
				if err != nil {
					t.Fatalf("after provisioning %q, tenant %d (migrate %v) cannot connect: %v", name, i+1, migrate, err)
				}
				c.Close(ctx)
			}
		}
	}
	// passwords that exist but cannot be opened are an error, not a reason to set new ones
	var server uuid.UUID
	if err := e.su.QueryRow(ctx, `SELECT db_server_id FROM placement WHERE tenant_id = $1`, tenants[0]).Scan(&server); err != nil {
		t.Fatal(err)
	}
	other, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, found, err := e.st.SharedRolePasswords(ctx, other, e.app.ID, server); found || err == nil {
		t.Fatalf("passwords sealed under another key: found %v, %v", found, err)
	}
}
