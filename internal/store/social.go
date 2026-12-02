// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// PendingInvitationFor says whether an invitation that can still be accepted waits for exactly this address, in an
// active organisation. It lets a first social sign-in make an account where the realm takes no new accounts (access
// features §2.3). It reads across tenants (operator scope); only the internal API calls it.
func (s *Store) PendingInvitationFor(ctx context.Context, email string) (bool, error) {
	if email == "" {
		return false, nil
	}
	var ok bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invitation i
			JOIN tenant t ON t.id = i.tenant_id AND t.status = 'active'
			WHERE lower(i.email) = lower($1) AND i.state = 'pending' AND i.expires_at > now())`, email).Scan(&ok)
	})
	return ok, err
}
