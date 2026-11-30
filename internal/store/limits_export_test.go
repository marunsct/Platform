// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// InTx runs fn in a transaction of the store, scoped and bounded as its own are.
func (s *Store) InTx(ctx context.Context, sc Scope, fn func(pgx.Tx) error) error {
	return s.tx(ctx, sc, fn)
}
