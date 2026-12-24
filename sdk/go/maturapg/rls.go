// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	matura "github.com/marunsct/Platform/sdk/go"
)

// TxBeginner starts transactions: *pgxpool.Pool, *pgx.Conn or a pgx.Tx (a savepoint).
type TxBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SetTenant scopes the current transaction to a tenant for row-level security in shared mode:
// set_config('matura.tenant_id', tenantID, true). The setting ends with the transaction.
func SetTenant(ctx context.Context, tx Executor, tenantID string) error {
	if tenantID == "" {
		return matura.ErrNoTenant
	}
	_, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true)`, tenantID)
	return err
}

// WithTenant runs fn in a transaction scoped to the tenant (SetTenant), committing when fn returns nil and rolling
// back otherwise. Connect as a role that owns nothing and has no BYPASSRLS, so the policies apply: the first use of a
// pool checks that and logs an error when it is not so (CheckRuntimeRole; AllowOwnerRole turns it off).
func WithTenant(ctx context.Context, db TxBeginner, tenantID string, fn func(pgx.Tx) error) error {
	if tenantID == "" {
		return matura.ErrNoTenant
	}
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := SetTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		return fn(tx)
	})
	if pool, ok := db.(*pgxpool.Pool); ok && err == nil {
		checkRoleOnce(ctx, pool, slog.Default())
	}
	return err
}

// WithPrincipalTenant is WithTenant for the tenant of the request's principal (see matura.Middleware).
func WithPrincipalTenant(ctx context.Context, db TxBeginner, fn func(pgx.Tx) error) error {
	p, ok := matura.PrincipalFrom(ctx)
	if !ok {
		return matura.ErrNoTenant
	}
	return WithTenant(ctx, db, p.TenantID, fn)
}
