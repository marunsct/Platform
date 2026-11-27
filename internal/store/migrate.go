// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"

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
func Migrate(ctx context.Context, conn *pgx.Conn, runtimeRole string) error {
	return applyMigrations(ctx, conn, runtimeRole, "")
}

// applyMigrations is Migrate; with before, only the files whose names sort before it are applied (for upgrade tests).
func applyMigrations(ctx context.Context, conn *pgx.Conn, runtimeRole, before string) error {
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(7351001)`); err != nil {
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
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, name)
			return err
		})
		if err != nil {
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
		`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ` + role,
	} {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("granting runtime role: %w", err)
		}
	}
	return nil
}
