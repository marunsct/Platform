// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// lastSection notes whether the export reached its last section's query.
type lastSection struct{ read atomic.Bool }

func (l *lastSection) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "FROM audit_sink") {
		l.read.Store(true)
	}
	return ctx
}

func (l *lastSection) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestExportStopsReadingAtTheCap: the cap bounds the worker's memory, so records past it are not read.
func TestExportStopsReadingAtTheCap(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	seen := &lastSection{}
	cfg.ConnConfig.Tracer = seen
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	acme := tenant(t, st, user(t, st, "a@acme.test"), "acme")

	if _, err := st.BuildTenantBundle(ctx, acme.ID, ids.New()); err != nil || !seen.read.Load() {
		t.Fatalf("within the cap: read to the end %v, %v", seen.read.Load(), err)
	}
	seen.read.Store(false)
	defer func(n int) { store.MaxExportBytes = n }(store.MaxExportBytes)
	store.MaxExportBytes = 100 // less than the organisation's one workspace and member
	if _, err := st.BuildTenantBundle(ctx, acme.ID, ids.New()); !errors.Is(err, store.ErrExportTooLarge) {
		t.Fatalf("over the cap: %v", err)
	}
	if seen.read.Load() {
		t.Error("records were still read after the cap was passed")
	}
}
