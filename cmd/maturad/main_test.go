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
