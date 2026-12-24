// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// SignupLinkUses is how many people the link with this code lets join in all, which how many it takes an hour follows;
// ErrSignupClosed when the code lets nobody join now.
func (s *Store) SignupLinkUses(ctx context.Context, code string) (int, error) {
	tenantID, err := s.signupLinkByCode(ctx, code)
	if err != nil {
		return 0, err
	}
	var uses int
	err = s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		l, _, err := usableLinkByCode(ctx, tx, tenantID, code, false)
		uses = l.MaxUses
		return err
	})
	return uses, err
}
