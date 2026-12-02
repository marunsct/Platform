// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// What only an organisation's owners decide is checked here, in the transaction that makes the change, so that no
// route to a change can leave the check out and nothing changes between the check and the change.

// OwnerOnlyError refuses someone who is not an owner of the organisation a change that only its owners make.
type OwnerOnlyError struct{ Msg string }

func (e *OwnerOnlyError) Error() string { return e.Msg }

func ownerOnly(what string) error {
	return &OwnerOnlyError{Msg: fmt.Sprintf("only the organisation's owners %s", what)}
}

// requireOwner refuses with ownerOnly(what) unless the scope is an operator's or its user is an active owner of the
// tenant. Membership changes take lockTenant: hold it where the answer must stay true until commit.
func requireOwner(ctx context.Context, tx pgx.Tx, sc Scope, tenantID uuid.UUID, what string) error {
	if sc.Operator {
		return nil
	}
	m, err := getMember(ctx, tx, tenantID, sc.UserID, false)
	if errors.Is(err, ErrNotFound) || err == nil && (m.TenantRole != "owner" || m.Status != "active") {
		return ownerOnly(what)
	}
	return err
}
