// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// rowCounts notes the most rows one statement returned or changed.
type rowCounts struct {
	mu   sync.Mutex
	most int64
	sql  string
}

type statementKey struct{}

func (c *rowCounts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementKey{}, q.SQL)
}

func (c *rowCounts) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := q.CommandTag.RowsAffected(); n > c.most {
		c.most = n
		c.sql, _ = ctx.Value(statementKey{}).(string)
	}
}

func (c *rowCounts) atMost(t *testing.T, limit int64) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.most > limit {
		t.Errorf("a statement returned %d rows, more than %d:\n%s", c.most, limit, c.sql)
	}
}

// TestSealedValuesAreReadInPages: the key status and a rewrap read any number of stored secrets a page at a time, and
// leave those under tenant keys in the database.
func TestSealedValuesAreReadInPages(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	counts := &rowCounts{}
	cfg.ConnConfig.Tracer = counts
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)

	const messages, underTenants, keys = 2300, 1200, 1100
	old := secrets.NewRing(kek(t, 1))
	seal := func(aad string) []byte {
		t.Helper()
		ct, err := old.Seal([]byte("x"), aad)
		if err != nil {
			t.Fatal(err)
		}
		return ct
	}
	tid := ids.New()
	var rows, versions [][]any
	for i := range messages + underTenants {
		id := uuid.New() // in no order
		ct := []byte{secrets.TenantVersion, 1, 2, 3}
		if i < messages {
			ct = seal("assistant_message:" + id.String())
		}
		rows = append(rows, []any{id, tid, tid, tid, i + 1, "user", ct})
	}
	for v := 1; v <= keys; v++ {
		versions = append(versions, []any{tid, v, "retired", "installation", seal(fmt.Sprintf("tenant_key:%s:%d", tid, v))})
	}
	su := connect(t, urls.Super)
	if _, err := su.Exec(ctx, `SET session_replication_role = replica`); err != nil { // no foreign keys
		t.Fatal(err)
	}
	if _, err := su.CopyFrom(ctx, pgx.Identifier{"assistant_message"},
		[]string{"id", "tenant_id", "user_id", "conversation_id", "seq", "role", "content_sealed"}, pgx.CopyFromRows(rows)); err != nil {
		t.Fatal(err)
	}
	if _, err := su.CopyFrom(ctx, pgx.Identifier{"tenant_key"},
		[]string{"tenant_id", "version", "status", "sealed_by", "wrapped"}, pgx.CopyFromRows(versions)); err != nil {
		t.Fatal(err)
	}

	both := secrets.NewRing(kek(t, 2), kek(t, 1))
	was := secrets.NewRing(kek(t, 1)).Primary().ID()
	status, err := st.KeyStatus(ctx, both)
	if err != nil {
		t.Fatal(err)
	}
	if use := keyUse(t, status, was); status.PreviousKeyItems != messages+keys || use.Error != "" ||
		use.Columns["assistant_message.content_sealed"] != messages || use.Columns["tenant_key.wrapped"] != keys {
		t.Errorf("status: %+v", status)
	}
	counts.atMost(t, 1000)

	var done, total int
	res, err := st.RewrapSecrets(ctx, both, func(d, n int) { done, total = d, n })
	if err != nil || res.Rewrapped != messages+keys || res.Unchanged != underTenants || len(res.Failed) != 0 {
		t.Errorf("rewrap: %+v %v", res, err)
	}
	if done != messages+underTenants+keys || total != done {
		t.Errorf("progress ended at %d of %d", done, total)
	}
	if status, err = st.KeyStatus(ctx, both); err != nil || status.PreviousKeyItems != 0 || !keyUse(t, status, was).Removable {
		t.Errorf("status after the rewrap: %+v %v", status, err)
	}
	counts.atMost(t, 1000)
}

// TestAuditChainPagesReadWhatTheyShow: a page of an organisation's chain, or of the installation's, reads few more
// events than it returns, wherever in the chain it starts and however long the log is.
func TestAuditChainPagesReadWhatTheyShow(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, pool, _ := logged(t, urls.Runtime)
	owner := user(t, st, "a@acme.test")
	acme, globex := tenant(t, st, owner, "acme"), tenant(t, st, owner, "globex")
	id := acme.ID.String()
	// three chains written at the same time, so that their ids alternate
	superuser(t, urls.Super,
		`DELETE FROM audit_event`,
		`INSERT INTO audit_event (tenant_id, seq, time, actor_kind, action, prev_hash, hash)
			SELECT CASE n % 3 WHEN 0 THEN '`+id+`'::uuid WHEN 1 THEN '`+globex.ID.String()+`'::uuid END, n / 3 + 1,
			timestamptz '2026-01-01' + make_interval(mins => n / 3 + 1), 'user', 'x', '\x00', '\x00'
			FROM generate_series(0, 89999) n ORDER BY n`,
		`DELETE FROM audit_event WHERE tenant_id = '`+id+`' AND seq <= 300`, // purged
		`VACUUM ANALYZE audit_event`)
	su := connect(t, urls.Super)
	for _, c := range []struct {
		name               string
		chain              uuid.UUID
		after, first, last int64
	}{
		{"an organisation's first page", acme.ID, 0, 301, 400},
		{"after a position that was purged", acme.ID, 100, 301, 400},
		{"after the last purged one", acme.ID, 300, 301, 400},
		{"in the middle", acme.ID, 15000, 15001, 15100},
		{"near the end", acme.ID, 29950, 29951, 30000},
		{"at the end", acme.ID, 30000, 1, 0},
		{"past the end", acme.ID, 99999, 1, 0},
		{"the installation's first page", uuid.Nil, 0, 1, 100},
		{"the installation's in the middle", uuid.Nil, 20000, 20001, 20100},
		{"a chain without events", ids.New(), 5, 1, 0},
	} {
		sc := store.Scope{Operator: true}
		if c.chain != uuid.Nil {
			sc = store.Scope{UserID: owner}
		}
		var page []store.AuditEvent
		read := eventsRead(t, pool, su, func() {
			var err error
			if page, err = st.AuditChain(ctx, sc, c.chain, c.after, 100, nil, nil); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		})
		if int64(len(page)) != c.last-c.first+1 {
			t.Errorf("%s: %d events, want %d to %d", c.name, len(page), c.first, c.last)
			continue
		}
		for i, e := range page {
			if e.Seq != c.first+int64(i) || (c.chain == uuid.Nil) != (e.TenantID == nil) || e.TenantID != nil && *e.TenantID != c.chain {
				t.Errorf("%s: event %d is %d of %v", c.name, i, e.Seq, e.TenantID)
				break
			}
		}
		if read > 1000 { // a row found through an index counts up to three times
			t.Errorf("%s: read %d events of 90000 to return %d", c.name, read, len(page))
		}
	}
}

// TestPagesFollowAnIndex: reading a whole table page by page looks at each record a few times, however many pages there
// are: no page reads what is left of the table to find where it ends.
func TestPagesFollowAnIndex(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	st, pool, _ := logged(t, urls.Runtime)
	const records = 40000
	superuser(t, urls.Super,
		`SET session_replication_role = replica`,
		`INSERT INTO app (id, slug, name, client_id, manifest, status, version) VALUES (md5('a')::uuid, 'a', 'A', 'a', '{}', 'active', 1)`,
		`INSERT INTO tenant (id, slug, name, kind, status, version) SELECT md5('t' || n)::uuid, 't' || n, 'T', 'company',
			CASE WHEN n % 10 = 0 THEN 'deleted' ELSE 'active' END, 1 FROM generate_series(0, 99) n`,
		`INSERT INTO app_user (id, email, email_verified, status, version)
			SELECT md5('u' || n)::uuid, n || '@acme.test', true, 'active', 1 FROM generate_series(1, 40000) n`,
		// half of the records are one organisation's
		`INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
			SELECT md5('t' || CASE WHEN n % 2 = 0 THEN 1 ELSE n % 100 END)::uuid, md5('u' || n)::uuid, 'member', 'active', 1
			FROM generate_series(1, 40000) n`,
		`INSERT INTO workspace (id, tenant_id, name, status, version)
			SELECT md5('w' || n)::uuid, md5('t' || CASE WHEN n % 2 = 0 THEN 1 ELSE n % 100 END)::uuid, 'w', 'active', 1
			FROM generate_series(1, 40000) n`,
		`INSERT INTO role_grant (id, tenant_id, app_id, subject_type, subject_id, role, status, version)
			SELECT md5('g' || n)::uuid, md5('t' || CASE WHEN n % 2 = 0 THEN 1 ELSE n % 100 END)::uuid, md5('a')::uuid, 'user',
			md5('u' || n)::uuid, 'editor', 'active', 1 FROM generate_series(1, 40000) n`,
		`INSERT INTO scim_group_member (tenant_id, group_id, user_id)
			SELECT md5('t' || CASE WHEN n % 2 = 0 THEN 1 ELSE n % 100 END)::uuid, md5('s' || n % 500)::uuid, md5('u' || n)::uuid
			FROM generate_series(1, 40000) n`,
		`INSERT INTO assistant_message (id, tenant_id, user_id, conversation_id, seq, role, content_sealed)
			SELECT md5('m' || n)::uuid, md5('t1')::uuid, md5('u1')::uuid, md5('c')::uuid, n, 'user',
			CASE WHEN n % 3 = 0 THEN '\x01'::bytea ELSE '\x03'::bytea END || decode(repeat(md5(n::text), 10), 'hex')
			FROM generate_series(1, 40000) n`,
		`VACUUM ANALYZE`)
	su := connect(t, urls.Super)
	read := func(table string) (n int64) {
		t.Helper()
		for range 4 { // whichever connection of the pool ran it
			if _, err := pool.Exec(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := su.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		if err := su.QueryRow(ctx, `SELECT coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0) +
			(SELECT coalesce(sum(idx_tup_read), 0) FROM pg_stat_user_indexes WHERE relname = $1)
			FROM pg_stat_user_tables WHERE relname = $1`, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tables := []string{"membership", "workspace", "role_grant", "scim_group_member", "assistant_message"}
	before := map[string]int64{}
	for _, table := range tables {
		before[table] = read(table)
	}

	var pos store.FactPos
	found := map[string]int{}
	for more := true; more; {
		var f store.AccessFacts
		var err error
		if f, pos, more, err = st.FGAFactsPage(ctx, uuid.Nil, pos, 500); err != nil {
			t.Fatal(err)
		}
		found["membership"] += len(f.Members)
		found["workspace"] += len(f.Workspaces)
		found["role_grant"] += len(f.Grants)
		found["scim_group_member"] += len(f.Groups)
	}
	if _, err := st.KeyStatus(ctx, secrets.NewRing(kek(t, 1))); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		// the deleted organisations are 0, 10, 20 …, which have no records
		if want := records; table != "assistant_message" && found[table] != want {
			t.Errorf("%s: %d facts, want %d", table, found[table], want)
		}
		if n := read(table) - before[table]; n > 5*records {
			t.Errorf("%s: the pages read %d records of %d", table, n, records)
		}
	}
}
