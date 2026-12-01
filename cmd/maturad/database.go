// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/store"
)

// migrate applies the pending migrations as the owner role and grants the runtime role its privileges.
func migrate(ctx context.Context, log *slog.Logger, m config.MigrationSettings) error {
	conn, err := pgx.Connect(ctx, m.DatabaseURL)
	if err != nil {
		return fmt.Errorf("MATURA_MIGRATE_DATABASE_URL: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := store.Migrate(ctx, conn, m.RuntimeRole, store.LockTimeout(m.LockTimeout)); err != nil {
		return err
	}
	log.Info("migrations applied")
	return nil
}

// breakingPending is the status of `maturad migrate --check` when a pending migration breaks older binaries.
const breakingPending exitStatus = 2

// migrateCheck says what `maturad migrate` would apply, and changes nothing. It ends with status 0 when replicas of
// the version that is serving can keep serving while the migrations are applied (also when none are pending), and 2
// when a pending one breaks them: stop them first. Anything that keeps it from knowing is an error (status 1).
func migrateCheck(ctx context.Context, out io.Writer, m config.MigrationSettings) error {
	conn, err := pgx.Connect(ctx, m.DatabaseURL)
	if err != nil {
		return fmt.Errorf("MATURA_MIGRATE_DATABASE_URL: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	pending, fresh, err := store.PendingMigrations(ctx, conn)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		_, err := fmt.Fprintln(out, "No migrations are pending.")
		return err
	}
	breaking := 0
	for _, p := range pending {
		note := ""
		if p.BreaksOlderBinaries {
			note, breaking = "  breaks older binaries", breaking+1
		}
		fmt.Fprintf(out, "pending  %s%s\n", p.Name, note)
	}
	switch {
	case fresh:
		_, err = fmt.Fprintf(out, "%d migrations are pending on a database that has none: nothing serves it yet.\n",
			len(pending))
		return err
	case breaking == 0:
		_, err = fmt.Fprintf(out, "%d migrations are pending; none says that it breaks older binaries: a rolling "+
			"upgrade may keep them serving.\n", len(pending))
		return err
	}
	fmt.Fprintf(out, "%d migrations are pending, %d of them break older binaries: stop every maturad before "+
		"migrating (docs/guide/upgrade.md).\n", len(pending), breaking)
	return breakingPending
}

// openLockPool connects the direct (unpooled) connections the background loops hold their locks on. It fails at
// once when they cannot be used: otherwise no loop would ever run.
func openLockPool(ctx context.Context, cfg config.Config, log *slog.Logger) (*pgxpool.Pool, error) {
	pool, err := store.Open(ctx, cfg.WorkerDatabaseURL)
	if err == nil {
		if err = pool.Ping(ctx); err == nil {
			err = checkRuntimeRole(ctx, cfg, pool, "MATURA_WORKER_DATABASE_URL", log)
		}
		if err != nil {
			pool.Close()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("MATURA_WORKER_DATABASE_URL: %w", err)
	}
	return pool, nil
}

// checkRuntimeRole refuses, outside development, a database role that row-level security does not bind: a
// superuser, a BYPASSRLS role or the tables' owner (the migration URL reused). setting names the URL's variable.
func checkRuntimeRole(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, setting string, log *slog.Logger) error {
	problem, err := store.RuntimeRoleProblem(ctx, pool)
	if err == nil && problem == "" {
		return nil
	}
	if cfg.Env == "development" {
		if err != nil {
			log.Warn("could not check the database role", "setting", setting, "err", err)
		} else {
			log.Warn(problem+"; maturad refuses to start like this outside development", "setting", setting)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", setting, err)
	}
	return fmt.Errorf("refusing to start: %s: %s; connect as the runtime role (LOGIN NOSUPERUSER NOBYPASSRLS, "+
		"not the owner that runs migrations)", setting, problem)
}
