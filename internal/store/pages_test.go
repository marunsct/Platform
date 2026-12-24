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
