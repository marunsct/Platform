// SPDX-License-Identifier: Apache-2.0

package maturapg_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

// The cross-tenant suite (spec DP-7, plan 24 A5): the same code against shared, schema and database tenants on a real
// PostgreSQL. No cached connection or credential may serve another tenant.

// fakeTenant is one tenant of fakeMatura.
type fakeTenant struct {
	id, mode, state, manager      string
	database, user, owner, schema string
	suspended                     bool
	limit                         int // the connection limit its credentials say
}

// fakeMatura is maturad's placement API over a real Postgres: storage and roles are created the way the provisioner
// creates them (internal/placement/provisioner.go).
type fakeMatura struct {
	t      *testing.T
	admin  *url.URL
	app    string
	client *matura.Client

	mu        sync.Mutex
	tenants   map[string]*fakeTenant
	order     []string
	passwords map[string]string
	databases []string
	calls     map[string]int
	down      bool
	otherAs   string // answer every placement call with this tenant's placement
	before    func(tenant string)
}

var roleSeq atomic.Int64

func newFakeMatura(t *testing.T) *fakeMatura {
	t.Helper()
	raw := os.Getenv("MATURA_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set; run: eval \"$(scripts/test-postgres.sh)\" in the repository root")
	}
	admin, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeMatura{t: t, admin: admin, app: fmt.Sprintf("gt%x%d", rand.Uint32(), roleSeq.Add(1)),
		tenants: map[string]*fakeTenant{}, passwords: map[string]string{}, calls: map[string]int{}}
	srv := httptest.NewServer(f)
	f.client = matura.NewClient(srv.URL, f.app, "secret")
	t.Cleanup(func() {
		srv.Close()
		for _, db := range f.databases {
			f.run("", "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		}
		for role := range f.passwords {
			f.run("", "DROP ROLE IF EXISTS "+role)
		}
	})
	return f
}

func (f *fakeMatura) dsn(database, user, password string) string {
	u := *f.admin
	if database != "" {
		u.Path = "/" + database
	}
	if user != "" {
		u.User = url.UserPassword(user, password)
	}
	return u.String()
}

func (f *fakeMatura) run(database string, statements ...string) {
	f.t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, f.dsn(database, "", ""))
	if err != nil {
		f.t.Fatal(err)
	}
	defer c.Close(ctx)
	for _, s := range statements {
		if _, err := c.Exec(ctx, s); err != nil {
			f.t.Fatalf("%s: %v", s, err)
		}
	}
}

func (f *fakeMatura) role(name string) {
	if _, ok := f.passwords[name]; ok {
		return
	}
	f.passwords[name] = fmt.Sprintf("p%x@:/?#'", rand.Uint64()) // characters a URL or a quote would trip over
	f.run("", "CREATE ROLE "+name+" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT PASSWORD '"+
		strings.ReplaceAll(f.passwords[name], "'", "''")+"'")
}

func (f *fakeMatura) database(name, owner string) bool {
	if slices.Contains(f.databases, name) {
		return false
	}
	if owner != "" {
		f.run("", "GRANT "+owner+" TO CURRENT_USER", "CREATE DATABASE "+name+" OWNER "+owner)
	} else {
		f.run("", "CREATE DATABASE "+name)
	}
	f.databases = append(f.databases, name)
	f.run("", "REVOKE ALL ON DATABASE "+name+" FROM PUBLIC")
	return true
}

func newUUID() string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", rand.Uint32(), rand.Uint32()&0xffff, rand.Uint32()&0xfff,
		rand.Uint32()&0xfff, rand.Uint64()&0xffffffffffff)
}

// tenant creates a tenant's storage with a table note holding one row "of <tenant>", and marks it ready.
func (f *fakeMatura) tenant(mode string) *fakeTenant {
	f.t.Helper()
	tid := newUUID()
	short := tid[24:]
	t := &fakeTenant{id: tid, mode: mode, state: "ready", manager: "platform"}
	fresh := false
	switch mode {
	case "shared":
		t.database, t.owner, t.user = f.app+"_shared", f.app+"_owner", f.app+"_app"
		f.role(t.owner)
		f.role(t.user)
		if fresh = f.database(t.database, t.owner); fresh {
			f.run("", "GRANT CONNECT ON DATABASE "+t.database+" TO "+t.user)
			f.run(t.database, "GRANT USAGE ON SCHEMA public TO "+t.user,
				"ALTER DEFAULT PRIVILEGES FOR ROLE "+t.owner+" IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO "+t.user,
				"ALTER DEFAULT PRIVILEGES FOR ROLE "+t.owner+" IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO "+t.user,
				"ALTER SCHEMA public OWNER TO "+t.owner)
		}
	case "schema":
		t.database, t.user, t.schema = f.app+"_bridge", f.app+"_t_"+short, "t_"+short
		t.owner = t.user
		f.role(t.user)
		f.database(t.database, "")
		f.run("", "GRANT CONNECT ON DATABASE "+t.database+" TO "+t.user, "GRANT "+t.user+" TO CURRENT_USER")
		f.run(t.database, "REVOKE ALL ON SCHEMA public FROM PUBLIC",
			"CREATE SCHEMA IF NOT EXISTS "+t.schema+" AUTHORIZATION "+t.user,
			"ALTER ROLE "+t.user+" IN DATABASE "+t.database+" SET search_path = "+t.schema)
		fresh = true
	default:
		t.database = f.app + "_t_" + short
		t.user, t.owner = t.database, t.database
		f.role(t.user)
		f.database(t.database, t.user)
		fresh = true
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, f.dsn(t.database, t.owner, f.passwords[t.owner]))
	if err != nil {
		f.t.Fatal(err)
	}
	defer c.Close(ctx)
	err = pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if fresh {
			if _, err := tx.Exec(ctx, `CREATE TABLE note (id serial PRIMARY KEY, tenant_id uuid NOT NULL, body text NOT NULL);
				ALTER TABLE note ENABLE ROW LEVEL SECURITY; ALTER TABLE note FORCE ROW LEVEL SECURITY;
				CREATE POLICY tenant_isolation ON note
				USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid)`); err != nil {
				return err
			}
		}
		if err := maturapg.SetTenant(ctx, tx, tid); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO note (tenant_id, body) VALUES ($1, $2)`, tid, "of "+tid)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tenants[tid] = t
	f.order = append(f.order, tid)
	return t
}

func (f *fakeMatura) set(t *fakeTenant, change func(*fakeTenant)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(t)
}

func (f *fakeMatura) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeMatura) asked(what, tid string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[what+" "+tid]
}

func (f *fakeMatura) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/") // "", v1, apps, <app>, placements, <tid>[, credentials]
	tid := parts[5]
	what := "placement"
	if len(parts) > 6 {
		what = "credentials"
	}
	f.mu.Lock()
	f.calls[what+" "+tid]++
	before, down := f.before, f.down
	f.mu.Unlock()
	if before != nil && what == "credentials" {
		before(tid)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	problem := func(status int, typ string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "urn:matura:problem:" + typ, "status": status, "detail": typ})
	}
	t := f.tenants[tid]
	switch {
	case down:
		problem(http.StatusServiceUnavailable, "unavailable")
	case t == nil:
		problem(http.StatusNotFound, "not-found")
	case what == "placement":
		if f.otherAs != "" {
			t = f.tenants[f.otherAs]
		}
		_ = json.NewEncoder(w).Encode(matura.Placement{TenantID: t.id, Mode: t.mode, Manager: t.manager, State: t.state,
			DBServerID: "server-1", DatabaseName: t.database, SchemaName: t.schema})
	case t.suspended:
		problem(http.StatusConflict, "tenant-suspended")
	case t.state != "ready" && t.state != "provisioned":
		problem(http.StatusConflict, "conflict")
	default:
		var in struct {
			Purpose string `json:"purpose"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		user := t.user
		if in.Purpose == matura.PurposeMigrate {
			user = t.owner
		}
		port, _ := strconv.Atoi(f.admin.Port())
		if port == 0 {
			port = 5432
		}
		_ = json.NewEncoder(w).Encode(matura.Credentials{Host: f.admin.Hostname(), Port: port, SSLMode: "disable",
			Database: t.database, User: user, Password: f.passwords[user], SearchPath: t.schema, Mode: t.mode,
			ExpiresAt: time.Now().Add(time.Hour), ConnectionLimit: t.limit})
	}
}

// suite is the fake with two tenants of each mode.
func suite(t *testing.T) (*fakeMatura, map[string][2]*fakeTenant, []*fakeTenant) {
	f := newFakeMatura(t)
	by := map[string][2]*fakeTenant{}
	var all []*fakeTenant
	for _, m := range []string{"shared", "schema", "database"} {
		pair := [2]*fakeTenant{f.tenant(m), f.tenant(m)}
		by[m] = pair
		all = append(all, pair[0], pair[1])
	}
	return f, by, all
}

func (f *fakeMatura) pool(opts *maturapg.TenantPoolOptions) *maturapg.TenantPool {
	p := maturapg.NewTenantPool(f.client, f.app, opts)
	f.t.Cleanup(p.Close)
	return p
}

var bg = context.Background()

func readNotes(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT body FROM note ORDER BY id`) // no tenant in it: the transaction alone decides
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// checkTenant runs a transaction for the tenant and checks that it is the tenant's in every respect.
func checkTenant(ctx context.Context, p *maturapg.TenantPool, app string, t *fakeTenant) error {
	return p.WithTenant(ctx, t.id, func(tx pgx.Tx) error {
		var tenant, database, user, schema, application string
		if err := tx.QueryRow(ctx, `SELECT current_setting('matura.tenant_id'), current_database(), current_user,
			current_schema(), current_setting('application_name')`).Scan(&tenant, &database, &user, &schema, &application); err != nil {
			return err
		}
		want := t.schema
		if want == "" {
			want = "public"
		}
		wantApp := app + ":" + t.id
		if len(wantApp) > 63 {
			wantApp = wantApp[:63]
		}
		if tenant != t.id || database != t.database || user != t.user || schema != want || application != wantApp {
			return fmt.Errorf("CROSSED: asked for %s, got tenant %s in %s as %s, schema %s, application %s", t.id,
				tenant, database, user, schema, application)
		}
		notes, err := readNotes(ctx, tx)
		if err != nil {
			return err
		}
		if !slices.Equal(notes, []string{"of " + t.id}) {
			return fmt.Errorf("CROSSED: tenant %s sees %v", t.id, notes)
		}
		return nil
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestTenantPoolCrossTenant(t *testing.T) {
	f, by, all := suite(t)
	p := f.pool(&maturapg.TenantPoolOptions{MaxConns: 1, SharedMaxConns: 1})
	for range 3 {
		for _, tn := range all {
			must(t, checkTenant(bg, p, f.app, tn))
		}
	}
	for _, tn := range all {
		if n := f.asked("credentials", tn.id); n != 1 {
			t.Errorf("credentials asked %d times", n)
		}
	}
	if n := p.Pools(); n != 5 {
		t.Errorf("%d pools, want one for the shared tenants and one for each other", n)
	}
	for mode, pair := range by {
		a, b := pair[0], pair[1]
		must(t, p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
			var n int
			err := tx.QueryRow(bg, `SELECT count(*) FROM note WHERE tenant_id = $1`, b.id).Scan(&n)
			if n != 0 {
				t.Errorf("%s: A read B's rows", mode)
			}
			return err
		}))
		err := p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
			_, err := tx.Exec(bg, `INSERT INTO note (tenant_id, body) VALUES ($1, 'from a')`, b.id)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("%s: A wrote a row for B: %v", mode, err)
		}
		must(t, checkTenant(bg, p, f.app, b))
	}
	a, b := by["schema"][0], by["schema"][1]
	err := p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
		_, err := tx.Exec(bg, `SELECT * FROM `+b.schema+`.note`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("A read B's schema: %v", err)
	}
}

func TestTenantPoolPrincipal(t *testing.T) {
	f := newFakeMatura(t)
	a, b := f.tenant("shared"), f.tenant("shared")
	p := f.pool(nil)
	ctx := matura.WithPrincipal(bg, &matura.Principal{TenantID: a.id, UserID: "u1", WorkspaceID: "w1"})
	settings := func(tx pgx.Tx) (s string) {
		must(t, tx.QueryRow(ctx, `SELECT current_setting('matura.tenant_id') || ' ' ||
			current_setting('matura.user_id') || ' ' || current_setting('matura.workspace_id')`).Scan(&s))
		return
	}
	must(t, p.WithPrincipalTenant(ctx, func(tx pgx.Tx) error {
		if got := settings(tx); got != a.id+" u1 w1" {
			t.Errorf("settings %q", got)
		}
		return nil
	}))
	// another tenant than the principal's: none of the principal's ids
	must(t, p.WithTenant(ctx, b.id, func(tx pgx.Tx) error {
		if got := settings(tx); got != b.id+"  " {
			t.Errorf("settings %q", got)
		}
		return nil
	}))
	for _, id := range []string{"", "x", a.id + ":ready", "../" + a.id[3:]} {
		if err := p.WithTenant(bg, id, nil); !errors.Is(err, matura.ErrNoTenant) {
			t.Errorf("tenant %q: %v", id, err)
		}
	}
	if err := p.WithPrincipalTenant(bg, nil); !errors.Is(err, matura.ErrNoTenant) {
		t.Errorf("no principal: %v", err)
	}
	// the id's spelling does not matter, and keys one entry
	must(t, p.WithTenant(bg, strings.ToUpper(a.id), func(pgx.Tx) error { return nil }))
	if n := f.asked("credentials", a.id); n != 1 {
		t.Errorf("credentials asked %d times", n)
	}
}

func TestTenantPoolLeavesNothingBehind(t *testing.T) {
	f := newFakeMatura(t)
	a, b := f.tenant("shared"), f.tenant("shared")
	// the provisioner gives the shared runtime role no temporary tables; an app that grants them must be safe too
	f.run("", "GRANT TEMPORARY ON DATABASE "+a.database+" TO "+a.user)
	p := f.pool(&maturapg.TenantPoolOptions{SharedMaxConns: 1})
	var pid, after uint32
	must(t, p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
		pid = tx.Conn().PgConn().PID()
		for _, s := range []string{
			`CREATE TEMPORARY TABLE scratch AS SELECT body FROM note`,
			`DECLARE held CURSOR WITH HOLD FOR SELECT body FROM note`,
			`SELECT set_config('matura.tenant_id', '` + a.id + `', false)`,
			`SELECT set_config('app.cache', 'secret of a', false)`,
			`SET statement_timeout = '1234ms'`, `LISTEN tenant_a`, `SELECT pg_advisory_lock(4711)`,
		} {
			if _, err := tx.Exec(bg, s); err != nil {
				return err
			}
		}
		return nil
	}))
	must(t, p.WithTenant(bg, b.id, func(tx pgx.Tx) error {
		after = tx.Conn().PgConn().PID()
		var scratch *string
		var cursors, listening, locks int
		var cache, timeout string
		if err := tx.QueryRow(bg, `SELECT to_regclass('pg_temp.scratch')::text,
			(SELECT count(*) FROM pg_cursors WHERE name = 'held'), coalesce(current_setting('app.cache', true), ''),
			current_setting('statement_timeout'), (SELECT count(*) FROM pg_listening_channels()),
			(SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid())`).
			Scan(&scratch, &cursors, &cache, &timeout, &listening, &locks); err != nil {
			return err
		}
		if scratch != nil || cursors != 0 || cache != "" || timeout != "0" || listening != 0 || locks != 0 {
			t.Errorf("left on the connection: table %v, cursors %d, setting %q, timeout %s, listens %d, locks %d",
				scratch, cursors, cache, timeout, listening, locks)
		}
		return nil
	}))
	if pid != after {
		t.Errorf("connections %d and %d: the clean one should have been reused", pid, after)
	}
	must(t, checkTenant(bg, p, f.app, b))
	// a session-level setting made by ending the transaction by hand does not survive either
	_ = p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
		_, err := tx.Conn().PgConn().Exec(bg, `COMMIT; SET matura.tenant_id = '`+a.id+`'`).ReadAll()
		return err
	})
	must(t, checkTenant(bg, p, f.app, b))
}

func TestTenantPoolAfterErrors(t *testing.T) {
	f, by, _ := suite(t)
	p := f.pool(&maturapg.TenantPoolOptions{MaxConns: 1, SharedMaxConns: 1})
	boom := errors.New("handler failed")
	for mode, pair := range by {
		a, b := pair[0], pair[1]
		write := func(tx pgx.Tx) {
			_, err := tx.Exec(bg, `INSERT INTO note (tenant_id, body) VALUES ($1, 'never')`, a.id)
			must(t, err)
		}
		steps := map[string]func(pgx.Tx) error{
			"sql error": func(tx pgx.Tx) error { _, err := tx.Exec(bg, `SELECT 1/0`); return err },
			"error":     func(tx pgx.Tx) error { write(tx); return boom },
			"swallowed": func(tx pgx.Tx) error { write(tx); _, _ = tx.Exec(bg, `SELECT 1/0`); return nil },
			"rows left open": func(tx pgx.Tx) error {
				write(tx)
				_, err := tx.Query(bg, `SELECT generate_series(1, 100000)`)
				return err
			},
			"connection killed": func(tx pgx.Tx) error {
				_, err := tx.Exec(bg, `SELECT pg_terminate_backend(pg_backend_pid())`)
				return err
			},
			"panic": func(tx pgx.Tx) error { write(tx); panic("handler panicked") },
		}
		for name, fn := range steps {
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("%v", r)
					}
				}()
				return p.WithTenant(bg, a.id, fn)
			}()
			if err == nil {
				t.Errorf("%s %s: no error", mode, name)
			}
			ctx, cancel := context.WithTimeout(bg, 10*time.Second)
			if err := checkTenant(ctx, p, f.app, b); err != nil {
				t.Errorf("%s: B after %s: %v", mode, name, err)
			}
			if err := checkTenant(ctx, p, f.app, a); err != nil { // nothing of the failed transaction was committed
				t.Errorf("%s: A after %s: %v", mode, name, err)
			}
			cancel()
		}
	}
}

func TestTenantPoolCancellation(t *testing.T) {
	f, by, _ := suite(t)
	p := f.pool(&maturapg.TenantPoolOptions{MaxConns: 1, SharedMaxConns: 1})
	for mode, pair := range by {
		a, b := pair[0], pair[1]
		for _, during := range []string{"query", "between queries"} {
			ctx, cancel := context.WithCancel(bg)
			var pid, after uint32
			err := p.WithTenant(ctx, a.id, func(tx pgx.Tx) error {
				pid = tx.Conn().PgConn().PID()
				if _, err := tx.Exec(ctx, `INSERT INTO note (tenant_id, body) VALUES ($1, 'never')`, a.id); err != nil {
					return err
				}
				if during == "between queries" {
					cancel()
					return nil // the commit must fail
				}
				time.AfterFunc(50*time.Millisecond, cancel)
				_, err := tx.Exec(ctx, `SELECT pg_sleep(30)`)
				return err
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s cancelled %s: %v", mode, during, err)
			}
			must(t, checkTenant(bg, p, f.app, b))
			must(t, checkTenant(bg, p, f.app, a))
			must(t, p.WithTenant(bg, a.id, func(tx pgx.Tx) error { after = tx.Conn().PgConn().PID(); return nil }))
			if pid == after {
				t.Errorf("%s: the cancelled connection was used again", mode)
			}
		}
		for i := range 60 {
			if i%5 == 0 {
				p.Invalidate(a.id)
			}
			ctx, cancel := context.WithTimeout(bg, time.Duration(rand.IntN(15000))*time.Microsecond)
			err := checkTenant(ctx, p, f.app, pair[i%2])
			cancel()
			if err != nil && strings.Contains(err.Error(), "CROSSED") {
				t.Fatal(err)
			}
			ctx, cancel = context.WithTimeout(bg, 10*time.Second)
			must(t, checkTenant(ctx, p, f.app, pair[(i+1)%2]))
			cancel()
		}
	}
}

func TestTenantPoolConcurrentUse(t *testing.T) {
	f, _, all := suite(t)
	// more tenants than pools allowed, few connections: eviction and waiting happen all the time
	p := f.pool(&maturapg.TenantPoolOptions{MaxPools: 2, MaxConns: 1, SharedMaxConns: 2, MaxAge: 20 * time.Millisecond})
	var wg sync.WaitGroup
	for w := range 12 {
		wg.Go(func() {
			for i := range 25 {
				tn := all[rand.IntN(len(all))]
				if (w+i)%11 == 0 {
					p.Invalidate(tn.id)
				}
				if err := checkTenant(bg, p, f.app, tn); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if n := p.Pools(); n > 2 {
		t.Errorf("%d pools kept, at most 2", n)
	}
}

func TestTenantPoolEvictionSparesPoolsInUse(t *testing.T) {
	f := newFakeMatura(t)
	a, b := f.tenant("database"), f.tenant("database")
	p := f.pool(&maturapg.TenantPoolOptions{MaxPools: 1, MaxConns: 2})
	must(t, p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
		must(t, checkTenant(bg, p, f.app, b))
		notes, err := readNotes(bg, tx)
		if !slices.Equal(notes, []string{"of " + a.id}) {
			t.Errorf("A sees %v", notes)
		}
		return err
	}))
	if p.Pools() != 1 {
		t.Errorf("%d pools", p.Pools())
	}
}

func TestTenantPoolHandleCannotOutliveItsTransaction(t *testing.T) {
	f := newFakeMatura(t)
	a := f.tenant("shared")
	p := f.pool(&maturapg.TenantPoolOptions{SharedMaxConns: 1})
	var kept, savepoint pgx.Tx
	must(t, p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
		kept = tx
		var err error
		savepoint, err = tx.Begin(bg)
		return err
	}))
	for _, tx := range []pgx.Tx{kept, savepoint} {
		var n int
		_, execErr := tx.Exec(bg, `SELECT 1`)
		_, queryErr := tx.Query(bg, `SELECT 1`)
		_, beginErr := tx.Begin(bg)
		for _, err := range []error{execErr, queryErr, beginErr, tx.QueryRow(bg, `SELECT 1`).Scan(&n),
			tx.SendBatch(bg, &pgx.Batch{}).Close(), tx.Commit(bg), tx.Rollback(bg)} {
			if !errors.Is(err, pgx.ErrTxClosed) {
				t.Errorf("a kept transaction answered %v", err)
			}
		}
		if tx.Conn() != nil {
			t.Error("a kept transaction gives out its connection")
		}
	}
}

// clock is a time the test moves.
type clock struct{ offset atomic.Int64 }

func (c *clock) Now() time.Time          { return time.Now().Add(time.Duration(c.offset.Load())) }
func (c *clock) advance(d time.Duration) { c.offset.Add(int64(d)) }

func TestTenantPoolRefusals(t *testing.T) {
	f, by, _ := suite(t)
	p := f.pool(&maturapg.TenantPoolOptions{MaxAge: 30 * time.Second})
	var now clock
	p.SetClock(now.Now)
	for mode, pair := range by {
		a, b := pair[0], pair[1]
		must(t, checkTenant(bg, p, f.app, a))
		must(t, checkTenant(bg, p, f.app, b))
		f.set(a, func(t *fakeTenant) { t.suspended = true })
		must(t, checkTenant(bg, p, f.app, a)) // no event yet, within max age
		data, err := json.Marshal(map[string]any{"id": a.id, "status": "suspended"})
		must(t, err)
		var event matura.Event
		must(t, json.Unmarshal([]byte(`{"id":"e1","type":"matura.tenant.suspended","data":{"object":"tenant","version":1,"tenant":`+
			string(data)+`}}`), &event))
		p.HandleEvent(&event)
		for range 2 {
			err := checkTenant(bg, p, f.app, a)
			var api *matura.APIError
			if !errors.Is(err, matura.ErrTenantSuspended) || !errors.As(err, &api) || api.Status != 409 {
				t.Fatalf("%s suspended: %v", mode, err)
			}
			w := httptest.NewRecorder()
			if !matura.WriteTenantError(w, err) || w.Code != 403 || !strings.Contains(w.Body.String(), "urn:matura:problem:tenant-suspended") {
				t.Errorf("answer: %d %s", w.Code, w.Body)
			}
		}
		must(t, checkTenant(bg, p, f.app, b))
		f.set(a, func(t *fakeTenant) { t.suspended = false })
		if err := checkTenant(bg, p, f.app, a); !errors.Is(err, matura.ErrTenantSuspended) {
			t.Fatalf("%s: the refusal was not remembered: %v", mode, err)
		}
		now.advance(6 * time.Second) // no event says that it is back
		must(t, checkTenant(bg, p, f.app, a))

		// without an event, within max age
		f.set(a, func(t *fakeTenant) { t.suspended = true })
		now.advance(31 * time.Second)
		if err := checkTenant(bg, p, f.app, a); !errors.Is(err, matura.ErrTenantSuspended) {
			t.Fatalf("%s after max age: %v", mode, err)
		}
		f.set(a, func(t *fakeTenant) { t.suspended = false })
	}

	a := by["database"][0]
	for _, state := range []string{"requested", "provisioned", "migrating", "failed", "retiring", "deleted"} {
		p.Invalidate(a.id)
		f.set(a, func(t *fakeTenant) { t.state = state })
		asked := f.asked("credentials", a.id)
		err := checkTenant(bg, p, f.app, a)
		var te *matura.TenantError
		if !errors.Is(err, matura.ErrTenantNotReady) || !errors.As(err, &te) || te.State != state {
			t.Fatalf("%s: %v", state, err)
		}
		if f.asked("credentials", a.id) != asked {
			t.Errorf("%s: credentials were asked for", state)
		}
		w := httptest.NewRecorder()
		if !matura.WriteTenantError(w, err) || w.Code != 503 || w.Header().Get("Retry-After") != "5" ||
			!strings.Contains(w.Body.String(), "urn:matura:problem:tenant-not-ready") {
			t.Errorf("answer: %d %v %s", w.Code, w.Header(), w.Body)
		}
	}
	f.set(a, func(t *fakeTenant) { t.state = "ready" })
	now.advance(6 * time.Second)
	must(t, checkTenant(bg, p, f.app, a))
	if err := p.WithTenant(bg, newUUID(), nil); !errors.Is(err, matura.ErrTenantNotReady) {
		t.Errorf("no placement: %v", err)
	}
	f.set(a, func(t *fakeTenant) { t.manager = "app" })
	p.Invalidate(a.id)
	if err := checkTenant(bg, p, f.app, a); !errors.Is(err, matura.ErrNotRouted) {
		t.Errorf("app-managed: %v", err)
	}
	f.set(a, func(t *fakeTenant) { t.manager = "platform" })
	if matura.WriteTenantError(httptest.NewRecorder(), errors.New("other")) {
		t.Error("another error was answered as a tenant's")
	}
}

func TestTenantPoolWhileMaturaIsAway(t *testing.T) {
	f := newFakeMatura(t)
	a, b := f.tenant("database"), f.tenant("database")
	p := f.pool(&maturapg.TenantPoolOptions{MaxAge: 10 * time.Second})
	var now clock
	p.SetClock(now.Now)
	must(t, checkTenant(bg, p, f.app, a))
	f.setDown(true)
	now.advance(11 * time.Second)
	must(t, checkTenant(bg, p, f.app, a)) // held, not expired
	var api *matura.APIError
	if err := checkTenant(bg, p, f.app, b); !errors.As(err, &api) || api.Status != 503 { // nothing of a's for b
		t.Fatalf("a tenant never served: %v", err)
	}
	now.advance(time.Hour)
	if err := checkTenant(bg, p, f.app, a); err == nil {
		t.Fatal("expired credentials were used")
	}
	// unreachable altogether is as good as a 503
	now.offset.Store(0)
	p.Invalidate(a.id)
	f.setDown(false)
	must(t, checkTenant(bg, p, f.app, a))
	f.client.BaseURL = "http://" + closedPort(t)
	now.advance(11 * time.Second)
	must(t, checkTenant(bg, p, f.app, a))
}

func closedPort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	must(t, l.Close())
	return l.Addr().String()
}

func TestTenantPoolCacheRaces(t *testing.T) {
	f := newFakeMatura(t)
	a, b := f.tenant("database"), f.tenant("database")
	p := f.pool(nil)

	// an answer that predates an invalidation is not kept: the tenant is suspended while its credentials travel
	var once sync.Once
	f.before = func(tid string) {
		first := false
		once.Do(func() { first = true; p.Invalidate(tid) })
		if !first {
			f.set(a, func(t *fakeTenant) { t.suspended = true })
		}
	}
	if err := checkTenant(bg, p, f.app, a); !errors.Is(err, matura.ErrTenantSuspended) {
		t.Fatalf("a stale answer was used: %v", err)
	}
	f.set(a, func(t *fakeTenant) { t.suspended = false })
	p.Invalidate(a.id)

	// a caller that gives up while fetching does not fail the one waiting behind it
	gate, arrived := make(chan struct{}), make(chan struct{}, 10)
	f.before = func(string) { arrived <- struct{}{}; <-gate }
	ctx, cancel := context.WithCancel(bg)
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- checkTenant(ctx, p, f.app, a) }()
	<-arrived
	go func() { second <- checkTenant(bg, p, f.app, a) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled caller: %v", err)
	}
	close(gate)
	must(t, <-second)
	f.before = nil

	// another tenant's placement is refused, and nothing of it kept
	p.Invalidate(a.id)
	f.mu.Lock()
	f.otherAs = b.id
	f.mu.Unlock()
	if err := checkTenant(bg, p, f.app, a); !errors.Is(err, matura.ErrNotRouted) {
		t.Errorf("another tenant's answer: %v", err)
	}
	f.mu.Lock()
	f.otherAs = ""
	f.mu.Unlock()
	p.Invalidate(a.id)
	must(t, checkTenant(bg, p, f.app, a))

	// a new password gets a new pool
	f.mu.Lock()
	f.passwords[a.user] = "rotated"
	f.mu.Unlock()
	f.run("", "ALTER ROLE "+a.user+" PASSWORD 'rotated'")
	p.Invalidate(a.id)
	must(t, checkTenant(bg, p, f.app, a))
	if p.Pools() != 1 {
		t.Errorf("%d pools", p.Pools())
	}
	p.Close()
	if err := checkTenant(bg, p, f.app, a); err == nil {
		t.Error("a closed pool served a transaction")
	}
}

// TestTenantPoolReplacedPassword: Matura changes a password in place and says nothing (spec §7.4): the next
// connection is refused, the password asked for again and the connection retried, so that no transaction fails.
func TestTenantPoolReplacedPassword(t *testing.T) {
	f, by, _ := suite(t)
	p := f.pool(&maturapg.TenantPoolOptions{MaxAge: time.Hour, MaxConns: 2, SharedMaxConns: 2})
	for mode, pair := range by {
		a, b := pair[0], pair[1]
		must(t, checkTenant(bg, p, f.app, a))
		asked := f.asked("credentials", a.id)
		for i := range 2 {
			pw := fmt.Sprintf("replaced-%s-%d", mode, i)
			f.mu.Lock()
			f.passwords[a.user] = pw
			f.mu.Unlock()
			f.run("", "ALTER ROLE "+a.user+" PASSWORD '"+pw+"'",
				"SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE usename = '"+a.user+"'")
			// a pooled connection the server ended is found out at its first use or on acquiring it
			err := checkTenant(bg, p, f.app, a)
			for tries := 0; err != nil && strings.Contains(err.Error(), "terminating connection") && tries < 3; tries++ {
				err = checkTenant(bg, p, f.app, a)
			}
			must(t, err)
		}
		if f.asked("credentials", a.id) <= asked {
			t.Errorf("%s: the password was not asked for again", mode)
		}
		must(t, checkTenant(bg, p, f.app, b))
	}
}

// TestTenantPoolFindsExtensions: the provisioner puts an app's extensions in public, which a schema tenant's
// search_path must reach.
func TestTenantPoolFindsExtensions(t *testing.T) {
	f := newFakeMatura(t)
	pool := maturapg.NewTenantPool(f.client, f.app, nil)
	defer pool.Close()
	for _, mode := range []string{"shared", "schema", "database"} {
		tn := f.tenant(mode)
		f.run(tn.database, "SET search_path = public", "CREATE EXTENSION IF NOT EXISTS pg_trgm")
		if mode == "schema" {
			f.run(tn.database, "GRANT USAGE ON SCHEMA public TO "+tn.user,
				"ALTER ROLE "+tn.user+" IN DATABASE "+tn.database+" SET search_path = "+tn.schema+", public")
		}
		var score float32
		var schema string
		var create bool
		if err := pool.WithTenant(context.Background(), tn.id, func(tx pgx.Tx) error {
			return tx.QueryRow(context.Background(), `SELECT similarity('abc', 'abc'), current_schema(),
				has_schema_privilege('public', 'CREATE')`).Scan(&score, &schema, &create)
		}); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if score != 1 || (mode == "schema" && (schema != tn.schema || create)) {
			t.Errorf("%s: similarity %v in %s, may create in public %v", mode, score, schema, create)
		}
	}
}

// TestTenantPoolRemembersRefusals: a tenant that is refused costs one question to maturad, however many requests come.
func TestTenantPoolRemembersRefusals(t *testing.T) {
	f := newFakeMatura(t)
	suspended, unready := f.tenant("shared"), f.tenant("database")
	f.set(suspended, func(t *fakeTenant) { t.suspended = true })
	f.set(unready, func(t *fakeTenant) { t.state = "provisioned" })
	p := f.pool(nil)
	var now clock
	p.SetClock(now.Now)
	all := func(tn *fakeTenant, want error) {
		t.Helper()
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() {
				if err := p.WithTenant(bg, tn.id, nil); !errors.Is(err, want) {
					t.Errorf("%v, want %v", err, want)
				}
			})
		}
		wg.Wait()
	}
	all(suspended, matura.ErrTenantSuspended)
	all(unready, matura.ErrTenantNotReady)
	if a, b := f.asked("credentials", suspended.id), f.asked("placement", unready.id); a != 1 || b != 1 {
		t.Errorf("asked %d and %d times, want once each", a, b)
	}
	now.advance(6 * time.Second)
	all(suspended, matura.ErrTenantSuspended)
	if n := f.asked("credentials", suspended.id); n != 2 {
		t.Errorf("asked %d times after the refusal was forgotten, want 2", n)
	}
	f.set(suspended, func(t *fakeTenant) { t.suspended = false })
	p.Invalidate(suspended.id) // as its event does
	must(t, checkTenant(bg, p, f.app, suspended))
}

// TestTenantPoolRefreshesBesideTheCaller: a transaction does not wait for a maturad that does not answer while the
// credentials held may be used.
func TestTenantPoolRefreshesBesideTheCaller(t *testing.T) {
	f := newFakeMatura(t)
	a := f.tenant("shared")
	p := f.pool(nil)
	var now clock
	p.SetClock(now.Now)
	must(t, checkTenant(bg, p, f.app, a))
	hang := make(chan struct{})
	release := sync.OnceFunc(func() { close(hang) })
	defer release()
	f.mu.Lock()
	f.before = func(string) { <-hang }
	f.mu.Unlock()
	within := func(limit time.Duration) {
		t.Helper()
		started := time.Now()
		must(t, checkTenant(bg, p, f.app, a))
		if took := time.Since(started); took > limit {
			t.Fatalf("a transaction took %s, want at most %s", took, limit)
		}
	}
	now.advance(50 * time.Second) // younger than MaxAge, and due for a refresh
	for range 20 {
		within(100 * time.Millisecond)
	}
	if n := f.asked("credentials", a.id); n != 2 {
		t.Errorf("asked %d times, want the first and one refresh", n)
	}
	now.advance(20 * time.Second) // older than MaxAge: the first waits a moment, the others not at all
	within(1500 * time.Millisecond)
	within(100 * time.Millisecond)
	// what the refresh brings then holds: a suspension is not outlived
	f.set(a, func(t *fakeTenant) { t.suspended = true })
	release()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := checkTenant(bg, p, f.app, a); errors.Is(err, matura.ErrTenantSuspended) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("still served after the refresh said it is suspended")
		}
	}
}

// TestTenantPoolConnectionLimit: a tenant's pool stays within its role's connection limit, and a database that takes no
// more connections is "not ready", not a fault.
func TestTenantPoolConnectionLimit(t *testing.T) {
	f := newFakeMatura(t)
	a := f.tenant("database")
	f.run("", "ALTER ROLE "+a.user+" CONNECTION LIMIT 2")
	f.set(a, func(t *fakeTenant) { t.limit = 2 })
	busy := func(p *maturapg.TenantPool, hold time.Duration) (failed []error) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				err := p.WithTenant(bg, a.id, func(tx pgx.Tx) error {
					_, err := tx.Exec(bg, `SELECT pg_sleep($1)`, hold.Seconds())
					return err
				})
				if err != nil {
					mu.Lock()
					defer mu.Unlock()
					failed = append(failed, err)
				}
			})
		}
		wg.Wait()
		return failed
	}
	p := f.pool(nil)
	if failed := busy(p, 50*time.Millisecond); len(failed) != 0 {
		t.Fatalf("within the limit: %v", failed)
	}
	refused := func(err error) {
		t.Helper()
		w := httptest.NewRecorder()
		if !errors.Is(err, matura.ErrTenantNotReady) || !matura.WriteTenantError(w, err) || w.Code != 503 ||
			w.Header().Get("Retry-After") != "5" {
			t.Fatalf("%v answered %d", err, w.Code)
		}
	}
	// another process that does not know of this one takes the third connection
	other := f.pool(nil)
	err := other.WithTenant(bg, a.id, func(pgx.Tx) error { return nil })
	refused(err)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "53300" {
		t.Fatalf("the server's reason is lost: %v", err)
	}
	p.Close()
	// two processes share a limit of 4: each has 2
	f.run("", "ALTER ROLE "+a.user+" CONNECTION LIMIT 4")
	f.set(a, func(t *fakeTenant) { t.limit = 4 })
	one, two := f.pool(&maturapg.TenantPoolOptions{Replicas: 2}), f.pool(&maturapg.TenantPoolOptions{Replicas: 2})
	var wg sync.WaitGroup
	for _, p := range []*maturapg.TenantPool{one, two} {
		wg.Go(func() {
			if failed := busy(p, 50*time.Millisecond); len(failed) != 0 {
				t.Errorf("two processes: %v", failed)
			}
		})
	}
	wg.Wait()
	one.Close()
	two.Close()
	// no connection comes free in time
	short := f.pool(&maturapg.TenantPoolOptions{MaxConns: 1, AcquireTimeout: 50 * time.Millisecond})
	must(t, short.WithTenant(bg, a.id, func(pgx.Tx) error {
		refused(short.WithTenant(bg, a.id, func(pgx.Tx) error { return nil }))
		return nil
	}))
}

// TestTenantPoolIdleTime: a tenant's own pool goes after a minute without use, the shared tenants' after ten.
func TestTenantPoolIdleTime(t *testing.T) {
	f, by, all := suite(t)
	p := f.pool(nil)
	var now clock
	p.SetClock(now.Now)
	for _, tn := range all {
		must(t, checkTenant(bg, p, f.app, tn))
	}
	now.advance(61 * time.Second)
	must(t, checkTenant(bg, p, f.app, by["schema"][0]))
	if n := p.Pools(); n != 2 {
		t.Errorf("%d pools, want the shared one and the one just used", n)
	}
	now.advance(11 * time.Minute)
	must(t, checkTenant(bg, p, f.app, by["schema"][0]))
	if n := p.Pools(); n != 1 {
		t.Errorf("%d pools, want the one just used", n)
	}
}

func TestTenantPoolChecksTheSharedRole(t *testing.T) {
	f, by, _ := suite(t)
	shared, own := by["shared"][0], by["schema"][0]
	logged := func(allow bool) int {
		t.Helper()
		var out bytes.Buffer
		p := f.pool(&maturapg.TenantPoolOptions{SharedMaxConns: 1, AllowOwnerRole: allow, Logger: slog.New(slog.NewTextHandler(&out, nil))})
		for _, tn := range []*fakeTenant{own, shared, shared} {
			must(t, p.WithTenant(bg, tn.id, func(pgx.Tx) error { return nil }))
		}
		return strings.Count(out.String(), "level=ERROR")
	}
	if n := logged(false); n != 0 {
		t.Errorf("a role bound by row-level security: %d errors logged", n)
	}
	f.run("postgres", "ALTER ROLE "+shared.user+" BYPASSRLS")
	if n := logged(false); n != 1 {
		t.Errorf("a role that bypasses it: %d errors logged, want 1", n)
	}
	if n := logged(true); n != 0 {
		t.Errorf("allowed: %d errors logged", n)
	}
}
