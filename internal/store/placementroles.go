// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The logins of platform-managed bindings follow their tenant (technical specification §7.3, §7.9.3). Only a tenant's
// own login, in schema, database and tenant mode, is changed: shared mode's logins belong to every tenant of the app
// that shares them.

// ErrTenantSuspended refuses credentials for a tenant that is suspended or waiting for deletion.
var ErrTenantSuspended = errors.New("the tenant is suspended")

// loginDisabled is what a tenant's status asks of its own roles. A tenant waiting for deletion is suspended to apps;
// one being deleted can log in again, so that the app can remove its data.
const loginDisabled = `(t.status IN ('suspended', 'pending_deletion'))`

// RoleJob is a tenant's own role that does not match what its tenant asks for.
type RoleJob struct {
	PlacementID uuid.UUID
	TenantID    uuid.UUID
	AppSlug     string
	DBServerID  uuid.UUID
	Kind        string // the engine
	Service     string
	Role        string
	Disabled    bool // whether the role's login should be disabled
	WasDisabled bool
	Limits      json.RawMessage // what the tenant's plan and overrides ask of the role
	SetLimits   bool            // whether they differ from what was applied
	Attempts    int
}

// roleDiffers says of binding p, its tenant t and the tenant's plan pl whether the role is not what they ask for.
const roleDiffers = `(p.manager = 'platform' AND p.mode IN ('schema', 'database', 'tenant') AND p.state <> 'deleted'
	AND p.role_name IS NOT NULL AND p.instance_id IS NOT NULL
	AND (p.access_pending OR p.login_disabled <> ` + loginDisabled + ` OR p.role_limits <> ` + roleLimits + `))`

// The role check looks at a few flagged bindings first, since one that differs is usually among them, and at more in
// each further transaction while none does, up to roleBatchMax.
const (
	roleBatchFirst = 10
	roleBatchMax   = 500
)

// NextRoleJob returns the next role due for a change among the engines named (none: all), or ErrNotFound. Only the
// bindings flagged role_check are read (migration 0056 says what flags them); those found as they should be lose the
// flag.
func (s *Store) NextRoleJob(ctx context.Context, kinds ...string) (RoleJob, error) {
	return s.NextRoleJobElsewhere(ctx, nil, kinds...)
}

// NextRoleJobElsewhere is NextRoleJob leaving out the organisations named, whose storage is being worked on just now.
func (s *Store) NextRoleJobElsewhere(ctx context.Context, busy []uuid.UUID, kinds ...string) (RoleJob, error) {
	if busy == nil {
		busy = []uuid.UUID{} // "<> ALL (NULL)" would select nothing
	}
	for batch := roleBatchFirst; ; batch = min(4*batch, roleBatchMax) {
		var j RoleJob
		found := false
		err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
			// locked before they are judged: a change that is being made keeps its rows out, or its flag waits
			rows, err := tx.Query(ctx, `SELECT p.id FROM binding p WHERE p.role_check AND `+ofKinds+`
				AND p.next_attempt_at <= now() AND p.tenant_id <> ALL ($3)
				ORDER BY p.next_attempt_at, p.id LIMIT $2 FOR UPDATE SKIP LOCKED`, kinds, batch, busy)
			if err != nil {
				return err
			}
			flagged, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			if len(flagged) == 0 {
				return ErrNotFound
			}
			if _, err := tx.Exec(ctx, `UPDATE binding p SET role_check = false WHERE p.id = ANY ($1) AND NOT EXISTS (
				SELECT 1 FROM tenant t LEFT JOIN plan pl ON pl.id = t.plan
				WHERE t.id = p.tenant_id AND `+roleDiffers+`)`, flagged); err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `SELECT p.id, p.tenant_id, a.slug, p.instance_id, p.role_name, `+loginDisabled+`,
					p.login_disabled, `+roleLimits+`, p.access_pending OR p.role_limits <> `+roleLimits+`, p.attempts,
					p.kind, p.service
				FROM binding p JOIN app a ON a.id = p.app_id JOIN tenant t ON t.id = p.tenant_id
					LEFT JOIN plan pl ON pl.id = t.plan
				WHERE p.id = ANY ($1) AND `+roleDiffers+`
				ORDER BY p.next_attempt_at, p.id LIMIT 1`, flagged).
				Scan(&j.PlacementID, &j.TenantID, &j.AppSlug, &j.DBServerID, &j.Role, &j.Disabled, &j.WasDisabled, &j.Limits,
					&j.SetLimits, &j.Attempts, &j.Kind, &j.Service)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // none of these differs; the next ones may
			}
			found = err == nil
			return err
		})
		if err != nil || found {
			return j, err
		}
	}
}

// RoleChanging records, before the server is touched, that the role may no longer be as recorded: access_pending
// when its login may be closed (no credentials are handed out then), and no known limits ('null', which no plan asks
// for) when those change, so that an interrupted change is applied again.
func (s *Store) RoleChanging(ctx context.Context, j RoleJob) error {
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE binding SET access_pending = access_pending OR $2,
			role_limits = CASE WHEN $3 THEN 'null'::jsonb ELSE role_limits END WHERE id = $1`,
			j.PlacementID, j.Disabled || j.WasDisabled, j.SetLimits)
		return err
	})
}

// RoleApplied records what the role now is.
func (s *Store) RoleApplied(ctx context.Context, j RoleJob) error {
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE binding SET login_disabled = $2, access_pending = false, error = NULL,
			role_limits = $3, attempts = 0 WHERE id = $1`, j.PlacementID, j.Disabled, []byte(j.Limits))
		if err != nil || tag.RowsAffected() == 0 || j.Disabled == j.WasDisabled {
			return err
		}
		prefix, subject := auditNames(j.TenantID, j.AppSlug, j.Service)
		action := prefix + ".access.resumed"
		if j.Disabled {
			action = prefix + ".access.suspended"
		}
		return audit(ctx, tx, j.TenantID, action, subject, map[string]any{"role": j.Role})
	})
}

// RoleFailed records a failed change and when to try again: 1 minute doubling to 5, since a role that should be
// disabled is still open.
func (s *Store) RoleFailed(ctx context.Context, j RoleJob, cause error) error {
	wait := min(time.Minute<<min(j.Attempts, 3), 5*time.Minute)
	msg := storable(cause.Error(), 500)
	return s.tx(ctx, Scope{TenantID: j.TenantID, Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE binding SET error = $2, attempts = attempts + 1,
			next_attempt_at = now() + $3::interval WHERE id = $1`, j.PlacementID, msg,
			fmt.Sprintf("%d seconds", int(wait.Seconds())))
		return err
	})
}

// placementsDue makes a tenant's platform-managed placements due at once, after its status changed.
func placementsDue(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE binding SET next_attempt_at = now(), attempts = 0
		WHERE tenant_id = $1 AND manager = 'platform' AND state <> 'deleted'`, tenantID)
	return err
}
