// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The leader loops each hold a connection; the pool must still have room for requests when all of them lead.
func TestOpenLeavesRoomBesideLeaders(t *testing.T) {
	url := "postgres://u:p@localhost:1/db?sslmode=disable"
	def, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := store.Open(context.Background(), url) // connects lazily, so no server is needed
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if got := pool.Config().MaxConns; got != def.MaxConns+store.LeaderConns {
		t.Fatalf("max conns %d, want %d", got, def.MaxConns+store.LeaderConns)
	}
	set, err := store.Open(context.Background(), url+"&pool_max_conns=3")
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if got := set.Config().MaxConns; got != 3 {
		t.Fatalf("explicit pool_max_conns overridden: %d", got)
	}
}

// within bounds a test that would otherwise wait for ever.
func within(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func pgCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

func timeouts(t *testing.T, ctx context.Context, st *store.Store) (statement, lock string) {
	t.Helper()
	if err := st.InTx(ctx, store.Scope{}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT current_setting('statement_timeout'), current_setting('lock_timeout')`).
			Scan(&statement, &lock)
	}); err != nil {
		t.Fatal(err)
	}
	return statement, lock
}

// TestTransactionsAreBounded: every transaction sets the limits for itself alone, long work gets longer statements,
// and zero is no limit.
func TestTransactionsAreBounded(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(testdb.NewURLs(t, true).Runtime)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1 // so that the connection looked at afterwards is the one the transactions used
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	for _, c := range []struct {
		statement, lock         time.Duration
		long                    bool
		wantStatement, wantLock string
	}{
		{30 * time.Second, 5 * time.Second, false, "30s", "5s"},
		{30 * time.Second, 5 * time.Second, true, "10min", "5s"},
		{20 * time.Minute, 1500 * time.Millisecond, true, "20min", "1500ms"},
		{0, 0, false, "0", "0"},
		{0, 5 * time.Second, true, "0", "5s"},
	} {
		st.SetDatabaseLimits(c.statement, c.lock)
		in := ctx
		if c.long {
			in = store.LongWork(ctx)
		}
		if statement, lock := timeouts(t, in, st); statement != c.wantStatement || lock != c.wantLock {
			t.Errorf("%v %v long=%v: %s %s, want %s %s", c.statement, c.lock, c.long, statement, lock,
				c.wantStatement, c.wantLock)
		}
		// nothing stays on the connection, which a transaction pooler would hand to somebody else
		var statement, lock string
		if err := pool.QueryRow(ctx, `SELECT current_setting('statement_timeout'), current_setting('lock_timeout')`).
			Scan(&statement, &lock); err != nil || statement != "0" || lock != "0" {
			t.Fatalf("left on the connection: %s %s %v", statement, lock, err)
		}
	}
}

// TestLockWaitsAndStatementsEnd: a change waiting for a row somebody keeps fails at the lock timeout, a statement
// that runs on at the statement timeout, and both give their connection back.
func TestLockWaitsAndStatementsEnd(t *testing.T) {
	st, pool := setup(t)
	owner := user(t, st, "a@acme.test")
	acme := tenant(t, st, owner, "acme")
	st.SetDatabaseLimits(20*time.Second, 300*time.Millisecond)

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck
	if _, err := holder.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT 1 FROM tenant WHERE id = $1 FOR UPDATE`, acme.ID); err != nil {
		t.Fatal(err)
	}
	name := "Acme Ltd"
	for _, in := range []context.Context{within(t), store.LongWork(within(t))} { // long work waits no longer
		start := time.Now()
		_, err = st.UpdateTenant(in, store.Scope{UserID: owner}, acme.ID, store.TenantPatch{Name: &name}, 0)
		if took := time.Since(start); pgCode(err) != "55P03" || took > 10*time.Second {
			t.Fatalf("after %v: %v, want a lock timeout", took, err)
		}
	}
	if n := pool.Stat().AcquiredConns(); n != 1 {
		t.Fatalf("%d connections in use, want the holder's alone", n)
	}

	st.SetDatabaseLimits(200*time.Millisecond, time.Second)
	sleep := func(in context.Context) error {
		return st.InTx(in, store.Scope{}, func(tx pgx.Tx) error {
			_, err := tx.Exec(in, `SELECT pg_sleep(0.6)`)
			return err
		})
	}
	if err := sleep(within(t)); pgCode(err) != "57014" {
		t.Fatalf("a long statement: %v, want it cancelled", err)
	}
	if err := sleep(store.LongWork(within(t))); err != nil {
		t.Fatalf("a long statement of long work: %v", err)
	}
}

// recorder notes the statement timeouts that transactions set and the last search of the audit log.
type recorder struct {
	mu         sync.Mutex
	statements []string
	search     string
	args       []any
}

func (r *recorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := strings.Index(q.SQL, "set_config('statement_timeout', $"); i >= 0 {
		n := int(q.SQL[i+len("set_config('statement_timeout', $")] - '1')
		r.statements = append(r.statements, q.Args[n].(string))
	}
	if strings.Contains(q.SQL, "FROM audit_event WHERE") && strings.Contains(q.SQL, "ORDER BY id DESC") {
		r.search, r.args = q.SQL, slices.Clone(q.Args)
	}
	return ctx
}

func (r *recorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// taken returns the statement timeouts set since the last call.
func (r *recorder) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.statements
	r.statements = nil
	return out
}

func recorded(t *testing.T, url string) (*store.Store, *recorder) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	cfg.ConnConfig.Tracer = rec
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return store.New(pool), rec
}

func superuser(t *testing.T, url string, statements ...string) {
	t.Helper()
	su := connect(t, url)
	for _, q := range statements {
		if _, err := su.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// TestLongWorkIsNotStopped: pruning the change feed and the audit log, building an export and rewrapping secrets run
// past the limit of an ordinary statement.
func TestLongWorkIsNotStopped(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, rec := recorded(t, urls.Runtime)
	owner := user(t, st, "a@acme.test")
	acme := tenant(t, st, owner, "acme")
	if _, err := st.Sequence(ctx); err != nil {
		t.Fatal(err)
	}
	superuser(t, urls.Super,
		`UPDATE audit_event SET time = now() - interval '500 days'`,
		`CREATE FUNCTION test_slow() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(0.6); RETURN NULL; END'`,
		`CREATE TRIGGER slow AFTER DELETE ON audit_event FOR EACH STATEMENT EXECUTE FUNCTION test_slow()`,
		`CREATE TRIGGER slow AFTER DELETE ON outbox FOR EACH STATEMENT EXECUTE FUNCTION test_slow()`)
	st.SetDatabaseLimits(200*time.Millisecond, 100*time.Millisecond)

	// the privacy worker's context says that its work is long; an ordinary one does not
	if _, err := st.PurgeAudit(within(t), acme.ID); pgCode(err) != "57014" {
		t.Fatalf("the trigger does not outlast the limit: %v", err)
	}
	p, err := st.PurgeAudit(store.LongWork(within(t)), acme.ID)
	if err != nil || p.Purged == 0 {
		t.Fatalf("purge: %+v %v", p, err)
	}
	// these say so themselves
	if n, err := st.PruneOutbox(within(t), 0); err != nil || n == 0 {
		t.Fatalf("pruning the feed: %d %v", n, err)
	}
	rec.taken()
	long := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		set := rec.taken()
		if len(set) == 0 || slices.ContainsFunc(set, func(v string) bool { return v != "600000ms" }) {
			t.Errorf("%s set %v", what, set)
		}
	}
	_, err = st.BuildTenantBundle(within(t), acme.ID, ids.New())
	long("export", err)
	_, err = st.RewrapSecrets(within(t), secrets.NewRing(kek(t, 1)))
	long("rewrap", err)
	_, err = st.Sequence(within(t))
	if set := rec.taken(); err != nil || !slices.Equal(set, []string{"200ms"}) {
		t.Errorf("sequencing set %v (%v)", set, err)
	}
}

// TestAppClientKeepersTakeTurns: whoever keeps an app's client in Keycloak holds a lock while Keycloak answers; the
// next one waits for it however short the lock timeout is.
func TestAppClientKeepersTakeTurns(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	if _, _, err := st.ApplyApp(ctx, op, devflow); err != nil {
		t.Fatal(err)
	}
	st.SetDatabaseLimits(10*time.Second, 100*time.Millisecond)
	holding, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- st.WithAppClient(within(t), op, "devflow", func(store.App) (*store.AppClient, string, any) {
			close(holding)
			time.Sleep(600 * time.Millisecond)
			return nil, "", nil
		})
	}()
	<-holding
	kept := false
	if err := st.WithAppClient(within(t), op, "devflow", func(store.App) (*store.AppClient, string, any) {
		kept = true
		return nil, "", nil
	}); err != nil || !kept {
		t.Fatalf("the second keeper: kept=%v %v", kept, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestAuditSearchesUseTheirIndexes: a search by actor or by time does not walk the tenant's whole log (migration
// 0061), under row-level security as maturad runs it.
func TestAuditSearchesUseTheirIndexes(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, rec := recorded(t, urls.Runtime)
	owner := user(t, st, "a@acme.test")
	acme := tenant(t, st, owner, "acme")
	superuser(t, urls.Super,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, actor_id, actor_email, action, prev_hash, hash)
		 SELECT '`+acme.ID.String()+`', 1000 + n, now() - n * interval '1 minute', 'user', md5((n % 500)::text)::uuid,
			NULL, 'workspace.updated', '\x00', '\x00'
		 FROM generate_series(1, 50000) n`,
		// the same people in other organisations: an index on the actor alone (0108) would read those events too
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, actor_id, action, prev_hash, hash)
		 SELECT md5('t' || n % 10)::uuid, n, now() - n * interval '1 minute', 'user', md5((n % 500)::text)::uuid,
			'workspace.updated', '\x00', '\x00'
		 FROM generate_series(1, 200000) n`,
		`ANALYZE audit_event`)
	sc := store.Scope{UserID: owner, TenantID: acme.ID}
	from, to := time.Now().Add(-100*time.Minute), time.Now().Add(-90*time.Minute)
	var actor string
	if err := connect(t, urls.Super).QueryRow(ctx, `SELECT md5('7')::uuid::text`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		query   store.AuditQuery
		indexes []string
	}{
		"actor id": {store.AuditQuery{Actor: actor}, []string{"audit_event_actor ", "audit_event_on_behalf_of"}},
		"time":     {store.AuditQuery{From: &from, To: &to}, []string{"audit_event_time"}},
	} {
		c.query.Tenant = &acme.ID
		events, err := st.ListAudit(ctx, sc, c.query)
		if err != nil || len(events) == 0 {
			t.Fatalf("%s: %d events, %v", name, len(events), err)
		}
		query, args := rec.search, rec.args
		var plan []string
		if err := st.InTx(ctx, sc, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "EXPLAIN (COSTS OFF) "+query,
				append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
			if err != nil {
				return err
			}
			plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := strings.Join(plan, "\n") + " "
		for _, index := range c.indexes {
			if !strings.Contains(strings.ReplaceAll(text, "\n", " \n"), index) {
				t.Errorf("%s does not use %s:\n%s", name, strings.TrimSpace(index), text)
			}
		}
	}
}
