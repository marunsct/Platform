// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/ids"
)

// TestMigrationsAddConstraintsWithoutScanning checks the locking rule in CONTRIBUTING.md from migration 0016 on: a
// constraint added to an existing table is NOT VALID, and is validated in another file (each file is one transaction,
// so validating in the same one would keep the exclusive lock for the whole scan).
func TestMigrationsAddConstraintsWithoutScanning(t *testing.T) {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	comment := regexp.MustCompile(`--[^\n]*`)
	for _, name := range names {
		if name < "migrations/0016" {
			continue
		}
		raw, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		sql := strings.ToUpper(comment.ReplaceAllString(string(raw), ""))
		added := false
		for _, stmt := range strings.Split(sql, ";") {
			if !strings.Contains(stmt, "ALTER TABLE") || !strings.Contains(stmt, "ADD CONSTRAINT") {
				continue
			}
			added = true
			if !strings.Contains(stmt, "NOT VALID") {
				t.Errorf("%s adds a constraint without NOT VALID:%s", name, stmt)
			}
		}
		if added && strings.Contains(sql, "VALIDATE CONSTRAINT") {
			t.Errorf("%s validates a constraint in the transaction that adds it", name)
		}
	}
}

// scratchDatabase makes an empty database on the test server and returns how to connect to it.
func scratchDatabase(t *testing.T) func() *pgx.Conn {
	t.Helper()
	admin := os.Getenv("MATURA_TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("MATURA_TEST_DATABASE_URL is not set; run: eval \"$(scripts/test-postgres.sh)\"")
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	db := "matura_migrate_" + strings.ReplaceAll(ids.New().String(), "-", "")[12:]
	dial := func(raw string) *pgx.Conn {
		t.Helper()
		c, err := pgx.Connect(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(context.Background()) })
		return c
	}
	server := dial(admin)
	if _, err := server.Exec(context.Background(), "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err == nil {
			defer c.Close(context.Background())
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)")
		}
	})
	u.Path = "/" + db
	return func() *pgx.Conn { return dial(u.String()) }
}

// TestMigrationsGiveWayToALock: a migration that needs a lock another session holds does not leave the application's
// statements queued behind it: it gives up after the lock timeout, tries again, and in the end names the session that
// is in the way. Once that has gone the same file applies.
func TestMigrationsGiveWayToALock(t *testing.T) {
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	exec := func(c *pgx.Conn, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	migrating, holder, app := connect(), connect(), connect()
	exec(migrating, `CREATE TABLE schema_migrations (name text PRIMARY KEY, applied_at timestamptz DEFAULT now());
		CREATE TABLE tenant (id int)`)
	exec(holder, `SET application_name = 'nightly-dump'`)
	exec(holder, `BEGIN; LOCK TABLE tenant IN ACCESS SHARE MODE`)

	const timeout = 200 * time.Millisecond
	o := newMigrateOptions([]MigrateOption{LockTimeout(timeout)})
	o.pauses = []time.Duration{300 * time.Millisecond, 300 * time.Millisecond}
	const file = `ALTER TABLE tenant ADD COLUMN added text`
	result := make(chan error, 1)
	started := time.Now()
	go func() { result <- applyFile(ctx, migrating, "9999_test.sql", file, o) }()

	// the application reads the table throughout, never for longer than about the timeout
	var err error
	var slowest time.Duration
	reads := 0
	for done := false; !done; {
		select {
		case err = <-result:
			done = true
		case <-time.After(20 * time.Millisecond):
			bounded, stop := context.WithTimeout(ctx, 10*time.Second)
			begin := time.Now()
			if _, qerr := app.Exec(bounded, `SELECT count(*) FROM tenant`); qerr != nil {
				t.Fatalf("a read while the migration waited: %v", qerr)
			}
			stop()
			slowest = max(slowest, time.Since(begin))
			reads++
		}
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "55P03" {
		t.Fatalf("the migration: %v, want a lock timeout", err)
	}
	for _, want := range []string{"3 attempts", "nightly-dump", "idle in transaction"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q: %v", want, err)
		}
	}
	if took := time.Since(started); took < 3*timeout+600*time.Millisecond {
		t.Errorf("it gave up after %s: not three attempts with their pauses", took)
	}
	if reads == 0 || slowest > timeout+2*time.Second {
		t.Errorf("%d reads, the slowest took %s", reads, slowest)
	}

	// the holder ends during a pause: a later attempt applies the file, once
	o.pauses = []time.Duration{200 * time.Millisecond, 200 * time.Millisecond, 200 * time.Millisecond, time.Second}
	go func() { result <- applyFile(ctx, migrating, "9999_test.sql", file, o) }()
	time.Sleep(timeout + 100*time.Millisecond)
	exec(holder, `COMMIT`)
	if err := <-result; err != nil {
		t.Fatalf("after the lock was released: %v", err)
	}
	var applied int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("recorded %d times: %v", applied, err)
	}
}

// TestMigrationsBelowTheNewestApply: a file numbered below the newest one a database has is still applied. Migrations
// 0072 to 0074 were added after 0090 had shipped (docs/review/2026-11-30-portals-roles-linking.md): a database migrated
// by the version before them has 0090 and not them, and Migrate must apply them, once, rather than stop at the newest.
func TestMigrationsBelowTheNewestApply(t *testing.T) {
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := connect()
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	held := []string{"migrations/0072_tenant_portal.sql", "migrations/0073_role_collections.sql",
		"migrations/0074_user_identity.sql"}
	if !slices.Contains(names, "migrations/0090_assistant_message_origin.sql") {
		t.Fatal("0090 is gone: this test no longer describes a database of the version before 0072 to 0074")
	}
	// the version before: every file up to 0090 but those three, in name order
	if err := applyMigrations(ctx, c, "", held[0][len("migrations/"):]); err != nil {
		t.Fatal(err)
	}
	o := newMigrateOptions(nil)
	for _, name := range names {
		if name <= held[len(held)-1] || name > "migrations/0090_assistant_message_origin.sql" {
			continue // applied above, held back, or later than that version
		}
		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := applyFile(ctx, c, name, string(sql), o); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	applied := func() (out []string) {
		t.Helper()
		rows, err := c.Query(ctx, `SELECT name FROM schema_migrations ORDER BY name`)
		if err == nil {
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := applied()
	if before[len(before)-1] < "migrations/0090" || slices.ContainsFunc(held, func(h string) bool { return slices.Contains(before, h) }) {
		t.Fatalf("the starting database is not the one described: %v", before)
	}

	if err := Migrate(ctx, c, ""); err != nil {
		t.Fatalf("migrating a database at 0090: %v", err)
	}
	after := applied()
	for _, h := range held {
		if !slices.Contains(after, h) {
			t.Errorf("%s was not applied to a database at 0090", h)
		}
	}
	if len(after) != len(names) {
		t.Errorf("%d migrations recorded, %d files", len(after), len(names))
	}
	for _, table := range []string{"tenant_portal", "role_collection", "role_collection_item",
		"role_collection_assignment", "role_collection_grant", "user_identity"} {
		var found bool
		if err := c.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&found); err != nil || !found {
			t.Errorf("table %s: %v %v", table, found, err)
		}
	}
	// and a second run changes nothing
	if err := Migrate(ctx, c, ""); err != nil {
		t.Fatal(err)
	}
	if again := applied(); len(again) != len(after) {
		t.Errorf("a second run recorded %d migrations, the first %d", len(again), len(after))
	}
}

// TestMigrationLockTimeoutSettings: the default is ten seconds, and zero waits for as long as it takes, whatever the
// server's own setting.
func TestMigrationLockTimeoutSettings(t *testing.T) {
	if o := newMigrateOptions(nil); o.lockTimeout != 10*time.Second || len(o.pauses) != 5 {
		t.Errorf("defaults: %+v", o)
	}
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := connect()
	if _, err := c.Exec(ctx, `CREATE TABLE schema_migrations (name text PRIMARY KEY); SET lock_timeout = '1ms'`); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"0": "0", "7s": "7s"} {
		d, _ := time.ParseDuration(name)
		if err := applyFile(ctx, c, name, `CREATE TABLE seen_`+want+` AS SELECT current_setting('lock_timeout') AS v`,
			newMigrateOptions([]MigrateOption{LockTimeout(d)})); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := c.QueryRow(ctx, `SELECT v FROM seen_`+want).Scan(&got); err != nil || got != want {
			t.Errorf("lock_timeout %s in the migration is %q (%v)", name, got, err)
		}
	}
}

// TestASecondMigrationWaits: while another migration holds the advisory lock, Migrate asks for it rather than waiting
// inside Postgres, and ends with its context.
func TestASecondMigrationWaits(t *testing.T) {
	connect := scratchDatabase(t)
	first, second := connect(), connect()
	if _, err := first.Exec(context.Background(), `SELECT pg_advisory_lock(7351001)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- Migrate(ctx, second, "") }()
	time.Sleep(1500 * time.Millisecond)
	var waiting int
	if err := first.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil || waiting != 0 {
		t.Errorf("%d sessions wait inside Postgres (%v)", waiting, err)
	}
	if err := <-result; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("migrate while another runs: %v", err)
	}
}
