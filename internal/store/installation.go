// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// OperatorSecondFactorDefault is the installation's default for MATURA_OPERATOR_SECOND_FACTOR, decided by the
// migration that added it: "required" for an installation new then, "off" for one people had signed in to.
func (s *Store) OperatorSecondFactorDefault(ctx context.Context) (string, error) {
	var out string
	err := s.tx(ctx, Scope{}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT value FROM installation_default
			WHERE name = 'operator_second_factor'`).Scan(&out))
	})
	return out, err
}
