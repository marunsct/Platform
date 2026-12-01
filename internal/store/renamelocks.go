// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A role rename writes rows of many tenants and their audit chains in one transaction. A tenant's own changes lock
// those in other orders (a member removal holds the tenant and its audit chain and then wants its grants), so no
// order the rename could take them in is safe. Instead it never queues for them: it takes each without waiting, and
// when one stays busy it rolls back, which lets whoever holds it finish, and starts again. A transaction that never
// waits cannot be part of a deadlock.

const (
	lockPatience   = 200 * time.Millisecond // how long a rename retries one lock before it lets go of the others
	renameAttempts = 20
)

var errLockBusy = errors.New("a row the change needs is locked")

// retryBusy runs change, a whole transaction, again while it reports errLockBusy.
func retryBusy(ctx context.Context, change func() error) error {
	for attempt := 1; ; attempt++ {
		err := change()
		if !errors.Is(err, errLockBusy) {
			return err
		}
		if attempt == renameAttempts {
			return fmt.Errorf("%w: the role's grants are being changed; retry shortly", ErrConflict)
		}
		// growing and uneven, so that two renames do not keep meeting
		pause := time.Duration(attempt) * (10*time.Millisecond + rand.N(20*time.Millisecond))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// lockNow runs a locking SELECT with NOWAIT until it gets every row, or returns errLockBusy.
func lockNow(ctx context.Context, tx pgx.Tx, query string, args ...any) error {
	for start := time.Now(); ; {
		// in a savepoint: a refused lock would otherwise abort the transaction
		err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, query+` NOWAIT`, args...)
			return err
		})
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55P03" { // lock_not_available
			return err
		}
		if time.Since(start) > lockPatience {
			return errLockBusy
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// lockRenamedRows locks every row that renaming the app's role from one name to the other will write, or check as a
// foreign key, and returns the tenants concerned. The role itself is already locked, so no new row can name it.
func lockRenamedRows(ctx context.Context, tx pgx.Tx, app App, from, to string) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT tenant_id FROM role_grant WHERE app_id = $1 AND role = $2
		UNION SELECT tenant_id FROM scim_group_mapping WHERE app_id = $1 AND role IN ($2, $3)
		UNION SELECT tenant_id FROM role_collection_item WHERE app_id = $1 AND role = $2
		UNION SELECT tenant_id FROM invitation WHERE state IN ('pending', 'expired')
			AND app_roles @> jsonb_build_array(jsonb_build_object('app', $4::text, 'role', $2::text))
		ORDER BY 1`, app.ID, from, to, app.Slug)
	if err != nil {
		return nil, err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	for _, l := range []struct {
		query string
		args  []any
	}{
		{`SELECT 1 FROM app WHERE id = $1 FOR KEY SHARE`, []any{app.ID}},
		{`SELECT 1 FROM tenant WHERE id = ANY($1) FOR KEY SHARE`, []any{tenants}},
		{`SELECT 1 FROM workspace WHERE (tenant_id, id) IN (SELECT tenant_id, workspace_id FROM role_grant
			WHERE app_id = $1 AND role = $2) FOR KEY SHARE`, []any{app.ID, from}},
		{`SELECT 1 FROM role_grant WHERE app_id = $1 AND role = $2 FOR UPDATE`, []any{app.ID, from}},
		{`SELECT 1 FROM scim_group_mapping WHERE app_id = $1 AND role IN ($2, $3) FOR UPDATE`, []any{app.ID, from, to}},
		// a collection's items follow the rename (ON UPDATE CASCADE), and their workspaces are checked as keys
		{`SELECT 1 FROM workspace WHERE (tenant_id, id) IN (SELECT tenant_id, workspace_id FROM role_collection_item
			WHERE app_id = $1 AND role = $2) FOR KEY SHARE`, []any{app.ID, from}},
		{`SELECT 1 FROM role_collection_item WHERE app_id = $1 AND role = $2 FOR UPDATE`, []any{app.ID, from}},
		{`SELECT 1 FROM invitation i WHERE ` + invitationNames + ` FOR UPDATE`, []any{app.Slug, from}},
	} {
		if err := lockNow(ctx, tx, l.query, l.args...); err != nil {
			return nil, err
		}
	}
	return tenants, nil
}

// lockRenameChains locks the installation's audit chain and those of the tenants the rename will record in. One at a
// time, so that a busy tenant does not undo the others.
func lockRenameChains(ctx context.Context, tx pgx.Tx, tenants []uuid.UUID) error {
	for _, chain := range append([]uuid.UUID{uuid.Nil}, tenants...) {
		if err := lockNow(ctx, tx, `SELECT 1 FROM audit_chain WHERE chain = $1 FOR UPDATE`, chain); err != nil {
			return err
		}
	}
	return nil
}
