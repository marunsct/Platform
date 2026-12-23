// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// maxAppBindingsByState bounds the answer of AppBindingsByState.
const maxAppBindingsByState = 1000

// AppBindingsByState are the calling app's bindings, of every tenant, that are in a state (retiring, for instance): what
// the agent beside the app (`matura data agent`) catches up with after a restart. At most 1,000, oldest change first.
func (s *Store) AppBindingsByState(ctx context.Context, app App, state string) ([]Binding, error) {
	var out []Binding
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+bindingColsWaiting+` FROM binding WHERE app_id = $1 AND state = $2
			ORDER BY updated_at, tenant_id, service LIMIT $3`, app.ID, state, maxAppBindingsByState)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Binding, error) { return scanBindingWaiting(r, s.readyGrace) })
		return err
	})
	return out, err
}
