// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SSOForTest connects a tenant to an identity provider with the alias given, and verifies the domain, without
// Keycloak: what SSOLogin reads.
func (s *Store) SSOForTest(ctx context.Context, tenantID uuid.UUID, alias, domain string) error {
	return s.tx(ctx, Scope{Operator: true}.InTenant(tenantID), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
			VALUES ($1, $2, 'x', now(), 1)`, tenantID, domain); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, version)
			VALUES ($1, $2, 'oidc', $2, 1)`, tenantID, alias)
		return err
	})
}
