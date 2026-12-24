// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Backlog is the work waiting in maturad's queues, and what in them has failed, for metrics. Ages are in seconds, 0
// when nothing waits.
type Backlog struct {
	UnsequencedEvents int64 // changes not yet given a feed position
	WebhookLag        int64 // largest number of events an active or failing endpoint is behind
	// how long ago the oldest event was made that an active or failing endpoint has not passed; without the endpoints of
	// disabled apps, which are sent nothing
	OldestWebhookAge float64
	WebhooksFailing  int64   // endpoints in the failing state
	WebhooksFailed   int64   // endpoints stopped until an operator restarts them
	EmailsPending    int64   // emails waiting to be sent
	OldestEmailAge   float64 // seconds the oldest pending email has waited
	EmailsFailed     int64   // emails given up on in the last 24 hours
	// usage the billing provider refused, waiting for an operator
	BillingDeadLetters int64

	BindingsFailed int64 // bindings whose provisioning failed
	// longest a binding maturad provisions has been waiting in the requested state; one that waits for an operator to
	// assign its dedicated server is not counted
	OldestRequestedBindingAge float64
	// longest an organisation's own login has not been what its status asks for: a suspension, or the return from one,
	// that has not taken effect in its storage
	OldestRoleChangeAge float64
	// longest a binding the app manages has been waiting for the app: to confirm its storage (requested) or, in a
	// deleted organisation, its data's deletion (retiring)
	OldestAppBindingWaitAge float64
	// DataHeld are retiring bindings whose app said its data is gone and Matura's count disagrees or could not be
	// made (ADR 0012 §5.2), and those whose deletion by Matura itself stopped (W7); OldestDataHeldAge is how long the
	// longest has waited since the app's claim (for Matura's own deletion: since its first turn that was held,
	// data_held_at).
	DataHeld          int64
	OldestDataHeldAge float64
	// Isolation is the latest isolation check of every app's service that has a map and a check login (ADR 0012 §8).
	Isolation              []IsolationState
	PasswordChangesFailing int64 // bindings whose password change failed and is being tried again
	DriftFindings          int64 // bindings whose last drift check found something it could not repair
	DriftChecksOverdue     int64 // bindings whose drift check is more than an hour late

	// audit destinations, the tenants' and the installation's
	AuditSinksFailing int64 // in the failing state
	AuditSinkLag      int64 // largest number of events one that is not disabled has still to receive
	AuditChainsBroken int64 // audit chains whose stored verification found a break

	ExportsPending  int64 // tenant exports queued or being built
	ExportsFailed   int64 // tenant exports that failed in the last 24 hours
	TenantsDeleting int64 // tenants waiting for their apps to delete data
	// longest one of those has been in that state
	OldestDeletingTenantAge float64

	// sign-in accounts still to be deleted in the identity provider
	DirectoryDeletions           int64
	OldestDirectoryDeletionAge   float64
	DirectoryDeletionMaxAttempts int64

	// the permission mirror in OpenFGA: how long the oldest change it has not applied has existed, and how many
	// changes it gave up on. They mean nothing without OpenFGA.
	PermissionSyncLag     float64
	PermissionSyncSkipped int64

	// the export to the billing provider named with SetBillingProvider; all zero without one
	BillingPending    int64   // usage events it has not had, counted up to BillingPendingMax
	BillingPendingAge float64 // longest one of those has waited since it was reported
	BillingFailing    bool    // the last attempt ended in an error
}

// BillingPendingMax is where counting the usage that waits for the billing provider stops.
const BillingPendingMax = 100000

// SetBillingProvider names the billing provider usage is exported to, for Backlog. Call it before serving.
func (s *Store) SetBillingProvider(name string) { s.billingProvider = name }

// Backlog reads the queue sizes in operator scope. It runs for scrapes, every 15 s at most (metrics.Cached):
// every question must stay cheap.
func (s *Store) Backlog(ctx context.Context) (Backlog, error) {
	var b Backlog
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM outbox WHERE seq IS NULL),
			coalesce((SELECT max(h.max_seq - w.cursor) FROM webhook_endpoint w,
				(SELECT coalesce(max(seq), 0) AS max_seq FROM outbox) h WHERE w.status IN ('active','failing')), 0),
			coalesce((SELECT greatest(extract(epoch FROM now() - o.created_at), 0) FROM outbox o
				WHERE o.seq > (SELECT min(w.cursor) FROM webhook_endpoint w JOIN app a ON a.id = w.app_id
					WHERE w.status IN ('active','failing') AND a.status = 'active')
				ORDER BY o.seq LIMIT 1), 0),
			(SELECT count(*) FROM webhook_endpoint WHERE status = 'failing'),
			(SELECT count(*) FROM webhook_endpoint WHERE status = 'failed'),
			(SELECT count(*) FROM email_outbox WHERE state = 'pending'),
			coalesce((SELECT extract(epoch FROM now() - min(created_at)) FROM email_outbox WHERE state = 'pending'), 0),
			-- when a message is given up, next_attempt_at is set as for another try: the last backoff, 64 minutes, ahead
			(SELECT count(*) FROM email_outbox WHERE state = 'failed'
				AND next_attempt_at > now() - interval '24 hours' + interval '64 minutes'),
			(SELECT count(*) FROM billing_dead_letter)`).
			Scan(&b.UnsequencedEvents, &b.WebhookLag, &b.OldestWebhookAge, &b.WebhooksFailing, &b.WebhooksFailed,
				&b.EmailsPending, &b.OldestEmailAge, &b.EmailsFailed, &b.BillingDeadLetters); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE state = 'failed'),
			coalesce(extract(epoch FROM now() - min(updated_at) FILTER (WHERE state = 'requested' AND manager = 'platform'
				AND (NOT dedicated OR instance_id IS NOT NULL))), 0),
			coalesce(extract(epoch FROM now() - min(updated_at) FILTER (WHERE manager = 'app'
				AND state IN ('requested', 'retiring'))), 0),
			count(*) FILTER (WHERE manager = 'platform' AND rotation_attempts > 0 AND state <> 'deleted'),
			count(*) FILTER (WHERE manager = 'platform' AND state IN ('provisioned','migrating','ready')
				AND drift IS NOT NULL),
			count(*) FILTER (WHERE manager = 'platform' AND state IN ('provisioned','migrating','ready')
				AND instance_id IS NOT NULL AND role_name IS NOT NULL AND NOT access_pending
				AND drift_check_at < now() - interval '1 hour')
			FROM binding WHERE state <> 'deleted'`).
			Scan(&b.BindingsFailed, &b.OldestRequestedBindingAge, &b.OldestAppBindingWaitAge,
				&b.PasswordChangesFailing, &b.DriftFindings,
				&b.DriftChecksOverdue); err != nil {
			return err
		}
		// only flagged bindings are read (NextRoleJob); one made after the status changed waits since then
		if err := tx.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM now() - min(greatest(t.updated_at, p.updated_at))), 0)
			FROM binding p JOIN tenant t ON t.id = p.tenant_id
			WHERE p.role_check AND p.manager = 'platform' AND p.mode IN ('schema', 'database', 'tenant')
				AND p.state <> 'deleted' AND p.role_name IS NOT NULL AND p.instance_id IS NOT NULL
				AND p.login_disabled <> `+loginDisabled).Scan(&b.OldestRoleChangeAge); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*),
			coalesce(extract(epoch FROM now() - min(coalesce(data_held_at, data_deleted_at, updated_at))), 0) FROM binding
			-- a claim's check holds app-managed bindings; Matura's own deletion (W7) also shared platform-managed ones
			WHERE (manager = 'app' OR mode = 'shared') AND state = 'retiring' AND error LIKE 'data held%'`).
			Scan(&b.DataHeld, &b.OldestDataHeldAge); err != nil {
			return err
		}
		var err error
		if b.Isolation, err = isolationStates(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM audit_sink WHERE status = 'failing'),
			coalesce((SELECT max(greatest(c.seq - s.cursor, 0)) FROM audit_sink s JOIN audit_chain c
				ON c.chain = coalesce(s.tenant_id, '00000000-0000-0000-0000-000000000000')
				WHERE s.status <> 'disabled'), 0),
			(SELECT count(*) FROM audit_chain WHERE verified_ok = false),
			(SELECT count(*) FROM tenant_export WHERE state IN ('queued','running')),
			(SELECT count(*) FROM tenant_export WHERE state = 'failed' AND finished_at > now() - interval '24 hours'),
			(SELECT count(*) FROM tenant WHERE status = 'deleting'),
			coalesce((SELECT extract(epoch FROM now() - min(updated_at)) FROM tenant WHERE status = 'deleting'), 0)`).
			Scan(&b.AuditSinksFailing, &b.AuditSinkLag, &b.AuditChainsBroken, &b.ExportsPending, &b.ExportsFailed,
				&b.TenantsDeleting, &b.OldestDeletingTenantAge); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(extract(epoch FROM now() - min(requested_at)), 0),
			coalesce(max(attempts), 0) FROM directory_deletion`).
			Scan(&b.DirectoryDeletions, &b.OldestDirectoryDeletionAge, &b.DirectoryDeletionMaxAttempts); err != nil {
			return err
		}
		// a change without a feed position yet is not mirrored either; without a cursor, everything the feed holds waits
		// for the full sync
		if err := tx.QueryRow(ctx, `SELECT greatest(0,
			(SELECT extract(epoch FROM now() - o.created_at) FROM outbox o
				WHERE o.seq > coalesce(f.cursor, 0) ORDER BY o.seq LIMIT 1),
			(SELECT extract(epoch FROM now() - min(created_at)) FROM outbox WHERE seq IS NULL)),
			f.skipped FROM fga_state f`).Scan(&b.PermissionSyncLag, &b.PermissionSyncSkipped); err != nil {
			return err
		}
		if s.billingProvider == "" {
			return nil
		}
		// an event without an export position yet has not been sent either; no row: nothing was ever exported
		return tx.QueryRow(ctx, `WITH e AS (SELECT cursor, last_error FROM billing_export WHERE provider = $1),
			waiting AS (
				(SELECT received_at FROM usage_event WHERE export_seq > coalesce((SELECT cursor FROM e), 0)
					ORDER BY export_seq LIMIT $2)
				UNION ALL
				(SELECT received_at FROM usage_event WHERE export_seq IS NULL ORDER BY seq LIMIT $2))
			SELECT least(count(*), $2), coalesce(greatest(extract(epoch FROM now() - min(received_at)), 0), 0),
				coalesce((SELECT last_error IS NOT NULL FROM e), false) FROM waiting`,
			s.billingProvider, BillingPendingMax).Scan(&b.BillingPending, &b.BillingPendingAge, &b.BillingFailing)
	})
	return b, err
}
