// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/google/uuid"
)

// LockSSOSetup keeps every other request, on any replica, from connecting the tenant's identity provider until
// release is called, so that what a request does at Keycloak and what it stores belong together. It does not wait:
// while another request holds the lock the answer is ErrConflict. The lock goes with its database session, so a
// process that stops lets go of it.
func (s *Store) LockSSOSetup(ctx context.Context, tenantID uuid.UUID) (release func(), err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	release = func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }
	var ok bool
	if err = s.setLimits(ctx, tx); err == nil {
		err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(7351042, hashtext($1))`, tenantID.String()).Scan(&ok)
	}
	if err == nil && !ok {
		err = conflictf("another request is connecting this tenant's identity provider")
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}
