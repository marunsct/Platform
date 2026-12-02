// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// TestProvisionedRolesAreConfined: no role the provisioner makes can escape row-level security or administer the
// server, and in every mode the credentials work and reach only what they should.
func TestProvisionedRolesAreConfined(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	sh := e.tenant("sh-"+e.sfx, "")
	sa := e.tenant("sa-"+e.sfx, "schema")
	da := e.tenant("da-"+e.sfx, "database")
	e.round(3)
	for _, tid := range []uuid.UUID{sh, sa, da} {
		e.provisioned(tid)
		for _, migrate := range []bool{false, true} {
			c := e.credentials(tid, migrate)
			var super, createdb, createrole, bypass bool
			if err := e.connect(c).QueryRow(ctx, `SELECT rolsuper, rolcreatedb, rolcreaterole, rolbypassrls FROM pg_roles
				WHERE rolname = current_user`).Scan(&super, &createdb, &createrole, &bypass); err != nil {
				t.Fatal(err)
			}
			if super || createdb || createrole || bypass {
				t.Errorf("role %s: superuser %v, createdb %v, createrole %v, bypassrls %v", c.User, super, createdb,
					createrole, bypass)
			}
		}
	}

	// shared: what the owner creates, the runtime role reads and writes but cannot change or switch RLS off on
	owner, runtime := e.connect(e.credentials(sh, true)), e.connect(e.credentials(sh, false))
	if _, err := owner.Exec(ctx, `CREATE TABLE item (id serial PRIMARY KEY, tenant_id uuid);
		ALTER TABLE item ENABLE ROW LEVEL SECURITY; ALTER TABLE item FORCE ROW LEVEL SECURITY;
		CREATE POLICY p ON item USING (true)`); err != nil {
		t.Fatalf("owner migrates: %v", err)
	}
	if _, err := runtime.Exec(ctx, `INSERT INTO item (tenant_id) VALUES ($1)`, sh); err != nil {
		t.Fatalf("runtime role writes a table the owner created: %v", err)
	}
	for _, stmt := range []string{`CREATE TABLE other (id int)`, `ALTER TABLE item DISABLE ROW LEVEL SECURITY`,
		`DROP TABLE item`, `TRUNCATE item`} {
		if _, err := runtime.Exec(ctx, stmt); err == nil {
			t.Errorf("runtime role ran %q", stmt)
		}
	}

	// the schema tenant's role starts in its own schema and cannot make another or use public
	sc := e.credentials(sa, false)
	conn := e.connect(sc)
	var schema string
	if err := conn.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil || schema != sc.SearchPath {
		t.Errorf("current schema %q (%v), want %q", schema, err, sc.SearchPath)
	}
	for _, stmt := range []string{`CREATE SCHEMA extra`, `CREATE TABLE public.leak (id int)`} {
		if _, err := conn.Exec(ctx, stmt); err == nil {
			t.Errorf("schema-mode role ran %q", stmt)
		}
	}

	// no role reaches another mode's database
	for _, from := range []store.Credentials{e.credentials(sh, false), sc, e.credentials(da, false)} {
		for _, to := range []string{e.credentials(sh, false).Database, sc.Database, e.credentials(da, false).Database} {
			if to == from.Database {
				continue
			}
			cross := from
			cross.Database = to
			if c, err := dial(cross); err == nil {
				c.Close(ctx)
				t.Errorf("role %s connected to database %s", from.User, to)
			}
		}
	}
}

// TestFailuresAreRecordedAndRetried: a step that fails leaves the reason on the placement and waits before the next
// attempt; once the cause is gone it finishes.
func TestFailuresAreRecordedAndRetried(t *testing.T) {
	e := newEnv(t, false)
	tid := e.tenant("late-"+e.sfx, "database")

	failed := func(want string, attempts int) {
		t.Helper()
		p := e.placement(tid)
		if p.State != "failed" || p.Error == nil || !strings.Contains(*p.Error, want) {
			msg := ""
			if p.Error != nil {
				msg = *p.Error
			}
			t.Fatalf("placement %s %q, want failed with %q", p.State, msg, want)
		}
		var n int
		var wait time.Duration
		if err := e.su.QueryRow(ctx, `SELECT attempts, next_attempt_at - now() FROM placement WHERE tenant_id = $1`, tid).
			Scan(&n, &wait); err != nil {
			t.Fatal(err)
		}
		// 1 minute doubling
		if low := time.Minute << (attempts - 1); n != attempts || wait <= low-15*time.Second || wait > low {
			t.Fatalf("after %d attempts the next is in %s", n, wait)
		}
	}
	e.round(1)
	failed("no active database server", 1)
	e.round(0) // not due yet

	server := e.server("wrong-password")
	var trust bool
	if err := e.su.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_hba_file_rules WHERE type = 'host' AND auth_method = 'trust'
		AND address NOT IN ('127.0.0.1', '::1'))`).Scan(&trust); err != nil {
		t.Fatal(err)
	}
	if !trust { // a server that trusts every connection cannot refuse a password
		e.due()
		e.round(1)
		failed("connect to database server as admin", 2)
	} else {
		if _, err := e.su.Exec(ctx, `UPDATE placement SET attempts = 1`); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(os.Getenv("MATURA_TEST_DATABASE_URL"))
	right, _ := u.User.Password()
	if right == "" {
		right = "unused-with-trust-auth"
	}
	if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, server.ID, store.DBServerPatch{AdminPassword: &right}); err != nil {
		t.Fatal(err)
	}
	e.due()
	e.round(1)
	e.provisioned(tid)
	e.connect(e.credentials(tid, false))
}

// TestHalfDoneProvisioningIsFinished: storage left by an attempt that stopped before it was recorded is taken over,
// with a new password.
func TestHalfDoneProvisioningIsFinished(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	for _, mode := range []string{"", "schema", "database"} {
		tid := e.tenant("half-"+mode+"-"+e.sfx, mode)
		e.round(1)
		e.provisioned(tid)
		before := e.credentials(tid, false)
		// as if the record of what was created had been lost
		if _, err := e.su.Exec(ctx, `UPDATE placement SET state = 'requested', db_server_id = NULL, database_name = NULL,
			schema_name = NULL, role_name = NULL, role_secret = NULL, owner_role_name = NULL, owner_role_secret = NULL,
			next_attempt_at = now() WHERE tenant_id = $1`, tid); err != nil {
			t.Fatal(err)
		}
		e.round(1)
		e.provisioned(tid)
		after := e.credentials(tid, false)
		if after.Database != before.Database || after.User != before.User || after.SearchPath != before.SearchPath {
			t.Fatalf("%q: a retry made other storage: %+v then %+v", mode, before, after)
		}
		if after.Password == before.Password {
			t.Errorf("%q: the retry kept the password", mode)
		}
		e.connect(after)
	}
}

// TestDropRemovesOnlyThatTenant: dropping a retired placement removes the tenant's schema or database and role, and
// nothing of the others; the shared database and its roles stay.
func TestDropRemovesOnlyThatTenant(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	tenants := map[string]uuid.UUID{}
	for name, plan := range map[string]string{"sh1": "", "sh2": "", "sa": "schema", "sb": "schema", "da": "database",
		"db": "database"} {
		tenants[name] = e.tenant(name+"-"+e.sfx, plan)
	}
	e.round(6)
	creds := map[string]store.Credentials{}
	for name, tid := range tenants {
		creds[name] = e.credentials(tid, false)
	}
	if creds["sh1"].Database != creds["sh2"].Database || creds["sh1"].User != creds["sh2"].User {
		t.Fatalf("shared mode: %+v %+v", creds["sh1"], creds["sh2"])
	}
	for _, n := range []string{"sa", "sb"} {
		if _, err := e.connect(creds[n]).Exec(ctx, `CREATE TABLE keep (id int)`); err != nil {
			t.Fatal(err)
		}
	}
	schema := func(c store.Credentials) bool {
		in := c
		// look with the surviving schema tenant's role: pg_namespace is readable by all
		in.User, in.Password = creds["sb"].User, creds["sb"].Password
		var ok bool
		if err := e.connect(in).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`,
			c.SearchPath).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}

	e.deleteTenant(tenants["sa"])
	if db, role := e.exists(creds["sa"].Database, creds["sa"].User); !db || role || schema(creds["sa"]) {
		t.Errorf("schema drop: database %v, role %v, schema %v", db, role, schema(creds["sa"]))
	}
	if !schema(creds["sb"]) {
		t.Error("dropping one schema tenant removed another's schema")
	}
	if _, err := e.connect(creds["sb"]).Exec(ctx, `SELECT * FROM keep`); err != nil {
		t.Errorf("the other schema tenant: %v", err)
	}

	e.deleteTenant(tenants["da"])
	if db, role := e.exists(creds["da"].Database, creds["da"].User); db || role {
		t.Errorf("database drop: database %v, role %v", db, role)
	}
	e.connect(creds["db"])

	e.deleteTenant(tenants["sh1"])
	if db, role := e.exists(creds["sh1"].Database, creds["sh1"].User); !db || !role {
		t.Errorf("shared drop removed the shared storage: database %v, role %v", db, role)
	}
	e.connect(creds["sh2"])
	var secretsLeft int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM placement WHERE state = 'deleted'
		AND (role_secret IS NOT NULL OR owner_role_secret IS NOT NULL)`).Scan(&secretsLeft); err != nil || secretsLeft != 0 {
		t.Errorf("%d deleted placements keep sealed passwords (%v)", secretsLeft, err)
	}
}

// TestRunProvisionsUntilStopped: the loop takes the leader lock, works through what is due and returns when told to,
// releasing the lock for the next replica.
func TestRunProvisionsUntilStopped(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	e.prov.Interval = 20 * time.Millisecond
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { e.prov.Run(run); close(done) }()
	defer stop()
	for _, name := range []string{"one", "two"} { // the second arrives while it is already leading
		tid := e.tenant(name+"-"+e.sfx, "schema")
		for end := time.Now().Add(20 * time.Second); e.placement(tid).State != "provisioned"; {
			if time.Now().After(end) {
				t.Fatalf("%s was never provisioned: %+v", name, e.placement(tid))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	_, release, ok, err := e.st.TryLeader(ctx, 7351004)
	if err != nil || !ok {
		t.Fatalf("the leader lock was not released: %v %v", ok, err)
	}
	release()
}

// TestServerChoiceRetryCapAndDisable: a new placement goes to the server with the fewest placements; the retry wait
// stops growing at an hour; and disabling an app leaves the tenant's credentials working, for an hour at a time.
func TestServerChoiceRetryCapAndDisable(t *testing.T) {
	e := newEnv(t, false)
	first := e.serverNamed("a-"+e.sfx, false)
	one := e.tenant("one-"+e.sfx, "database")
	e.round(1)
	second := e.serverNamed("b-"+e.sfx, false)
	two := e.tenant("two-"+e.sfx, "database")
	e.round(1)
	if a, b := *e.provisioned(one).DBServerID, *e.provisioned(two).DBServerID; a != first.ID || b != second.ID {
		t.Fatalf("placed on %s and %s, want %s and %s", a, b, first.ID, second.ID)
	}

	if err := e.st.DisableApp(ctx, operator, one, e.app.Slug); err != nil {
		t.Fatal(err)
	}
	c := e.credentials(one, false)
	e.connect(c)
	if d := time.Until(c.ExpiresAt); d < 59*time.Minute || d > time.Hour {
		t.Errorf("expires in %s", d)
	}

	draining := "draining"
	for _, id := range []uuid.UUID{first.ID, second.ID} {
		if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, id, store.DBServerPatch{Status: &draining}); err != nil {
			t.Fatal(err)
		}
	}
	tid := e.tenant("late-"+e.sfx, "database")
	if _, err := e.su.Exec(ctx, `UPDATE placement SET attempts = 20 WHERE tenant_id = $1`, tid); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	var wait time.Duration
	if err := e.su.QueryRow(ctx, `SELECT next_attempt_at - now() FROM placement WHERE tenant_id = $1`, tid).
		Scan(&wait); err != nil || wait <= 59*time.Minute || wait > time.Hour {
		t.Fatalf("after many failures the next attempt is in %s (%v)", wait, err)
	}
}
