// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// CheckSchema fails when the database lacks a migration this build needs. A database that is ahead, as during a
// rolling upgrade, passes. It needs only SELECT on schema_migrations, which Migrate grants the runtime role.
func (s *Store) CheckSchema(ctx context.Context) error {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	rows, err := s.pool.Query(ctx, `SELECT name FROM schema_migrations`)
	var applied []string
	if err == nil {
		applied, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg) && pg.Code == "42P01": // no such table: nothing was ever migrated
		return fmt.Errorf("%w: it has no migrations yet", ErrSchemaBehind)
	case errors.As(err, &pg) && pg.Code == "42501": // migrated by a version that did not grant read access
		return fmt.Errorf("%w: the runtime role cannot read schema_migrations", ErrSchemaBehind)
	case err != nil:
		return fmt.Errorf("reading the schema version: %w", err)
	}
	var missing []string
	for _, n := range names {
		if !slices.Contains(applied, n) {
			missing = append(missing, strings.TrimPrefix(n, "migrations/"))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %d migrations are not applied, from %s", ErrSchemaBehind, len(missing), missing[0])
	}
	return nil
}

// ErrSchemaBehind means the database needs `maturad migrate` before this build can serve.
var ErrSchemaBehind = errors.New("the database schema is behind this version of maturad")

// Migrate applies pending migrations in file-name order, each in its own transaction, under an advisory lock so
// several maturad replicas starting together do not race. It then grants the runtime role access to every table,
// so tables added by later migrations are covered too, and takes back what a restored database has open again.
//
// No migration waits for a lock longer than the lock timeout (LockTimeout): while one waits, every new statement on
// that table queues behind it. It gives way, pauses and tries the file again, and in the end fails naming the sessions
// that held the lock.
func Migrate(ctx context.Context, conn *pgx.Conn, runtimeRole string, options ...MigrateOption) error {
	return applyMigrations(ctx, conn, runtimeRole, "", options...)
}

// MigrateOption changes how Migrate runs.
type MigrateOption func(*migrateOptions)

type migrateOptions struct {
	lockTimeout time.Duration   // zero: wait for ever
	pauses      []time.Duration // before each further attempt at a file that timed out on a lock
}

// DefaultMigrateLockTimeout is how long a migration waits for a lock unless told otherwise.
const DefaultMigrateLockTimeout = 10 * time.Second

func newMigrateOptions(options []MigrateOption) migrateOptions {
	o := migrateOptions{lockTimeout: DefaultMigrateLockTimeout, pauses: []time.Duration{5 * time.Second,
		10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second}}
	for _, option := range options {
		option(&o)
	}
	return o
}

// LockTimeout sets how long a migration waits for a lock (MATURA_MIGRATE_LOCK_TIMEOUT); zero waits for ever.
func LockTimeout(d time.Duration) MigrateOption {
	return func(o *migrateOptions) { o.lockTimeout = d }
}

// applyMigrations is Migrate; with before, only the files whose names sort before it are applied (for upgrade tests).
func applyMigrations(ctx context.Context, conn *pgx.Conn, runtimeRole, before string, options ...MigrateOption) error {
	o := newMigrateOptions(options)
	if err := migrationLock(ctx, conn); err != nil {
		return fmt.Errorf("migration lock: %w", err)
	}
	defer conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(7351001)`) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		if before != "" && name >= "migrations/"+before {
			break
		}
		var done bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)`, name).
			Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			return err
		}
		if err := applyFile(ctx, conn, name, string(sql), o); err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	if runtimeRole == "" {
		return nil
	}
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, runtimeRole).
		Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("runtime role %q does not exist; create it (LOGIN, NOBYPASSRLS) before starting maturad", runtimeRole)
	}
	role := pgx.Identifier{runtimeRole}.Sanitize()
	for _, stmt := range []string{
		`GRANT USAGE ON SCHEMA public TO ` + role,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ` + role,
		// read-only: maturad compares it with its own migrations before it serves
		`REVOKE ALL ON schema_migrations FROM ` + role,
		`GRANT SELECT ON schema_migrations TO ` + role,
		// the audit log is append-only (technical specification §13)
		`REVOKE UPDATE, DELETE, TRUNCATE ON audit_event FROM ` + role,
		// retention deletes only through this function, which decides what may go (§14.4). A dump leaves privileges
		// out (scripts/backup.sh), and a restored function is PUBLIC's to execute until this takes it back again
		`REVOKE ALL ON FUNCTION matura_audit_purge(uuid) FROM PUBLIC`,
		`GRANT EXECUTE ON FUNCTION matura_audit_purge(uuid) TO ` + role,
		// the same for the installation chain's (migration 0063; a migration stopped before it has none)
		`DO $$ BEGIN IF to_regprocedure('matura_audit_purge_installation(integer, integer)') IS NOT NULL THEN
			REVOKE ALL ON FUNCTION matura_audit_purge_installation(integer, integer) FROM PUBLIC;
			GRANT EXECUTE ON FUNCTION matura_audit_purge_installation(integer, integer) TO ` + role + `;
		END IF; END $$`,
		`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ` + role,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("granting runtime role: %w", err)
		}
	}
	return nil
}

// migrationLock takes the advisory lock that lets one migration run at a time. It asks again every second rather than
// waiting inside Postgres, so that it says that it waits and ends with ctx.
func migrationLock(ctx context.Context, conn *pgx.Conn) error {
	for waited := 0; ; waited++ {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(7351001)`).Scan(&got); err != nil || got {
			return err
		}
		if waited%30 == 0 {
			slog.Info("waiting for another migration of this database to finish")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// applyFile runs one migration file in a transaction that waits no longer than the lock timeout for a lock, trying
// again after a pause when that ran out.
func applyFile(ctx context.Context, conn *pgx.Conn, name, sql string, o migrateOptions) error {
	var blockers *blockerWatch
	defer func() { blockers.stop() }()
	for attempt := 0; ; attempt++ {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			// set even when zero: a default of the server or the role does not apply to migrations
			if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`,
				fmt.Sprintf("%dms", o.lockTimeout.Milliseconds())); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, name)
			return err
		})
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55P03" { // lock_not_available
			return err
		}
		if attempt >= len(o.pauses) {
			return fmt.Errorf("a lock was not free within %s in any of %d attempts, held by %s: end what holds it (a "+
				"backup, an export, an open transaction) and migrate again: %w", o.lockTimeout, attempt+1,
				blockers.describe(), err)
		}
		slog.Warn("a migration waited too long for a lock and gave way; trying again", "migration", name,
			"attempt", attempt+1, "pause", o.pauses[attempt], "held_by", blockers.describe())
		if blockers == nil { // from the second attempt on, look at who is in the way while it waits
			blockers = watchBlockers(ctx, conn, o.lockTimeout)
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(o.pauses[attempt]):
		}
	}
}

// blockerWatch notes, on a connection of its own, the sessions the migrating one waits for: once its statement has
// timed out nothing says who they were.
type blockerWatch struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	seen string
}

// watchBlockers watches conn's session; it returns a watch that sees nothing when it cannot connect.
func watchBlockers(ctx context.Context, conn *pgx.Conn, lockTimeout time.Duration) *blockerWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &blockerWatch{cancel: cancel, done: make(chan struct{})}
	pid := conn.PgConn().PID()
	// the backend's own number: a pooler in front of the server gives another in the connection's start
	if err := conn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		slog.Warn("the migration's session cannot be watched", "err", err)
	}
	connecting, connected := context.WithTimeout(ctx, 5*time.Second)
	defer connected()
	other, err := pgx.ConnectConfig(connecting, conn.Config())
	if err != nil {
		slog.Warn("who holds the lock cannot be looked up", "err", err)
		close(w.done)
		return w
	}
	every := min(max(lockTimeout/10, 10*time.Millisecond), 500*time.Millisecond)
	go func() {
		defer close(w.done)
		defer other.Close(context.WithoutCancel(ctx))
		for {
			// what another role's session is doing is hidden from an owner that may not read all statistics
			var found *string
			err := other.QueryRow(ctx, `SELECT string_agg(format('pid %s (user %s, application %s, %s, transaction since %s)',
					pid, coalesce(usename::text, '?'), coalesce(nullif(application_name, ''), '?'),
					coalesce(state, 'state hidden'), coalesce(xact_start::text, '?')), '; ' ORDER BY pid)
				FROM pg_stat_activity WHERE pid = ANY (pg_blocking_pids($1))`, int32(pid)).Scan(&found)
			if err == nil && found != nil {
				w.mu.Lock()
				w.seen = *found
				w.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		}
	}()
	return w
}

// describe says who was last seen holding the lock.
func (w *blockerWatch) describe() string {
	if w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.seen != "" {
			return w.seen
		}
	}
	return "sessions not seen yet (look in pg_stat_activity and pg_locks)"
}

func (w *blockerWatch) stop() {
	if w != nil {
		w.cancel()
		<-w.done
	}
}
