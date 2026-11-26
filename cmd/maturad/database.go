package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/store"
)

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
