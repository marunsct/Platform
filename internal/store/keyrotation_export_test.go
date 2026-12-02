// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// MigrateBefore applies the migrations whose file names sort before the given one, and grants the runtime role as
// Migrate does: the database an earlier release left.
func MigrateBefore(ctx context.Context, conn *pgx.Conn, runtimeRole, before string) error {
	return applyMigrations(ctx, conn, runtimeRole, before)
}

// SealedColumnNames are the columns rewrapping and the key status cover.
func SealedColumnNames() (out []string) {
	for _, c := range sealedColumns {
		out = append(out, c.table+"."+c.column)
	}
	return out
}
