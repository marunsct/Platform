// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"weak"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrRuntimeRole: the database role is one that row-level security does not bind, so in shared mode it reads and writes
// every tenant's rows.
var ErrRuntimeRole = errors.New("matura: row-level security does not bind this database role")

// CheckRuntimeRole returns an error wrapping ErrRuntimeRole when db's role is a superuser, has BYPASSRLS, or owns
// matura_tenant (itself or as a member of the owner). Shared mode needs two roles: the owner of the tables for
// migrations, the webhook handler and Sync, and another, which this checks, for the app's requests.
func CheckRuntimeRole(ctx context.Context, db Executor) error {
	var role string
	var super, bypass, owner bool
	err := db.QueryRow(ctx, `SELECT current_user::text, r.rolsuper, r.rolbypassrls,
		coalesce((SELECT pg_has_role(current_user, c.relowner, 'USAGE') FROM pg_class c
			WHERE c.oid = to_regclass('matura_tenant')), false)
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(&role, &super, &bypass, &owner)
	if err != nil {
		return err
	}
	why := ""
	switch {
	case super:
		why = "is a superuser"
	case bypass:
		why = "has BYPASSRLS"
	case owner:
		why = "owns matura_tenant"
	default:
		return nil
	}
	return fmt.Errorf("%w: %q %s; connect the app as a role that owns no tables", ErrRuntimeRole, role, why)
}

// checkedPools holds the pools whose role was checked, or need not be. The keys do not keep a pool alive.
var checkedPools sync.Map // weak.Pointer[pgxpool.Pool] -> struct{}

// AllowOwnerRole turns off the check WithTenant makes of a pool's role, for an app that filters every query by tenant
// itself and connects as the owner of its tables on purpose.
func AllowOwnerRole(pool *pgxpool.Pool) { checkedPools.Store(weak.Make(pool), struct{}{}) }

// checkRoleOnce checks the role of a pool that serves shared tenants once, and logs an error when row-level security
// does not bind it. It refuses nothing. Call it after a transaction that succeeded, when the pool is known to connect,
// and without holding a connection of the pool.
func checkRoleOnce(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	key := weak.Make(pool)
	if _, done := checkedPools.LoadOrStore(key, struct{}{}); done {
		return
	}
	switch err := CheckRuntimeRole(ctx, pool); {
	case errors.Is(err, ErrRuntimeRole):
		log.Error("matura: tenants are not kept apart by row-level security", "err", err)
	case err != nil: // not known: the next transaction asks again
		checkedPools.Delete(key)
	}
}
