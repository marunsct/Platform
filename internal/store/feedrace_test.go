// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// beforeQuery runs do once, just before the first query containing match is sent.
type beforeQuery struct {
	match string
	do    func()
}

func (b *beforeQuery) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if do := b.do; do != nil && strings.Contains(q.SQL, b.match) {
		b.do = nil
		do()
	}
	return ctx
}

func (*beforeQuery) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestPruneDuringAFeedReadExpiresTheCursor: a prune that commits while a reader's page is being read removes events
// the reader has not had. It must be told its cursor expired, never be handed a page that silently skips them.
func TestPruneDuringAFeedReadExpiresTheCursor(t *testing.T) {
	ctx := context.Background()
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Close)
	pruner := store.New(pool)

	// reading returns a store whose feed read is interrupted by a prune just before it selects the rows
	reading := func(t *testing.T) *store.Store {
		t.Helper()
		if _, err := su.Exec(ctx, `DELETE FROM outbox`); err != nil {
			t.Fatal(err)
		}
		cfg, err := pgxpool.ParseConfig(urls.Runtime)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.Tracer = &beforeQuery{match: "FROM outbox o WHERE o.seq >", do: func() {
			if n, err := pruner.PruneOutbox(ctx, 30*24*time.Hour); err != nil || n != 2 {
				t.Errorf("pruned %d (%v), want 2", n, err)
			}
		}}
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return store.New(p)
	}
	app := store.App{ID: ids.New(), Slug: "notes"}
	// seed adds two events of the app past the horizon and a young one, and returns a position before them
	seed := func(t *testing.T) (after int64) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT pruned_through FROM outbox_horizon`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, `INSERT INTO outbox (version, type, subject, payload, created_at, seq)
			SELECT g, 'matura.app.updated', 'apps/notes', '{}',
				now() - CASE WHEN g = 3 THEN interval '1 day' ELSE interval '40 days' END, $1 + g
			FROM generate_series(1, 3) g`, after); err != nil {
			t.Fatal(err)
		}
		return after
	}
	for name, read := range map[string]func(*store.Store, int64) (int, error){
		"an app's changes, read by the app and by the webhook relay": func(s *store.Store, after int64) (int, error) {
			out, _, err := s.Changes(ctx, app, after, 100)
			return len(out), err
		},
		"the whole feed, read by the permission syncer": func(s *store.Store, after int64) (int, error) {
			out, err := s.OutboxAfter(ctx, after, 100)
			return len(out), err
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := reading(t)
			after := seed(t)
			n, err := read(st, after)
			if !errors.Is(err, store.ErrGone) {
				t.Fatalf("%d events and error %v; want the cursor expired, since two events were pruned unread", n, err)
			}
			// a reader that had them already goes on
			if n, err := read(st, after+2); err != nil || n != 1 {
				t.Fatalf("past the horizon: %d events (%v)", n, err)
			}
		})
	}
}

// TestPruneDuringAWebhookRestartIsReported: a restart says what it skipped. A prune that commits while it counts
// must show in that report, or it would claim the missed events are all still in the feed.
func TestPruneDuringAWebhookRestartIsReported(t *testing.T) {
	ctx := context.Background()
	urls := testdb.NewURLs(t, true)
	su, err := pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Close)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(plain.Close)
	cfg.ConnConfig.Tracer = &beforeQuery{match: "SELECT count(*) FROM outbox o", do: func() {
		if n, err := store.New(plain).PruneOutbox(ctx, 30*24*time.Hour); err != nil || n != 2 {
			t.Errorf("pruned %d (%v), want 2", n, err)
		}
	}}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app, hook := ids.New(), ids.New()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO app (id, slug, name, client_id, manifest, status, version)
			VALUES ($1, 'notes', 'Notes', 'notes', '{}', 'active', 1)`, []any{app}},
		{`INSERT INTO webhook_endpoint (id, app_id, url, secret, cursor, status)
			VALUES ($1, $2, 'https://app.example.test', 'x', 0, 'failed')`, []any{hook, app}},
		{`INSERT INTO outbox (version, type, subject, payload, created_at, seq)
			SELECT g, 'matura.app.updated', 'apps/notes', '{}', now() - interval '40 days', g
			FROM generate_series(1, 2) g`, nil},
	} {
		if _, err := su.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	_, skip, err := store.New(pool).RestartWebhook(ctx, store.Scope{Operator: true}, "notes", hook)
	if err != nil {
		t.Fatal(err)
	}
	if !skip.HistoryPruned || skip.PrunedThrough != 2 || skip.ToCursor != 2 || skip.RetainedEvents != 0 {
		t.Fatalf("skip %+v; want the history reported pruned through 2", skip)
	}
}
