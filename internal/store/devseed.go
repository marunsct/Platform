// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// devSeedLock is the advisory lock of the replica that fills an empty installation (api.SeedDevelopment).
const devSeedLock = 7351099

// WhenEmpty runs fill if the installation holds no organisation, person or app, a deleted one included, and nobody
// else is running it; ran is false otherwise. fill writes in transactions of its own: what it wrote before it failed
// stays, and then the installation is not empty any more.
func (s *Store) WhenEmpty(ctx context.Context, fill func(context.Context) error) (ran bool, err error) {
	err = s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, devSeedLock).Scan(&ran); err != nil || !ran {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM tenant) AND NOT EXISTS (SELECT 1 FROM app_user)
			AND NOT EXISTS (SELECT 1 FROM app)`).Scan(&ran); err != nil || !ran {
			return err
		}
		return fill(ctx)
	})
	return ran, err
}
