// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// JoinForTest runs grantOnJoin for a member, under the tenant's lock, as a join path of work package B2 will.
func (s *Store) JoinForTest(ctx context.Context, tenantID, userID uuid.UUID, j Join) error {
	return s.tx(ctx, Scope{Operator: true}.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		return grantOnJoin(ctx, tx, tenantID, userID, j)
	})
}

// ProvisionForTest makes members known to the tenant's directory (scim_user rows), so that they can be put in
// directory groups.
func (s *Store) ProvisionForTest(ctx context.Context, tenantID uuid.UUID, users ...uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true}.InTenant(tenantID), func(tx pgx.Tx) error {
		for _, u := range users {
			if _, err := tx.Exec(ctx, `INSERT INTO scim_user (tenant_id, user_id, user_name, email, version)
				VALUES ($1, $2, $3, $3 || '@dir.test', 1)`, tenantID, u, u.String()); err != nil {
				return err
			}
		}
		return nil
	})
}

// CheckJoinForTest runs checkJoinCollections and collectionIDsByName, as invitations and sign-up links of work package
// B2 will.
func (s *Store) CheckJoinForTest(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID, names []string, signup bool) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := checkJoinCollections(ctx, tx, tenantID, ids, signup); err != nil {
			return err
		}
		var err error
		out, err = collectionIDsByName(ctx, tx, tenantID, names)
		return err
	})
	return out, err
}
