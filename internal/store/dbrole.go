// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// querier is the part of a connection or pool the start-up checks need.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// RuntimeRoleProblem says why row-level security would not bind the role db is connected as, which would remove
// tenant isolation (technical specification §9); it returns "" when the role is bound by it. A role fails when it
// is, or can become, a superuser or a BYPASSRLS role, or the owner of a table with row-level security (an owner can
// switch the protection off).
func RuntimeRoleProblem(ctx context.Context, db querier) (string, error) {
	var role string
	var super, bypass, canSuper, canBypass, owns bool
	err := db.QueryRow(ctx, `SELECT current_user::text, me.rolsuper, me.rolbypassrls,
			EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolsuper AND pg_has_role(current_user, r.oid, 'MEMBER')),
			EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolbypassrls AND pg_has_role(current_user, r.oid, 'MEMBER')),
			EXISTS (SELECT 1 FROM pg_class c WHERE c.relrowsecurity AND c.relnamespace = to_regnamespace('public')
				AND pg_has_role(current_user, c.relowner, 'MEMBER'))
		FROM pg_roles me WHERE me.rolname = current_user`).Scan(&role, &super, &bypass, &canSuper, &canBypass, &owns)
	if err != nil {
		return "", fmt.Errorf("checking the database role: %w", err)
	}
	why := ""
	switch {
	case super:
		why = "is a superuser"
	case bypass:
		why = "has BYPASSRLS"
	case canSuper:
		why = "is a member of a superuser role"
	case canBypass:
		why = "is a member of a role with BYPASSRLS"
	case owns:
		why = "owns, or is a member of the owner of, tables protected by row-level security"
	default:
		return "", nil
	}
	return fmt.Sprintf("database role %q %s, so row-level security does not isolate tenants", role, why), nil
}

// RuntimeRoleProblem is RuntimeRoleProblem for the store's own role.
func (s *Store) RuntimeRoleProblem(ctx context.Context) (string, error) {
	return RuntimeRoleProblem(ctx, s.pool)
}
