// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/metrics"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestAServingMaturadStopsWhenTheSchemaMovesPastIt: a newer version's breaking migration makes readiness fail and
// ends the background work, once; migrate --check says so, and neither serving nor migrating starts again.
func TestAServingMaturadStopsWhenTheSchemaMovesPastIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := api.New(st, api.DevAuthenticator{}, local, log)
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	var said string // the last readiness answer's body
	ready := func() int {
		t.Helper()
		res, err := http.Get(srv.URL + "/healthz/ready")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		said = string(body)
		return res.StatusCode
	}
	var stopped atomic.Int32
	var logged bytes.Buffer
	w := &schemaWatch{check: st.CheckCompatible, log: slog.New(slog.NewTextHandler(&logged, nil)),
		incompatible: func() { server.DrainOutdated(); stopped.Add(1) }}
	reg := metrics.New()
	reg.SchemaCompatible = w.Compatible
	gauge := func() string {
		rec := httptest.NewRecorder()
		reg.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if strings.HasPrefix(line, "matura_schema_compatible ") {
				return line
			}
		}
		return ""
	}
	done := make(chan struct{})
	go func() { defer close(done); w.run(ctx, 20*time.Millisecond) }()
	time.Sleep(200 * time.Millisecond)
	if code := ready(); code != http.StatusNoContent || !w.Compatible() || gauge() != "matura_schema_compatible 1" {
		t.Fatalf("beside its own schema: %d %v %q", code, w.Compatible(), gauge())
	}

	owner, err := pgx.Connect(ctx, urls.Owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close(context.Background()) })
	if _, err := owner.Exec(ctx, `INSERT INTO schema_compat (migration) VALUES ('9000_from_a_later_build.sql')`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the watch did not notice")
	}
	if code := ready(); code != http.StatusServiceUnavailable || w.Compatible() || stopped.Load() != 1 ||
		gauge() != "matura_schema_compatible 0" {
		t.Fatalf("ahead: %d %v, stopped %d times, %q", code, w.Compatible(), stopped.Load(), gauge())
	}
	if !strings.Contains(said, "a newer maturad has migrated the database") || strings.Contains(said, "shutting") {
		t.Errorf("readiness says: %s", said)
	}
	if n := strings.Count(logged.String(), "level=ERROR"); n != 1 || !strings.Contains(logged.String(),
		"9000_from_a_later_build.sql") {
		t.Errorf("logged %d errors:\n%s", n, logged.String())
	}

	settings := config.MigrationSettings{DatabaseURL: urls.Owner, RuntimeRole: "matura_test_app"}
	if err := migrateCheck(ctx, io.Discard, settings); !errors.Is(err, store.ErrSchemaAhead) {
		t.Errorf("migrate --check: %v", err)
	}
	if err := migrate(ctx, log, settings); !errors.Is(err, store.ErrSchemaAhead) {
		t.Errorf("migrate: %v", err)
	}
	t.Setenv("MATURA_ENV", "development")
	t.Setenv("MATURA_AUTH", "dev")
	t.Setenv("MATURA_DATABASE_URL", urls.Runtime)
	for _, migrateURL := range []string{"", urls.Owner} {
		t.Setenv("MATURA_MIGRATE_DATABASE_URL", migrateURL)
		t.Setenv("MATURA_RUNTIME_ROLE", "matura_test_app")
		if err := run(ctx, log); !errors.Is(err, store.ErrSchemaAhead) {
			t.Errorf("serving (migrating at start-up: %v): %v", migrateURL != "", err)
		}
	}
}

// TestAWatchThatCannotAskSaysNothing: an unreachable database does not stop anything.
func TestAWatchThatCannotAskSaysNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var asked atomic.Int32
	w := &schemaWatch{log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		check: func(context.Context) error {
			if asked.Add(1) == 3 {
				cancel()
			}
			return errors.New("connection refused")
		},
		incompatible: func() { t.Error("stopped") }}
	w.run(ctx, time.Millisecond)
	if !w.Compatible() || asked.Load() < 3 {
		t.Errorf("compatible %v after %d checks", w.Compatible(), asked.Load())
	}
}

func TestMigrateCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := testdb.NewURLs(t, false) // nothing migrated
	settings := config.MigrationSettings{DatabaseURL: urls.Owner, RuntimeRole: "matura_test_app"}
	var out bytes.Buffer
	if err := migrateCheck(ctx, &out, settings); err != nil || !strings.Contains(out.String(), "pending  0001_core.sql\n") ||
		!strings.Contains(out.String(), "nothing serves it yet") {
		t.Fatalf("an empty database: %v\n%s", err, out.String())
	}
	if err := migrate(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), settings); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := migrateCheck(ctx, &out, settings); err != nil || out.String() != "No migrations are pending.\n" {
		t.Fatalf("a migrated database: %v %q", err, out.String())
	}
	t.Setenv("MATURA_MIGRATE_DATABASE_URL", "")
	if err := command(ctx, slog.Default(), []string{"migrate", "--check"}); err == nil {
		t.Error("without the owner's URL")
	}
}
