// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

func TestBacklog(t *testing.T) {
	st, _ := setup(t)
	owner := user(t, st, "owner@example.test")
	tenant(t, st, owner, "acme") // creating a tenant emits changes that wait for the sequencer
	b, err := st.Backlog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if b.UnsequencedEvents == 0 || b.EmailsPending != 0 || b.WebhookLag != 0 {
		t.Fatalf("backlog: %+v", b)
	}
}

// What waits and what has failed is counted, each by its own rule.
func TestBacklogCountsWhatWaitsAndWhatFailed(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	owner := user(t, st, "owner@example.test")
	tid := tenant(t, st, owner, "acme").ID
	gone := tenant(t, st, owner, "gone").ID

	empty, err := st.Backlog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if empty.BindingsFailed != 0 || empty.OldestRequestedBindingAge != 0 || empty.OldestAppBindingWaitAge != 0 || empty.AuditChainsBroken != 0 ||
		empty.DirectoryDeletions != 0 || empty.OldestDirectoryDeletionAge != 0 || empty.TenantsDeleting != 0 ||
		empty.BillingPending != 0 || empty.OldestWebhookAge != 0 || empty.BillingFailing || empty.PermissionSyncLag < 0 {
		t.Fatalf("a new installation: %+v", empty)
	}

	su, err := pgx.Connect(ctx, urls.Super) // sets up states that take long to come about
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = su.Close(ctx) })
	app, instance := ids.New(), ids.New()
	seed := strings.NewReplacer("{t}", tid.String(), "{g}", gone.String(), "{app}", app.String(), "{i}", instance.String(),
		"{u}", owner.String())
	for _, sql := range []string{
		`INSERT INTO app (id, slug, name, client_id, manifest, status, version)
			VALUES ('{app}', 'devflow', 'D', 'devflow', '{}', 'active', 1)`,
		`INSERT INTO service_instance (id, name, host, port, admin_user, admin_secret, status, version)
			VALUES ('{i}', 'db', 'db', 5432, 'a', '\x01', 'active', 1)`,
		// failed; waiting two hours; failing password change, drift found and its check late
		`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version)
			VALUES (gen_random_uuid(), '{t}', '{app}', 'a', 'shared', 'platform', 'failed', 1)`,
		`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version, updated_at)
			VALUES (gen_random_uuid(), '{t}', '{app}', 'b', 'shared', 'platform', 'requested', 1, now() - interval '2 hours')`,
		// neither an app's own binding nor one waiting for an operator's server counts as waiting
		`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version, updated_at)
			VALUES (gen_random_uuid(), '{t}', '{app}', 'c', 'shared', 'app', 'requested', 1, now() - interval '9 days')`,
		`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version, dedicated, updated_at)
			VALUES (gen_random_uuid(), '{t}', '{app}', 'd', 'database', 'platform', 'requested', 1, true,
				now() - interval '9 days')`,
		`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version, instance_id, role_name,
				rotation_attempts, drift, drift_check_at)
			VALUES (gen_random_uuid(), '{t}', '{app}', 'e', 'schema', 'platform', 'ready', 1, '{i}', 'r', 3, 'a grant is missing',
				now() - interval '3 hours')`,
		`INSERT INTO audit_sink (id, tenant_id, url, secret, status, cursor)
			VALUES (gen_random_uuid(), '{t}', 'https://siem.example.test', '\x01', 'failing', 0)`,
		`INSERT INTO audit_sink (id, tenant_id, url, secret, status, cursor)
			VALUES (gen_random_uuid(), '{g}', 'https://siem.example.test', '\x01', 'disabled', -1000)`,
		`UPDATE audit_chain SET verified_ok = false WHERE chain = '{t}'`,
		`INSERT INTO tenant_export (id, tenant_id, state) VALUES (gen_random_uuid(), '{t}', 'queued')`,
		`INSERT INTO tenant_export (id, tenant_id, state, finished_at) VALUES (gen_random_uuid(), '{t}', 'failed', now())`,
		`INSERT INTO tenant_export (id, tenant_id, state, finished_at)
			VALUES (gen_random_uuid(), '{t}', 'failed', now() - interval '2 days')`,
		`UPDATE tenant SET status = 'deleting', updated_at = now() - interval '10 days' WHERE id = '{g}'`,
		// given up an hour ago, and two days ago: next_attempt_at is the last backoff after that
		`INSERT INTO email_outbox (to_address, subject, body_text, state, attempts, next_attempt_at)
			VALUES ('a@example.test', 's', '', 'failed', 8, now() - interval '1 hour' + interval '64 minutes'),
				('b@example.test', 's', '', 'failed', 8, now() - interval '25 hours' + interval '64 minutes')`,
		`INSERT INTO directory_deletion (user_id, requested_at, attempts)
			VALUES (gen_random_uuid(), now() - interval '2 hours', 7), (gen_random_uuid(), now(), 1)`,
		`UPDATE fga_state SET skipped = 2`,
		// events 1 to 3 are five, four and three hours old; the endpoint furthest behind has had the first. A failed
		// endpoint, a disabled one, and that of a disabled app wait for nothing
		`DELETE FROM outbox`,
		`INSERT INTO outbox (seq, version, type, subject, payload, created_at)
			SELECT n, 1, 'matura.workspace.updated', 'x', '{}', now() - make_interval(hours => 6 - n)
			FROM generate_series(1, 3) n`,
		`SELECT setval('outbox_seq', 3)`,
		`INSERT INTO app (id, slug, name, client_id, manifest, status, version)
			VALUES (md5('off')::uuid, 'off', 'O', 'off', '{}', 'disabled', 1)`,
		`INSERT INTO webhook_endpoint (id, app_id, url, secret, status, cursor) VALUES
			(gen_random_uuid(), '{app}', 'https://a.example.test', '\x01', 'active', 3),
			(gen_random_uuid(), '{app}', 'https://b.example.test', '\x01', 'failing', 1),
			(gen_random_uuid(), '{app}', 'https://c.example.test', '\x01', 'failed', 0),
			(gen_random_uuid(), '{app}', 'https://d.example.test', '\x01', 'disabled', 0),
			(gen_random_uuid(), md5('off')::uuid, 'https://e.example.test', '\x01', 'active', 0)`,
		`INSERT INTO usage_event (tenant_id, app_id, meter, quantity, event_id, occurred_at, received_at)
			VALUES ('{t}', '{app}', 'devflow.runs', 1, 'e1', now(), now() - interval '3 hours')`,
		`INSERT INTO billing_export (provider, last_error) VALUES ('lago', 'answered 500')`,
	} {
		if _, err := su.Exec(ctx, seed.Replace(sql)); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	b, err := st.Backlog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	about := func(what string, got, want float64) {
		t.Helper()
		if got < want-60 || got > want+600 {
			t.Errorf("%s: %.0f s, want about %.0f", what, got, want)
		}
	}
	count := func(what string, got, want int64) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %d, want %d", what, got, want)
		}
	}
	count("failed bindings", b.BindingsFailed, 1)
	about("oldest requested binding", b.OldestRequestedBindingAge, 2*3600)
	about("oldest app binding that waits for its app", b.OldestAppBindingWaitAge, 9*86400) // 'c'
	count("password changes failing", b.PasswordChangesFailing, 1)
	count("drift findings", b.DriftFindings, 1)
	count("drift checks overdue", b.DriftChecksOverdue, 1)
	count("failing sinks", b.AuditSinksFailing, 1)
	if b.AuditSinkLag < 1 || b.AuditSinkLag > 999 { // the disabled one does not count
		t.Errorf("sink lag: %d", b.AuditSinkLag)
	}
	count("broken chains", b.AuditChainsBroken, 1)
	count("pending exports", b.ExportsPending, 1)
	count("failed exports", b.ExportsFailed, 1)
	count("deleting tenants", b.TenantsDeleting, 1)
	about("oldest deleting tenant", b.OldestDeletingTenantAge, 10*86400)
	count("failed emails", b.EmailsFailed, 1)
	count("directory deletions", b.DirectoryDeletions, 2)
	about("oldest directory deletion", b.OldestDirectoryDeletionAge, 2*3600)
	count("directory deletion attempts", b.DirectoryDeletionMaxAttempts, 7)
	count("skipped changes", b.PermissionSyncSkipped, 2)
	about("oldest undelivered event", b.OldestWebhookAge, 4*3600)
	if b.PermissionSyncLag <= 0 { // nothing has been mirrored
		t.Errorf("permission sync lag: %v", b.PermissionSyncLag)
	}
	count("usage pending without a provider", b.BillingPending, 0)

	st.SetBillingProvider("lago")
	if b, err = st.Backlog(ctx); err != nil {
		t.Fatal(err)
	}
	count("usage pending", b.BillingPending, 1)
	about("oldest pending usage", b.BillingPendingAge, 3*3600)
	if !b.BillingFailing {
		t.Error("the last export's error is not reported")
	}

	// endpoints that have passed the end of the feed wait for nothing
	if _, err := su.Exec(ctx, `UPDATE webhook_endpoint SET cursor = 3 WHERE status = 'failing'`); err != nil {
		t.Fatal(err)
	}
	if b, err = st.Backlog(ctx); err != nil || b.OldestWebhookAge != 0 {
		t.Fatalf("webhooks that are up to date: %v %v", b.OldestWebhookAge, err)
	}

	// a mirror that is caught up has no lag
	if _, err := st.Sequence(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE fga_state SET cursor = (SELECT max(seq) FROM outbox)`); err != nil {
		t.Fatal(err)
	}
	if b, err = st.Backlog(ctx); err != nil || b.PermissionSyncLag != 0 {
		t.Fatalf("caught up: %v %v", b.PermissionSyncLag, err)
	}
}
