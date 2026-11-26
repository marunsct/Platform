package main

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/testdb"
)

// productionEnv sets a complete production configuration that connects with databaseURL.
func productionEnv(t *testing.T, databaseURL string) {
	t.Helper()
	for k, v := range map[string]string{
		"MATURA_ENV": "production", "MATURA_AUTH": "oidc", "MATURA_DATABASE_URL": databaseURL,
		"MATURA_MIGRATE_DATABASE_URL": "", "MATURA_ISSUER": "https://login.example.test/realms/matura",
		"MATURA_PUBLIC_URL": "https://id.example.test", "MATURA_JWKS_URL": "http://127.0.0.1:1/certs",
		"MATURA_KEK":       base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"MATURA_HTTP_ADDR": "127.0.0.1:0", "MATURA_METRICS_ADDR": "", "MATURA_SHUTDOWN_DELAY": "0s",
	} {
		t.Setenv(k, v)
	}
}

// start runs maturad for at most d and returns what it returned: nil means it was still serving when stopped.
func start(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func exec(t *testing.T, url, sql string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func TestProductionRefusesARoleThatBypassesRowLevelSecurity(t *testing.T) {
	db := testdb.NewURLs(t, true)
	for name, c := range map[string]struct{ url, want string }{
		"superuser":      {db.Super, "is a superuser"},
		"the owner role": {db.Owner, "owns, or is a member of the owner of"},
	} {
		productionEnv(t, c.url)
		err := start(3 * time.Second)
		if err == nil || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	productionEnv(t, db.Runtime)
	if err := start(time.Second); err != nil {
		t.Errorf("the runtime role: %v", err)
	}
	productionEnv(t, db.Super)
	t.Setenv("MATURA_ENV", "development")
	if err := start(time.Second); err != nil {
		t.Errorf("a superuser in development only warns: %v", err)
	}
}

func TestMigrateSubcommandAndServingWithoutTheOwnerURL(t *testing.T) {
	db := testdb.NewURLs(t, false)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	behind := func(stage string) {
		t.Helper()
		productionEnv(t, db.Runtime)
		err := start(3 * time.Second)
		if err == nil || !strings.Contains(err.Error(), "schema is behind") || !strings.Contains(err.Error(), "maturad migrate") {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	behind("an empty database")

	// the migration job needs the owner URL and nothing else
	for _, k := range []string{"MATURA_DATABASE_URL", "MATURA_KEK", "MATURA_ISSUER", "MATURA_PUBLIC_URL"} {
		t.Setenv(k, "")
	}
	if err := command(ctx, log, []string{"migrate"}); err == nil || !strings.Contains(err.Error(), "MATURA_MIGRATE_DATABASE_URL") {
		t.Fatalf("without the owner URL: %v", err)
	}
	t.Setenv("MATURA_RUNTIME_ROLE", "matura_test_app")
	t.Setenv("MATURA_MIGRATE_DATABASE_URL", "postgres://nobody:x@127.0.0.1:1/none")
	if err := command(ctx, log, []string{"migrate"}); err == nil {
		t.Fatal("an unreachable database: no error")
	}
	t.Setenv("MATURA_MIGRATE_DATABASE_URL", db.Owner)
	for range 2 { // running it again changes nothing
		if err := command(ctx, log, []string{"migrate"}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	if err := command(ctx, log, []string{"serve-please"}); err == nil {
		t.Fatal("an unknown argument started the server")
	}

	productionEnv(t, db.Runtime)
	if err := start(time.Second); err != nil {
		t.Fatalf("serving a migrated database without the owner URL: %v", err)
	}
	// a newer release has migrated further: this one keeps serving during the rollout
	exec(t, db.Owner, `INSERT INTO schema_migrations (name) VALUES ('migrations/9999_later.sql')`)
	if err := start(time.Second); err != nil {
		t.Fatalf("a database that is ahead: %v", err)
	}
	exec(t, db.Owner, `DELETE FROM schema_migrations WHERE name = 'migrations/0023_invitation_accounts.sql'`)
	behind("one migration missing")
	exec(t, db.Owner, `REVOKE SELECT ON schema_migrations FROM matura_test_app`)
	behind("no read access")

	// with the owner URL, start-up migrates as before
	exec(t, db.Owner, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`)
	productionEnv(t, db.Runtime)
	t.Setenv("MATURA_MIGRATE_DATABASE_URL", db.Owner)
	t.Setenv("MATURA_RUNTIME_ROLE", "matura_test_app")
	if err := start(3 * time.Second); err != nil {
		t.Fatalf("migrating at start-up: %v", err)
	}
}
