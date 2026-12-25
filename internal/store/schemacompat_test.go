// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// additiveMigrations are the files an older maturad works beside. A new migration is listed here, or carries
// breaksOlderMarker in its leading comment (docs/guide/upgrade.md says when it must). The files up to 0096 predate
// the check: no build that could read a marker is older than them.
var additiveMigrations = []string{
	"0001_core.sql", "0002_roles_in_platform.sql", "0003_operator_and_idempotency.sql", "0004_sync.sql",
	"0005_token_context.sql", "0006_placement_provisioning.sql", "0007_invitations_email.sql",
	"0008_audit_and_security_policy.sql", "0009_operator_console.sql", "0011_sso_domains.sql", "0012_privacy.sql",
	"0013_fine_grained_permissions.sql", "0014_scim.sql", "0015_agents.sql", "0016_directory_actor.sql",
	"0016_directory_actor_validate.sql", "0017_token_revocation.sql", "0018_agent_consent.sql", "0019_tenant_keys.sql",
	"0020_metering_billing.sql", "0021_access_reviews.sql", "0022_agent_oversight.sql", "0023_invitation_accounts.sql",
	"0026_idempotency_secrets.sql", "0027_email_outbox_bodies.sql", "0028_billing_export.sql",
	"0029_export_attempts.sql", "0031_own_membership_read_only.sql", "0032_sso_only.sql", "0033_webhook_failed.sql",
	"0034_webhook_failed_validate.sql", "0035_dedicated_servers.sql", "0036_placement_suspension.sql",
	"0037_placement_role_limits.sql", "0038_tenant_restore_reason.sql", "0039_tenant_awaiting_owner.sql",
	"0042_password_rotation.sql", "0046_services_and_bindings.sql", "0047_validate_service_instance_kind.sql",
	"0048_binding_drift.sql", "0050_valkey_bindings.sql", "0051_validate_binding_mode.sql",
	"0052_installation_defaults.sql", "0053_app_clients.sql", "0055_binding_database.sql",
	"0056_provisioner_load.sql", "0057_audit_verification.sql", "0058_binding_rotation_indexes.sql",
	"0059_signup_links.sql", "0060_assistant.sql", "0061_audit_indexes.sql", "0062_tenant_purge.sql",
	"0063_installation_audit_retention.sql", "0064_sso_update.sql", "0068_directory_deletion.sql",
	"0072_tenant_portal.sql", "0073_role_collections.sql", "0074_user_identity.sql",
	"0075_tenant_access_reviewed.sql", "0090_assistant_message_origin.sql", "0091_assistant_widgets.sql",
	"0092_validate_assistant_widgets.sql", "0093_operator_tokens.sql", "0093_operator_tokens_validate.sql",
	"0094_installation_sinks.sql", "0095_webhook_previous_secret.sql", "0096_name_bounds.sql",
	"0097_schema_compat.sql", "0098_jobs.sql", "0099_erase_directory_records.sql", "0100_data_lifecycle.sql",
	"0101_data_hold.sql", "0102_launch_choice.sql", "0103_data_delete_by.sql", "0104_export_login.sql", "0104_export_login_validate.sql",
	"0105_data_erase.sql", "0106_invitation_budget.sql", "0107_audit_evidence_index.sql", "0108_lookup_indexes.sql", "0109_audit_purge_bounded.sql", "0110_consent_per_app.sql", "0111_binding_work_indexes.sql", "0112_access_review_completing.sql", "0112_access_review_completing_validate.sql", "0113_assistant_turn_stop.sql", "0114_invitation_lookup.sql", "0114_invitation_lookup_fill.sql", "0114_invitation_lookup_index.sql", "0114_permission_sweep.sql", "0115_email_lookup.sql", "0115_email_lookup_fill.sql", "0115_email_lookup_index.sql", "0116_usage_billed.sql", "0117_api_key.sql", "0118_approval.sql", "0119_agent_activity.sql", "0120_outside_consent.sql", "0121_sso_groups.sql",
}

// TestEveryMigrationSaysWhetherItBreaksOlderBinaries: nobody adds a migration without deciding, and the marker is
// written where it is read.
func TestEveryMigrationSaysWhetherItBreaksOlderBinaries(t *testing.T) {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		raw, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file := strings.TrimPrefix(name, "migrations/")
		marked, additive := breaksOlderBinaries(string(raw)), slices.Contains(additiveMigrations, file)
		switch {
		case marked && additive:
			t.Errorf("%s: marked as breaking and listed as additive", file)
		case !marked && !additive:
			t.Errorf("%s: say whether a maturad without this file can work on the database: put the line %q in its "+
				"leading comment, or list it in additiveMigrations", file, breaksOlderMarker)
		case !marked && strings.Contains(string(raw), breaksOlderMarker):
			t.Errorf("%s: the marker is read only as a line of its own before the first statement", file)
		}
	}
}

func TestBreaksOlderMarker(t *testing.T) {
	for sql, want := range map[string]bool{
		"-- matura:breaks-older-binaries\nSELECT 1;":                           true,
		"-- SPDX-License-Identifier: Apache-2.0\r\n\r\n  " + breaksOlderMarker: true,
		"-- a\n" + breaksOlderMarker + "\r\nSELECT 1;":                         true,
		"SELECT 1;\n" + breaksOlderMarker:                                      false,
		"-- say \"matura:breaks-older-binaries\" to mark a file\nSELECT 1;":    false,
		"-- SPDX-License-Identifier: Apache-2.0\nCREATE TABLE x (y int);":      false,
		"": false,
	} {
		if got := breaksOlderBinaries(sql); got != want {
			t.Errorf("%q: %v", sql, got)
		}
	}
}

// withMigrations is this build's migrations and some more: a later build.
func withMigrations(t *testing.T, more map[string]string) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		raw, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = &fstest.MapFile{Data: raw}
	}
	for name, sql := range more {
		out["migrations/"+name] = &fstest.MapFile{Data: []byte(sql)}
	}
	return out
}

func filesOf(files fs.FS) MigrateOption { return func(o *migrateOptions) { o.files = files } }

// TestAnOlderBuildAndABreakingMigration: once a later build has applied a migration that breaks older ones, this build
// neither serves the database nor migrates it, also when the file's number is below migrations already applied and
// when a second breaking file sorts after it. An additive one changes nothing.
func TestAnOlderBuildAndABreakingMigration(t *testing.T) {
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := connect()
	if _, fresh, err := PendingMigrations(ctx, c); err != nil || !fresh {
		t.Fatalf("an empty database: fresh %v, %v", fresh, err)
	}
	if err := Migrate(ctx, c, ""); err != nil {
		t.Fatal(err)
	}
	if pending, fresh, err := PendingMigrations(ctx, c); err != nil || fresh || len(pending) != 0 {
		t.Fatalf("a migrated database: %v, fresh %v, %v", pending, fresh, err)
	}

	additive := withMigrations(t, map[string]string{"0098_more.sql": "CREATE TABLE more (x int);"})
	pending, _, err := pendingMigrations(ctx, c, additive)
	if err != nil || len(pending) != 1 || pending[0] != (PendingMigration{Name: "0098_more.sql"}) {
		t.Fatalf("pending %v, %v", pending, err)
	}
	if err := Migrate(ctx, c, "", filesOf(additive)); err != nil {
		t.Fatal(err)
	}
	if err := compatible(ctx, c, migrationFiles); err != nil {
		t.Fatalf("beside an additive migration: %v", err)
	}
	if err := Migrate(ctx, c, ""); err != nil {
		t.Fatalf("migrating beside an additive migration: %v", err)
	}

	// 0080 fills a gap below what is applied; 0099 comes after it in name order
	later := withMigrations(t, map[string]string{
		"0080_gap.sql":   breaksOlderMarker + "\nCREATE TABLE gap (x int);",
		"0098_more.sql":  "CREATE TABLE more (x int);",
		"0099_split.sql": "-- split\n" + breaksOlderMarker + "\nCREATE TABLE split (x int);",
	})
	pending, _, err = pendingMigrations(ctx, c, later)
	want := []PendingMigration{{"0080_gap.sql", true}, {"0099_split.sql", true}}
	if err != nil || !slices.Equal(pending, want) {
		t.Fatalf("pending %v, %v", pending, err)
	}
	if err := Migrate(ctx, c, "", filesOf(later)); err != nil {
		t.Fatal(err)
	}
	if err := compatible(ctx, c, later); err != nil {
		t.Fatalf("the build that applied them: %v", err)
	}
	// a build that has the newer of the two, and not the one below it
	without := later.(fstest.MapFS)
	between := fstest.MapFS{}
	for name, f := range without {
		if name != "migrations/0080_gap.sql" {
			between[name] = f
		}
	}
	for what, files := range map[string]fs.FS{"this build": migrationFiles, "a build without the gap's file": between} {
		err := compatible(ctx, c, files)
		if !errors.Is(err, ErrSchemaAhead) || !strings.Contains(err.Error(), "0080_gap.sql") {
			t.Errorf("%s: %v", what, err)
		}
		if _, _, err := pendingMigrations(ctx, c, files); !errors.Is(err, ErrSchemaAhead) {
			t.Errorf("%s, asked what is pending: %v", what, err)
		}
		if err := Migrate(ctx, c, "", filesOf(files)); !errors.Is(err, ErrSchemaAhead) {
			t.Errorf("%s, migrating: %v", what, err)
		}
	}
}

// TestABreakingMigrationBelowTheCompatibilityTable: on a database from before 0097, a marked file that sorts before it
// is recorded all the same, and 0097 then applies.
func TestABreakingMigrationBelowTheCompatibilityTable(t *testing.T) {
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := connect()
	if err := applyMigrations(ctx, c, "", "0097"); err != nil {
		t.Fatal(err)
	}
	later := withMigrations(t, map[string]string{"0080_gap.sql": breaksOlderMarker + "\nCREATE TABLE gap (x int);"})
	if err := Migrate(ctx, c, "", filesOf(later)); err != nil {
		t.Fatal(err)
	}
	if err := compatible(ctx, c, migrationFiles); !errors.Is(err, ErrSchemaAhead) {
		t.Fatalf("this build: %v", err)
	}
}

// TestTheRuntimeRoleReadsTheCompatibility: maturad reads schema_compat with its runtime role and cannot change it.
func TestTheRuntimeRoleReadsTheCompatibility(t *testing.T) {
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := connect()
	const role = "matura_compat_reader"
	if _, err := c.Exec(ctx, `DO $$ BEGIN CREATE ROLE `+role+` NOLOGIN; EXCEPTION WHEN duplicate_object THEN NULL;
		END $$`); err != nil {
		t.Fatal(err)
	}
	later := withMigrations(t, map[string]string{"0098_split.sql": breaksOlderMarker + "\nSELECT 1;"})
	if err := Migrate(ctx, c, role, filesOf(later)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `SET ROLE `+role); err != nil {
		t.Fatal(err)
	}
	if err := compatible(ctx, c, later); err != nil {
		t.Fatalf("reading as the runtime role: %v", err)
	}
	for _, sql := range []string{`DELETE FROM schema_compat`, `INSERT INTO schema_compat (migration) VALUES ('x')`,
		`UPDATE schema_compat SET migration = 'x'`, `TRUNCATE schema_compat`} {
		var pg *pgconn.PgError
		if _, err := c.Exec(ctx, sql); !errors.As(err, &pg) || pg.Code != "42501" {
			t.Errorf("%s as the runtime role: %v", sql, err)
		}
	}
	if _, err := c.Exec(ctx, `RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`DROP OWNED BY ` + role, `DROP ROLE ` + role} {
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
}
