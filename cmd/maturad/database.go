// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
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
