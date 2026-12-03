// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/placement"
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

// --- Matura deletes (delete.by: matura, ADR 0012 §5.3, package W7) ------------------------------------------------

// deleteLogin makes a login that can delete in the app's database, with the privileges `matura data grants --purpose
// delete` prints for the notes map, registers it as the service's delete login and tests it, as an operator does.
func (e *dataEnv) deleteLogin() store.DataLogin {
	e.t.Helper()
	role, pw := "w7del"+e.sfx, "pw-del-"+e.sfx
	q := pgx.Identifier{role}.Sanitize()
	e.t.Cleanup(func() { // before the app's database goes: its grants are revoked there first
		_, _ = e.appDB.Exec(ctx, `DROP OWNED BY `+q)
		_, _ = e.appDB.Exec(ctx, `DROP ROLE IF EXISTS `+q)
	})
	for _, s := range []string{
		`CREATE ROLE ` + q + ` LOGIN PASSWORD '` + pw + `' NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT`,
		`GRANT CONNECT ON DATABASE ` + pgx.Identifier{e.dbName}.Sanitize() + ` TO ` + q,
		`GRANT USAGE ON SCHEMA public TO ` + q,
		`GRANT SELECT (id, org_id), DELETE ON notebook TO ` + q,
		`GRANT SELECT (id, notebook_id), DELETE ON note TO ` + q,
	} {
		if _, err := e.appDB.Exec(ctx, s); err != nil {
			e.t.Fatalf("%s: %v", s, err)
		}
	}
	if _, err := e.st.PutDataLogin(ctx, operator, e.keys, e.app.Slug, "main", store.DataLoginDelete, e.owner,
		store.NewDataLogin{Host: e.host, Port: e.port, Database: e.dbName, Username: role, Password: pw,
			SSLMode: "disable"}); err != nil {
		e.t.Fatal(err)
	}
	tester := &placement.DataLogins{Store: e.st, Keys: e.keys, Timeout: 20 * time.Second}
	l, res, err := tester.Test(ctx, operator, e.app.Slug, "main", store.DataLoginDelete)
	if err != nil || l.Status != "ok" {
		e.t.Fatalf("the delete login's test: %v %+v", err, res)
	}
	return l
}

// matura makes the app's map say that Matura deletes, in batches of 100 rows.
func (e *dataEnv) matura() {
	e.t.Helper()
	e.changeMap(func(m *datamap.Map) { m.Delete.By, m.Delete.Batch = datamap.ByMatura, 100 })
}

// orgRows is a checksum of an organisation's notebooks and notes, and how many there are.
func orgRows(t *testing.T, c *pgx.Conn, tid uuid.UUID) (string, int) {
	t.Helper()
	var sum string
	var n int
	if err := c.QueryRow(ctx, `SELECT coalesce(md5(string_agg(r, ',' ORDER BY r)), ''), count(*) FROM (
			SELECT nb::text AS r FROM notebook nb WHERE nb.org_id = $1
			UNION ALL SELECT n::text FROM note n JOIN notebook nb ON nb.id = n.notebook_id WHERE nb.org_id = $1) x`,
		tid).Scan(&sum, &n); err != nil {
		t.Fatal(err)
	}
	return sum, n
}

// heldByMatura says that the binding is retiring and held by Matura's deletion, with a line that contains want.
func (e *dataEnv) heldByMatura(tid uuid.UUID, want string) {
	e.t.Helper()
	b := e.binding(tid)
	if b.State != "retiring" || b.Error == nil || !strings.HasPrefix(*b.Error, "data held (check): ") ||
		!strings.Contains(*b.Error, want) || b.WaitingFor != store.WaitOperator {
		e.t.Fatalf("want held with %q: %+v", want, b)
	}
}

// Matura deletes an app-managed organisation's rows with the registered delete login, only once the organisation is
// deleting, the binding retiring, a delete login registered and tested, and the map approved as it is; the app's
// :deleted changes nothing; the binding is deleted only after a zero count, and another organisation's rows are
// untouched.
func TestMaturaDeletesAnAppsRows(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	a, b, c := e.tenant("orga"), e.tenant("orgb"), e.tenant("orgc")
	e.rows(a, 3)
	e.rows(b, 4)
	e.rows(c, 2)
	sumB, nB := orgRows(t, e.appDB, b)
	sumC, _ := orgRows(t, e.appDB, c)
	e.deleteLogin()
	e.approve()

	// never in the grace period, never for an active organisation: not even with a binding that is retiring by a fault
	if _, err := e.st.ChangeTenantStatus(ctx, operator, c, store.TenantAction{Do: "delete", Grace: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.su.Exec(ctx, `UPDATE binding SET state = 'retiring', next_attempt_at = now()
		WHERE tenant_id = ANY ($1)`, []uuid.UUID{b, c}); err != nil {
		t.Fatal(err)
	}
	for e.round() > 0 {
	}
	if n := len(e.runs(b, "delete")) + len(e.runs(c, "delete")); n != 0 {
		t.Fatalf("%d deletion turns for an active organisation or one in its grace period", n)
	}
	if _, err := e.su.Exec(ctx, `UPDATE binding SET state = 'ready' WHERE tenant_id = ANY ($1)`,
		[]uuid.UUID{b, c}); err != nil {
		t.Fatal(err)
	}

	// the app says it deleted: recorded, and nothing changes; then the map is changed after its approval: refused
	e.deleting(a)
	if got := e.claim(a); got.State != "retiring" || got.WaitingFor != store.WaitMatura {
		t.Fatalf("after the app's word: %+v", got)
	}
	var claimed bool
	if err := e.su.QueryRow(ctx, `SELECT data_deleted_at IS NOT NULL FROM binding WHERE tenant_id = $1`, a).
		Scan(&claimed); err != nil || claimed || len(e.runs(a, "claim")) != 1 {
		t.Fatalf("the app's word: claimed %v (%v), %d claim runs", claimed, err, len(e.runs(a, "claim")))
	}
	if _, err := e.su.Exec(ctx, `UPDATE app_data_map_approval SET map_hash = 'sha256:' || repeat('0', 64)
		WHERE app_id = $1`, e.app.ID); err != nil {
		t.Fatal(err)
	}
	e.round()
	e.heldByMatura(a, "changed since an operator approved it")
	if _, n := orgRows(t, e.appDB, a); n != 6 {
		t.Fatalf("rows deleted against a changed map: %d left", n)
	}
	if e.events(a, "matura.binding.data_held") != 1 || e.audits(a, "binding.data_held") != 1 {
		t.Fatal("the hold was not told once")
	}
	// no approval at all
	if _, err := e.su.Exec(ctx, `DELETE FROM app_data_map_approval WHERE app_id = $1`, e.app.ID); err != nil {
		t.Fatal(err)
	}
	if e.round() != 0 {
		t.Fatal("a turn before its back-off ended")
	}
	e.due()
	e.round()
	e.heldByMatura(a, "awaits an operator's approval")
	if _, n := orgRows(t, e.appDB, a); n != 6 {
		t.Fatalf("rows deleted against a map nobody approved: %d left", n)
	}
	if e.events(a, "matura.binding.data_held") != 1 {
		t.Fatal("a repeated hold told the app again")
	}

	// approved: deleted, and the binding finished
	e.approve()
	e.due()
	e.round()
	done := e.binding(a)
	if done.State != "deleted" || done.Error != nil {
		t.Fatalf("not deleted: %+v", done)
	}
	if _, n := orgRows(t, e.appDB, a); n != 0 {
		t.Fatalf("%d rows of the organisation left", n)
	}
	if s, n := orgRows(t, e.appDB, b); s != sumB || n != nB {
		t.Fatalf("another organisation's rows changed: %d, were %d", n, nB)
	}
	if s, _ := orgRows(t, e.appDB, c); s != sumC {
		t.Fatal("the rows of an organisation in its grace period changed")
	}
	turns := e.runs(a, "delete")
	final := turns[0]
	if !final.Final || final.Result == nil || *final.Result != "deleted" || final.Runner != "matura" || final.Deleted != 6 {
		t.Fatalf("the final turn: %+v", final)
	}
	rep := e.report(final)
	if rep.Totals.Remaining != 0 || rep.Runner.Login != datamap.LoginDelete || rep.Runner.LoginID == "" ||
		strings.Contains(string(mustJSON(t, rep)), "secret") {
		t.Fatalf("report: %+v", rep)
	}
	var data []byte
	if err := e.su.QueryRow(ctx, `SELECT data FROM audit_event WHERE tenant_id = $1 AND action = 'binding.data_deleted'`, a).
		Scan(&data); err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	_ = json.Unmarshal(data, &d)
	if d["runner"] != "matura" || d["deleted"] != float64(6) || d["map_hash"] != rep.Map.Hash || d["map_version"] != float64(1) {
		t.Fatalf("audit entry: %s", data)
	}
	if e.events(a, "matura.binding.deleted") != 1 {
		t.Fatal("the app was not told the binding is deleted")
	}
	if e.round() != 0 {
		t.Fatal("work after the deletion")
	}
}

// A deletion longer than one turn takes turns with the loop's other work and goes on after a restart in the middle; the
// login is subject to row-level security, and the last turn, which finds the organisation's rows gone, is proven by the
// counts of the earlier turns (no live organisation holds a row to look at).
func TestMaturaDeletionTakesTurnsAndResumes(t *testing.T) {
	e := newDataEnv(t, true, "rls")
	e.matura()
	a, b := e.tenant("orga"), e.tenant("orgb")
	e.rows(a, 600)
	e.rows(b, 5)
	sumB, nB := orgRows(t, e.appDB, b)
	// b waits in its grace period: no live organisation holds a row, so only this deletion's own counts prove anything
	if _, err := e.st.ChangeTenantStatus(ctx, operator, b, store.TenantAction{Do: "delete", Grace: time.Hour}); err != nil {
		t.Fatal(err)
	}
	e.deleteLogin()
	e.approve()
	e.deleting(a)
	e.prov.DeleteBudget = 60 * time.Millisecond

	// one turn a round, and the round ends; the next round goes on
	for i := 1; i <= 2; i++ {
		e.round()
		runs := e.runs(a, "delete")
		if len(runs) != i || runs[0].Result == nil || *runs[0].Result != "running" || runs[0].Deleted == 0 ||
			runs[0].Deleted > 200 {
			t.Fatalf("turn %d: %+v", i, runs)
		}
		if bd := e.binding(a); bd.State != "retiring" || bd.Error != nil || bd.WaitingFor != store.WaitMatura {
			t.Fatalf("after turn %d: %+v", i, bd)
		}
	}

	// the leader dies in the middle of a turn: its run never reports; a new process closes it and goes on
	if _, err := e.su.Exec(ctx, `INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, runner,
			actor, started_at, heartbeat_at, attempts)
		SELECT gen_random_uuid(), tenant_id, app_id, service, id, 'delete', 'running', 'matura', '{}',
			now() - interval '1 hour', now() - interval '1 hour', 1 FROM binding WHERE tenant_id = $1`, a); err != nil {
		t.Fatal(err)
	}
	e.prov = &placement.Provisioner{Store: e.st, Keys: e.keys, DataTimeout: 10 * time.Second, IsolationEvery: -1,
		DeleteBudget: 60 * time.Millisecond}
	e.round()
	runs := e.runs(a, "delete")
	if len(runs) != 4 || *runs[0].Result != "running" || runs[0].Deleted == 0 || runs[1].State != "failed" {
		t.Fatalf("after the restart: %+v", runs)
	}
	if rep := e.report(runs[1]); rep.Error == nil || rep.Error.Code != "interrupted" {
		t.Fatalf("the turn that never reported: %+v", rep)
	}

	// what is left goes another way (as if a turn emptied the tables just before its budget ended): the next turn
	// counts nothing, and only the earlier turns' counts show that the login sees the notebooks' rows
	_, left := orgRows(t, e.appDB, a)
	e.wipe(a)
	e.round()
	if bd := e.binding(a); bd.State != "deleted" {
		t.Fatalf("not deleted: %+v", bd)
	}
	runs = e.runs(a, "delete")
	var deleted int64
	for _, r := range runs {
		deleted += r.Deleted
	}
	if deleted+int64(left) != 1200 || *runs[0].Result != "deleted" || !runs[0].Final {
		t.Fatalf("the turns deleted %d and %d went another way, of 1200: %+v", deleted, left, runs[0])
	}
	last := e.report(runs[0])
	notebook := last.Tables[len(last.Tables)-1]
	if !last.Runner.Proven || notebook.Table != "public.notebook" || notebook.Counted != 0 ||
		notebook.Proof != datamap.ProofBefore {
		t.Fatalf("the last turn's proof: %+v", last)
	}
	if s, n := orgRows(t, e.appDB, b); s != sumB || n != nB {
		t.Fatalf("another organisation's rows changed: %d, were %d", n, nB)
	}
}

// What a turn is given decides whether it deletes, before it connects: an organisation that is not deleting, a binding
// that is not retiring, a map nobody approved and a map other than the approved one are refused, and nothing changes.
func TestDeleteTurnRefusals(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	a := e.tenant("orga")
	e.rows(a, 2)
	e.deleteLogin()
	acc, app, m, err := e.st.OpenDataLogin(ctx, operator, e.keys, e.app.Slug, "main", store.DataLoginDelete)
	if err != nil {
		t.Fatal(err)
	}
	other := m
	other.Tables = other.Tables[:1]
	ok := store.DeleteJob{RunID: uuid.New(), TenantID: a, AppID: app.ID, AppSlug: app.Slug, Service: "main",
		Manager: "app", TenantStatus: "deleting", BindingState: "retiring", Map: m, ApprovedHash: m.Hash(),
		Login: acc, LoginID: acc.ID.String()}
	for name, c := range map[string]struct {
		change func(*store.DeleteJob)
		code   string
	}{
		"active organisation":  {func(j *store.DeleteJob) { j.TenantStatus = "active" }, "confirmation"},
		"grace period":         {func(j *store.DeleteJob) { j.TenantStatus = "pending_deletion" }, "confirmation"},
		"binding not retiring": {func(j *store.DeleteJob) { j.BindingState = "ready" }, "confirmation"},
		"not approved":         {func(j *store.DeleteJob) { j.ApprovedHash = "" }, "unapproved"},
		"another map approved": {func(j *store.DeleteJob) { j.ApprovedHash = other.Hash() }, "map-changed"},
		"the map changed":      {func(j *store.DeleteJob) { j.Map = other }, "map-changed"},
	} {
		j := ok
		c.change(&j)
		rep, detail := placement.RunDeleteJob(ctx, j, time.Minute, nil)
		if rep.Result != datamap.ResultFailed || rep.Error == nil || rep.Error.Code != c.code || detail != "" {
			t.Errorf("%s: %s %+v %q, want failed with %s", name, rep.Result, rep.Error, detail, c.code)
		}
		if _, n := orgRows(t, e.appDB, a); n != 4 {
			t.Fatalf("%s: rows deleted", name)
		}
	}
}

// Shared storage Matura manages: the owner login it already holds deletes the organisation's rows from the app's shared
// database; the binding is dropped only after that, never on the app's word alone; a long deletion takes turns with a
// suspension; the shared database, its roles and the other organisation's rows stay.
func TestMaturaDeletesSharedRows(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	m := e.app.Manifest
	m.Data = &datamap.Data{Version: 1, Services: map[string]*datamap.Map{"main": {
		Delete: datamap.Delete{By: datamap.ByMatura, Batch: 100},
		Tables: []datamap.Table{{Name: "notebook", Column: "org_id"}, {Name: "note", Column: "notebook_id",
			Parent: "notebook"}},
		Shared: []datamap.Shared{{Name: "settings", Reason: "the app's own settings"}},
	}}}
	app, _, err := e.st.ApplyApp(ctx, operator, m)
	if err != nil {
		t.Fatal(err)
	}
	e.app = app
	a, b, s := e.tenant("sha-"+e.sfx, ""), e.tenant("shb-"+e.sfx, ""), e.tenant("sch-"+e.sfx, "schema")
	e.round(3)
	owner := e.connect(e.credentials(a, true))
	if _, err := owner.Exec(ctx, notesDDL); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tid uuid.UUID
		n   int
	}{{a, 250}, {b, 3}} {
		if _, err := owner.Exec(ctx, `WITH nb AS (INSERT INTO notebook SELECT gen_random_uuid(), $1, 'secret'
				FROM generate_series(1, $2) RETURNING id)
			INSERT INTO note SELECT gen_random_uuid(), id, 'secret' FROM nb`, tc.tid, tc.n); err != nil {
			t.Fatal(err)
		}
	}
	sumB, nB := orgRows(t, owner, b)
	sc := e.credentials(s, false)

	// the app says it deleted, before anything is approved: nothing is dropped and nothing deleted
	if _, err := e.st.ChangeTenantStatus(ctx, operator, a, store.TenantAction{Do: "delete"}); err != nil {
		t.Fatal(err)
	}
	if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if _, err := e.st.PlacementDataDeleted(ctx, e.app, a); err != nil {
		t.Fatal(err)
	}
	if _, err := e.prov.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if p := e.placement(a); p.State != "retiring" || p.Error == nil || !strings.Contains(*p.Error, "awaits an operator's approval") {
		t.Fatalf("before the approval: %+v", p)
	}
	if _, n := orgRows(t, owner, a); n != 500 {
		t.Fatalf("rows deleted before the approval: %d left", n)
	}

	// approved: a long deletion; a suspension does not wait for it
	if _, err := e.st.ApproveDataMap(ctx, operator, e.app.Slug, "main", e.app.Manifest.Data.Services["main"].Hash(),
		e.owner); err != nil {
		t.Fatal(err)
	}
	e.prov.DeleteBudget = 60 * time.Millisecond
	e.act(s, "suspend")
	e.due()
	if _, err := e.prov.Round(ctx); err != nil {
		t.Fatal(err)
	}
	e.refused(sc)
	if p := e.placement(a); p.State != "retiring" {
		t.Fatalf("a long deletion finished in one turn: %+v", p)
	}
	for i := 0; e.placement(a).State != "deleted"; i++ {
		if i == 60 {
			t.Fatalf("not deleted after 60 rounds: %+v", e.placement(a))
		}
		if _, err := e.prov.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, n := orgRows(t, owner, a); n != 0 {
		t.Fatalf("%d rows of the organisation left", n)
	}
	if sum, n := orgRows(t, owner, b); sum != sumB || n != nB {
		t.Fatalf("another organisation's rows changed: %d, were %d", n, nB)
	}
	e.connect(e.credentials(b, false)) // the shared roles and database stay
	var final, deleted int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FILTER (WHERE final AND result = 'deleted'), coalesce(sum(deleted), 0)
		FROM data_run WHERE tenant_id = $1 AND kind = 'delete' AND runner = 'matura'
			AND report #>> '{runner,login}' = 'owner'`, a).Scan(&final, &deleted); err != nil || final != 1 || deleted != 500 {
		t.Fatalf("turns: %d final, %d deleted (%v)", final, deleted, err)
	}
	var audits int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id = $1
		AND action = 'binding.data_deleted' AND data->>'runner' = 'matura'`, a).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit entries: %d %v", audits, err)
	}
}
