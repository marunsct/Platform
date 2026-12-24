// SPDX-License-Identifier: Apache-2.0

package maturapg

import (
	"context"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
)

// ApplyInTx returns what a matura.WebhookHandler does with an event when the contract tables are in one database:
// apply it and run the contract's hooks, in one transaction.
func ApplyInTx(contract *Contract, db TxBeginner) func(context.Context, *matura.Event) error {
	return func(ctx context.Context, e *matura.Event) error {
		return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			_, err := contract.Apply(ctx, tx, e)
			return err
		})
	}
}

// NewWebhookHandler returns the receiver of Matura's signed events (matura.WebhookHandler) for one signing secret and
// the contract tables of one database. It panics when the secret is empty.
func NewWebhookHandler(secret string, contract *Contract, db TxBeginner) *matura.WebhookHandler {
	return matura.NewWebhookHandler(secret, ApplyInTx(contract, db))
}

// NewTenantWebhookHandler returns a receiver for contract tables in every tenant's storage: each event goes to the
// storage of the tenant it is about (TenantSync.Apply). A storage that cannot be written is still answered 204, and
// logged: TenantSync.CatchUp brings it up to date. It panics when the secret is empty.
func NewTenantWebhookHandler(secret string, tenants *TenantSync) *matura.WebhookHandler {
	return matura.NewWebhookHandler(secret, func(ctx context.Context, e *matura.Event) error {
		report, err := tenants.Apply(ctx, e)
		if err != nil {
			return err
		}
		for _, behind := range []map[string]string{report.Waiting, report.Failed} {
			for tenant, why := range behind {
				tenants.log().Warn("matura: event left to the next catch-up", "event", e.ID, "tenant", tenant,
					"reason", why)
			}
		}
		return nil
	})
}
