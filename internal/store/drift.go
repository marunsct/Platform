// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The drift pass (technical specification §7.9.4): hourly, what each platform-managed binding names is looked at on its
// instance. A shared namespace is looked at once for all the bindings that share it.

// driftEvery is how long after a check, or after provisioning, the next one is due; driftRetry after one that could
// not be made.
const (
	driftEvery = "1 hour"
	driftRetry = "5 minutes"
)

// DriftJob is a binding, or a shared namespace, due for a check.
type DriftJob struct {
	BindingID uuid.UUID
	TenantID  uuid.UUID
	AppID     uuid.UUID
	AppSlug   string
	Service   string
	Kind      string // the engine
	Mode      string
	Instance  uuid.UUID
	Database  *string
	Schema    *string
	Role      string
	OwnerRole *string
	KeyPrefix *string // valkey
	// LoginDisabled is whether the role of a tenant's own namespace should be unable to log in, as last applied.
	LoginDisabled bool
	Found         *string // what the last check could not repair
}

// Drift is what a check saw.
type Drift struct {
	Repaired []string // found wrong and put right
	Found    []string // found wrong and left: it needs the operator
	// ReapplyAccess: the tenant's role may log in when it should not, or the reverse; the provisioner sets it again.
	ReapplyAccess bool
}

// NextDriftJob returns the next check due among the engines named (none: all), or ErrNotFound.
func (s *Store) NextDriftJob(ctx context.Context, kinds ...string) (DriftJob, error) {
	return s.NextDriftJobElsewhere(ctx, nil, kinds...)
}

// NextDriftJobElsewhere is NextDriftJob leaving out the organisations named, whose storage is being worked on just now.
func (s *Store) NextDriftJobElsewhere(ctx context.Context, busy []uuid.UUID, kinds ...string) (DriftJob, error) {
	if busy == nil {
		busy = []uuid.UUID{} // "<> ALL (NULL)" would select nothing
	}
	var j DriftJob
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT p.id, p.tenant_id, p.app_id, a.slug, p.service, p.kind, p.mode,
				p.instance_id, p.database_name, p.schema_name, p.role_name, p.owner_role_name, p.login_disabled, p.drift,
				p.key_prefix
			FROM binding p JOIN app a ON a.id = p.app_id
			WHERE `+ofKinds+` AND p.manager = 'platform' AND p.state IN ('provisioned', 'migrating', 'ready')
			  AND p.drift_check_at <= now() AND p.instance_id IS NOT NULL AND p.role_name IS NOT NULL
			  AND NOT p.access_pending AND p.tenant_id <> ALL ($2)
			ORDER BY p.drift_check_at, p.id LIMIT 1`, kinds, busy).
			Scan(&j.BindingID, &j.TenantID, &j.AppID, &j.AppSlug, &j.Service, &j.Kind, &j.Mode, &j.Instance, &j.Database,
				&j.Schema, &j.Role, &j.OwnerRole, &j.LoginDisabled, &j.Found, &j.KeyPrefix))
	})
	return j, err
}

// checked selects the bindings a job's check was about ($1: binding; $2: app; $3: service; $4: instance; $5: shared).
const checked = `manager = 'platform' AND state IN ('provisioned', 'migrating', 'ready') AND (id = $1 OR
	($5 AND mode = 'shared' AND app_id = $2 AND service = $3 AND instance_id = $4))`

// DriftChecked records a check and puts the next one an hour ahead. Repairs, and findings that are new, are audited in
// the installation's log with their text. For a namespace of a tenant's own, the tenant's log also says that something
// was found or repaired, without the text, which names the installation's servers and their users.
func (s *Store) DriftChecked(ctx context.Context, j DriftJob, d Drift) error {
	shared := j.Mode == "shared"
	var found *string
	if len(d.Found) > 0 {
		msg := storable(strings.Join(d.Found, "; "), 500)
		found = &msg
	}
	sc := Scope{TenantID: j.TenantID, Operator: true}
	prefix, subject := auditNames(j.TenantID, j.AppSlug, j.Service)
	if shared {
		sc = Scope{Operator: true}
		prefix, subject = "binding", "apps/"+j.AppSlug+"/services/"+j.Service
	}
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE binding SET drift = $6, drift_check_at = now() + $7::interval,
				access_pending = access_pending OR $8,
				next_attempt_at = CASE WHEN $8 THEN now() ELSE next_attempt_at END
			WHERE `+checked, j.BindingID, j.AppID, j.Service, j.Instance, shared, found, driftEvery, d.ReapplyAccess)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		detail := map[string]any{"role": j.Role, "database": j.Database, "instance_id": j.Instance}
		if j.KeyPrefix != nil {
			detail = map[string]any{"role": j.Role, "key_prefix": *j.KeyPrefix, "instance_id": j.Instance}
		}
		record := func(action string) error {
			if !shared {
				if err := audit(ctx, tx, j.TenantID, action, subject, map[string]any{"mode": j.Mode}); err != nil {
					return err
				}
			}
			return audit(ctx, tx, uuid.Nil, action, subject, detail)
		}
		if len(d.Repaired) > 0 {
			detail["repaired"] = d.Repaired
			if err := record(prefix + ".drift.repaired"); err != nil {
				return err
			}
			delete(detail, "repaired")
		}
		if found != nil && (j.Found == nil || *j.Found != *found) {
			detail["found"] = d.Found
			return record(prefix + ".drift.found")
		}
		return nil
	})
}

// DriftFailed puts a check that could not be made a few minutes ahead.
func (s *Store) DriftFailed(ctx context.Context, j DriftJob) error {
	return s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE binding SET drift_check_at = now() + $6::interval WHERE `+checked,
			j.BindingID, j.AppID, j.Service, j.Instance, j.Mode == "shared", driftRetry)
		return err
	})
}
