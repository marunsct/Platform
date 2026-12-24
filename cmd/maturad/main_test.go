// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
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

// start runs maturad until it is listening, then stops it: nil means it started and stopped cleanly.
func start() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	log := slog.New(onMessage{slog.NewTextHandler(io.Discard, nil), "maturad listening", cancel})
	err := run(ctx, log)
	if err == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("maturad neither started nor failed within a minute")
	}
	return err
}

// onMessage calls do when a line with msg is logged.
type onMessage struct {
	slog.Handler
	msg string
	do  func()
}

func (h onMessage) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.msg {
		h.do()
	}
	return nil
}

func (h onMessage) Enabled(context.Context, slog.Level) bool { return true }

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
		err := start()
		if err == nil || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	productionEnv(t, db.Runtime)
	if err := start(); err != nil {
		t.Errorf("the runtime role: %v", err)
	}
	productionEnv(t, db.Super)
	t.Setenv("MATURA_ENV", "development")
	if err := start(); err != nil {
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
		err := start()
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
	if err := start(); err != nil {
		t.Fatalf("serving a migrated database without the owner URL: %v", err)
	}
	// a newer release has migrated further: this one keeps serving during the rollout
	exec(t, db.Owner, `INSERT INTO schema_migrations (name) VALUES ('migrations/9999_later.sql')`)
	if err := start(); err != nil {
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
	if err := start(); err != nil {
		t.Fatalf("migrating at start-up: %v", err)
	}
}

func TestWorkerDatabaseURL(t *testing.T) {
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	t.Setenv("MATURA_WORKER_DATABASE_URL", db.Runtime+"&application_name=matura-locks")
	if err := start(); err != nil {
		t.Fatalf("a separate worker URL: %v", err)
	}
	for name, url := range map[string]string{
		"unreachable": "postgres://x:y@127.0.0.1:1/none", "a superuser": db.Super,
	} {
		t.Setenv("MATURA_WORKER_DATABASE_URL", url)
		if err := start(); err == nil || !strings.Contains(err.Error(), "MATURA_WORKER_DATABASE_URL") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// capture records the addresses maturad logs that it listens on.
type capture struct {
	slog.Handler
	addr chan string
}

func (h capture) Enabled(context.Context, slog.Level) bool { return true }

func (h capture) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "maturad listening" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "addr" {
				h.addr <- a.Value.String()
			}
			return true
		})
	}
	return nil
}

func TestShutdownFailsReadinessBeforeItStopsServing(t *testing.T) {
	db := testdb.NewURLs(t, true)
	productionEnv(t, db.Runtime)
	const delay = 2 * time.Second
	t.Setenv("MATURA_SHUTDOWN_DELAY", delay.String())
	ctx, terminate := context.WithCancel(context.Background())
	defer terminate()
	h := capture{slog.NewTextHandler(io.Discard, nil), make(chan string, 1)}
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(h)) }()
	var base string
	select {
	case addr := <-h.addr:
		base = "http://" + addr
	case err := <-done:
		t.Fatalf("did not start: %v", err)
	}
	// a new connection each time, as a load balancer's later requests could be
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	status := func(path string) int {
		t.Helper()
		res, err := client.Get(base + path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := status("/healthz/ready"); got != http.StatusNoContent {
		t.Fatalf("ready: %d", got)
	}
	terminated := time.Now()
	terminate() // SIGTERM
	for status("/healthz/ready") != http.StatusServiceUnavailable {
		if time.Since(terminated) > delay/2 {
			t.Fatal("readiness did not fail")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if live, other := status("/healthz/live"), status("/v1/me"); live != http.StatusNoContent || other != http.StatusUnauthorized {
		t.Fatalf("while draining: live %d, /v1/me %d", live, other)
	}
	select {
	case err := <-done:
		if err != nil || time.Since(terminated) < delay {
			t.Fatalf("stopped after %v: %v", time.Since(terminated), err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("did not stop")
	}
	if _, err := client.Get(base + "/healthz/live"); err == nil {
		t.Fatal("still listening")
	}
}

func TestAMetricsListenerThatCannotOpenIsFatal(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	productionEnv(t, testdb.NewURLs(t, true).Runtime)
	t.Setenv("MATURA_METRICS_ADDR", taken.Addr().String())
	if err := start(); err == nil || !strings.Contains(err.Error(), "MATURA_METRICS_ADDR") {
		t.Fatalf("a taken metrics address: %v", err)
	}
	t.Setenv("MATURA_METRICS_ADDR", "127.0.0.1:0")
	if err := start(); err != nil {
		t.Fatalf("a free metrics address: %v", err)
	}
}

func TestVersionNeedsNoConfiguration(t *testing.T) {
	t.Setenv("MATURA_DATABASE_URL", "")
	for _, arg := range []string{"version", "--version"} {
		if err := command(context.Background(), slog.New(slog.DiscardHandler), []string{arg}); err != nil {
			t.Errorf("%s: %v", arg, err)
		}
	}
}

// TestStartWarnsAboutSecretsNoKeyOpens: after a key switch that left the earlier key out, maturad says so; with it
// configured as a previous key, it says it is still needed.
func TestStartWarnsAboutSecretsNoKeyOpens(t *testing.T) {
	db := testdb.NewURLs(t, true)
	pool, err := store.Open(context.Background(), db.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	local := func(b byte) *secrets.Local {
		l, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	was, now := local(1), local(2)
	if _, err := st.CreateDBServer(context.Background(), store.Scope{Operator: true}, secrets.NewRing(was),
		store.NewDBServer{Name: "pg", Host: "db.example.test", Port: 5432, AdminUser: "admin", AdminPassword: "pw",
			SSLMode: "disable"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		ring *secrets.Ring
		want []string
	}{
		{secrets.NewRing(now), []string{"level=WARN", "cannot be opened", was.ID()}},
		{secrets.NewRing(now, was), []string{"level=INFO", "still need a previous key", was.ID()}},
	} {
		var out bytes.Buffer
		checkStoredKeys(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), st, c.ring)
		for _, w := range c.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("log lacks %q: %s", w, out.String())
			}
		}
	}
}

// TestProductionWithoutTheInternalTokenWarns: Keycloak's extension can ask nothing then, and says only that sign-in is
// unavailable.
func TestProductionWithoutTheInternalTokenWarns(t *testing.T) {
	url := testdb.NewURLs(t, true).Runtime
	warned := func(env map[string]string) (n int) {
		t.Helper()
		productionEnv(t, url)
		for k, v := range env {
			t.Setenv(k, v)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		h := onMessage{slog.NewTextHandler(io.Discard, nil), "maturad listening", cancel}
		log := slog.New(onPrefix{h, "MATURA_INTERNAL_TOKEN is not set", func() { n++ }})
		if err := run(ctx, log); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := warned(map[string]string{"MATURA_INTERNAL_TOKEN": ""}); n != 1 {
		t.Errorf("without the token: %d warnings", n)
	}
	if n := warned(map[string]string{"MATURA_INTERNAL_TOKEN": testInternalToken}); n != 0 {
		t.Errorf("with the token: %d warnings", n)
	}
	if n := warned(map[string]string{"MATURA_INTERNAL_TOKEN": "", "MATURA_ENV": "development"}); n != 0 {
		t.Errorf("in development: %d warnings", n)
	}
}

// onPrefix calls do when a line that starts with prefix is logged, and passes every line on.
type onPrefix struct {
	onMessage
	prefix string
	seen   func()
}

func (h onPrefix) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, h.prefix) {
		h.seen()
	}
	return h.onMessage.Handle(ctx, r)
}
