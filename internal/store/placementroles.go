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

// NextRoleJob returns the next role due for a change among the engines named (none: all), or ErrNotFound.
func (s *Store) NextRoleJob(ctx context.Context, kinds ...string) (RoleJob, error) {
	var j RoleJob
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT p.id, p.tenant_id, a.slug, p.instance_id, p.role_name, `+loginDisabled+`,
				p.login_disabled, `+roleLimits+`, p.access_pending OR p.role_limits <> `+roleLimits+`, p.attempts, p.kind,
				p.service
			FROM binding p JOIN app a ON a.id = p.app_id JOIN tenant t ON t.id = p.tenant_id
				LEFT JOIN plan pl ON pl.id = t.plan
			WHERE `+ofKinds+` AND p.manager = 'platform' AND p.mode IN ('schema', 'database', 'tenant') AND p.state <> 'deleted'
			  AND p.role_name IS NOT NULL AND p.instance_id IS NOT NULL AND p.next_attempt_at <= now()
			  AND (p.access_pending OR p.login_disabled <> `+loginDisabled+` OR p.role_limits <> `+roleLimits+`)
			ORDER BY p.next_attempt_at, p.id LIMIT 1`, kinds).
			Scan(&j.PlacementID, &j.TenantID, &j.AppSlug, &j.DBServerID, &j.Role, &j.Disabled, &j.WasDisabled, &j.Limits,
				&j.SetLimits, &j.Attempts, &j.Kind, &j.Service))
	})
	return j, err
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
