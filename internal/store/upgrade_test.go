// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// What a maturad from before migration 0046 runs against the database: its statements must work on the views as they
// did on the tables, also on connections that had prepared them before the upgrade.
const (
	oldCols = `id, tenant_id, app_id, mode, manager, db_server_id, database_name, schema_name,
	location_label, state, error, version, dedicated`
	oldRead      = `SELECT ` + oldCols + ` FROM placement WHERE tenant_id = $1 AND app_id = $2`
	oldLock      = oldRead + ` FOR UPDATE`
	oldCreds     = `SELECT s.host, p.role_secret FROM placement p JOIN db_server s ON s.id = p.db_server_id WHERE p.id = $1 FOR SHARE OF p`
	oldAdmin     = `SELECT host, port, admin_user, admin_secret, sslmode FROM db_server WHERE id = $1`
	oldEnableApp = `INSERT INTO placement (id, tenant_id, app_id, mode, manager, state, version, dedicated, error)
		VALUES ($1, $2, $3, $4, $5, 'requested', $6, $7, $8)
		ON CONFLICT (tenant_id, app_id) DO UPDATE SET mode = EXCLUDED.mode, manager = EXCLUDED.manager,
			state = 'requested', db_server_id = NULL, database_name = NULL, schema_name = NULL, role_name = NULL,
			role_secret = NULL, owner_role_secret = NULL, pending_role_secret = NULL,
			pending_owner_secret = NULL, location_label = NULL, error = EXCLUDED.error, dedicated = EXCLUDED.dedicated,
			version = EXCLUDED.version, updated_at = now()
		RETURNING ` + oldCols
	oldProvisioned = `UPDATE placement SET state = 'provisioned', db_server_id = $2,
			password_changed_at = coalesce((SELECT min(o.password_changed_at) FROM placement o
				WHERE placement.mode = 'shared' AND o.mode = 'shared' AND o.id <> $1
					AND o.app_id = placement.app_id AND o.db_server_id = $2), now())
		WHERE id = $1 AND state IN ('requested', 'failed') AND (db_server_id IS NULL OR db_server_id = $2)
		RETURNING ` + oldCols
	// password_changed_at is what 0056 moves (TestUpgradeSpreadsPasswordChanges)
	allPlacements = `SELECT coalesce(string_agg((to_jsonb(x) - 'password_changed_at')::text, E'\n' ORDER BY x.id), '')
		FROM placement x`
	allServers = `SELECT coalesce(string_agg(to_jsonb(x)::text, E'\n' ORDER BY x.id), '') FROM db_server x`
)

// TestUpgradeToBindingsKeepsData migrates a populated database from before linked services (ADR 0010): every row, id
// and sealed secret is still there, this version reads them, and an older replica's statements go on working.
func TestUpgradeToBindingsKeepsData(t *testing.T) {
	urls := testdb.NewURLs(t, false)
	const runtimeRole = "matura_test_app"
	owner := connect(t, urls.Owner)
	if err := store.MigrateBefore(ctx, owner, runtimeRole, "0046"); err != nil {
		t.Fatal(err)
	}
	su := connect(t, urls.Super)
	exec := func(c *pgx.Conn, sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	one := func(c *pgx.Conn, sql string, args ...any) (s string) {
		t.Helper()
		if err := c.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return s
	}
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(value, aad string) []byte {
		t.Helper()
		b, err := keys.Seal([]byte(value), aad)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	app, server := ids.New(), ids.New()
	exec(su, `INSERT INTO app (id, slug, name, client_id, manifest, status, version) VALUES ($1, 'notes', 'Notes', 'notes',
		'{"slug":"notes","tenancy":{"modes":["shared","schema","database"],"managers":["platform"],
		"default":{"mode":"shared","manager":"platform"}}}', 'active', 1)`, app)
	exec(su, `INSERT INTO db_server (id, name, host, port, admin_user, admin_secret, admin_secret_fingerprint, sslmode,
		region, dedicated, labels, status, version) VALUES ($1, 'pg-eu', 'db.example.test', 6432, 'admin', $2, 'fp',
		'verify-full', 'eu', false, '{"tier":"gold"}', 'draining', 7)`, server,
		seal("admin-password", "db_server:"+server.String()))

	// one tenant for each shape a placement can be in
	type seeded struct {
		tenant, id             uuid.UUID
		mode, manager, state   string
		withSecrets, withOwner bool
	}
	rows := []*seeded{
		{mode: "shared", manager: "platform", state: "ready", withSecrets: true, withOwner: true},
		{mode: "schema", manager: "platform", state: "ready", withSecrets: true},
		{mode: "database", manager: "platform", state: "retiring", withSecrets: true},
		{mode: "database", manager: "platform", state: "requested"},
		{mode: "shared", manager: "app", state: "provisioned"},
		{mode: "schema", manager: "platform", state: "deleted"},
	}
	for i, r := range rows {
		r.tenant, r.id = ids.New(), ids.New()
		exec(su, `INSERT INTO tenant (id, slug, name, kind, status, version) VALUES ($1, $2, 'T', 'company', 'active', 1)`,
			r.tenant, "tenant-"+string(rune('a'+i)))
		exec(su, `INSERT INTO tenant_app (tenant_id, app_id, status, version) VALUES ($1, $2, 'enabled', 1)`, r.tenant, app)
		exec(su, `INSERT INTO placement (id, tenant_id, app_id, mode, manager, state, version) VALUES ($1, $2, $3, $4, $5,
			$6, $7)`, r.id, r.tenant, app, r.mode, r.manager, r.state, 100+i)
		if r.withSecrets {
			var ownerName, ownerSecret, pendingOwner any
			if r.withOwner {
				ownerName = "notes_owner"
				ownerSecret = seal("owner-password", "placement:"+r.id.String()+":owner")
				pendingOwner = seal("next-owner", "placement:"+r.id.String()+":owner")
			}
			exec(su, `UPDATE placement SET db_server_id = $2, database_name = 'notes_db', schema_name = $3, role_name = $4,
				role_secret = $5, owner_role_name = $6, owner_role_secret = $7, pending_role_secret = $8,
				pending_owner_secret = $9, location_label = 'notes_db', error = 'earlier error', attempts = 2,
				next_attempt_at = now() - interval '1 minute', data_deleted_at = NULL, login_disabled = false,
				access_pending = false, role_limits = '{"connection_limit": 5}',
				password_changed_at = now() - interval '3 days', rotation_attempts = 1,
				rotation_attempt_at = now() - interval '1 second' WHERE id = $1`, r.id, server,
				map[bool]any{true: "t_x", false: nil}[r.mode == "schema"], "notes_role_"+r.mode, seal("runtime-password",
					"placement:"+r.id.String()+":runtime"), ownerName, ownerSecret,
				seal("next-password", "placement:"+r.id.String()+":runtime"), pendingOwner)
		}
	}

	// an older replica's connection, which has these statements prepared when the schema changes under it
	old := connect(t, urls.Runtime)
	asOld := func(tid uuid.UUID, fn func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, old, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true),
				set_config('matura.tenant_id', $1, true)`, tid.String()); err != nil {
				return err
			}
			return fn(tx)
		}); err != nil {
			t.Fatalf("an older replica's statement: %v", err)
		}
	}
	oldWorks := func() {
		t.Helper()
		asOld(rows[1].tenant, func(tx pgx.Tx) error {
			for _, q := range []string{oldRead, oldLock} {
				if _, err := tx.Exec(ctx, q, rows[1].tenant, app); err != nil {
					return err
				}
			}
			var host string
			var secret []byte
			if err := tx.QueryRow(ctx, oldCreds, rows[1].id).Scan(&host, &secret); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, oldAdmin, server)
			return err
		})
	}
	oldWorks()
	before, serversBefore := one(su, allPlacements), one(su, allServers)

	// after the first new file, before maturad migrate has granted anything again
	if err := store.MigrateBefore(ctx, owner, "", "0047"); err != nil {
		t.Fatal(err)
	}
	oldWorks()
	if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
		t.Fatalf("migrating again: %v", err)
	}
	oldWorks()

	// nothing changed in what the old names show, and every row is a binding of the service "main"
	if got := one(su, allPlacements); got != before {
		t.Errorf("placements changed:\n%s\nwas\n%s", got, before)
	}
	if got := one(su, allServers); got != serversBefore {
		t.Errorf("database servers changed:\n%s\nwas\n%s", got, serversBefore)
	}
	if got := one(su, `SELECT count(*)::text FROM binding WHERE service = 'main' AND kind = 'postgres'
		AND main_app_id = app_id`); got != "6" {
		t.Errorf("%s bindings of main, want 6", got)
	}
	if got := one(su, `SELECT string_agg(kind, ',') FROM service_instance`); got != "postgres" {
		t.Errorf("instances: %s", got)
	}

	// this version reads the data, secrets included
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	if err := st.CheckSchema(ctx); err != nil {
		t.Fatal(err)
	}
	a, err := st.GetApp(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if dsn, err := st.DBServerAdminURL(ctx, store.Scope{Operator: true}, keys, server); err != nil ||
		!strings.Contains(dsn, "admin:admin-password@db.example.test:6432") {
		t.Fatalf("admin URL: %v", err)
	}
	servers, err := st.ListDBServers(ctx, store.Scope{Operator: true})
	if err != nil || len(servers) != 1 || servers[0].Status != "draining" || servers[0].Version != 7 {
		t.Fatalf("servers: %+v %v", servers, err)
	}
	for _, r := range rows {
		p, err := st.AppPlacement(ctx, a, r.tenant)
		if err != nil || p.ID != r.id || p.State != r.state || p.Mode != r.mode || p.Manager != r.manager {
			t.Fatalf("placement %s/%s: %+v %v", r.mode, r.state, p, err)
		}
	}
	for _, r := range rows[:2] {
		for _, migrate := range []bool{false, true} {
			c, err := st.PlacementCredentials(ctx, keys, a, r.tenant, migrate)
			want := "runtime-password"
			if migrate && r.withOwner {
				want = "owner-password"
			}
			if err != nil || c.Password != want || c.Host != "db.example.test" {
				t.Fatalf("credentials %s (migrate %v): %+v %v", r.mode, migrate, c, err)
			}
		}
	}
	// the password change that was under way is finished with the password stored before the upgrade
	job, err := st.NextPasswordJob(ctx)
	if err != nil || !job.Pending {
		t.Fatalf("pending password: %+v %v", job, err)
	}
	var told string
	if err := st.ApplyPasswords(ctx, keys, job, func(_, _, runtime, _ string) error { told = runtime; return nil }); err != nil ||
		told != "next-password" {
		t.Fatalf("applying the pending password: %q %v", told, err)
	}

	// an older replica writes: enabling an app (new, and again after a deletion), provisioning, servers
	fresh := ids.New()
	exec(su, `INSERT INTO tenant (id, slug, name, kind, status, version) VALUES ($1, 'fresh', 'F', 'company', 'active', 1)`,
		fresh)
	exec(su, `INSERT INTO tenant_app (tenant_id, app_id, status, version) VALUES ($1, $2, 'enabled', 1)`, fresh, app)
	for _, tid := range []uuid.UUID{fresh, rows[5].tenant} {
		id := ids.New()
		var got uuid.UUID
		asOld(tid, func(tx pgx.Tx) error {
			var skip any
			return tx.QueryRow(ctx, oldEnableApp, id, tid, app, "database", "platform", 200, false, nil).
				Scan(&got, &skip, &skip, &skip, &skip, &skip, &skip, &skip, &skip, &skip, &skip, &skip, &skip)
		})
		p, err := st.AppPlacement(ctx, a, tid)
		if err != nil || p.State != "requested" || p.AppID != app || p.ID != got {
			t.Fatalf("a placement an older replica requested: %+v %v", p, err)
		}
		asOld(tid, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, oldProvisioned, got, server); return err })
		if p, err = st.AppPlacement(ctx, a, tid); err != nil || p.State != "provisioned" {
			t.Fatalf("a placement an older replica provisioned: %+v %v", p, err)
		}
	}
	if got := one(su, `SELECT count(*)::text FROM binding WHERE service = 'main' AND main_app_id = app_id`); got != "7" {
		t.Errorf("%s bindings, want 7", got)
	}
	second := ids.New()
	asOld(uuid.Nil, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO db_server (id, name, host, port, admin_user, admin_secret,
			admin_secret_fingerprint, sslmode, region, dedicated, labels, status, version)
			VALUES ($1, 'pg-two', 'h', 5432, 'a', '\x01', 'f', 'disable', NULL, false, '{}', 'active', 8)`, second); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM db_server WHERE id = $1 FOR UPDATE`, second); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM db_server WHERE id = $1`, second)
		return err
	})
	// row-level security holds through the view
	var n int
	if err := old.QueryRow(ctx, `SELECT count(*) FROM placement`).Scan(&n); err != nil || n != 0 {
		t.Errorf("without a tenant the view shows %d rows (%v)", n, err)
	}
}

func connect(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

// TestUpgradeSpreadsPasswordChanges: migration 0042 gave every password the same age, so all would fall due in one
// second. After the upgrade they fall due over the following 30 days; shared mode's group stays together.
func TestUpgradeSpreadsPasswordChanges(t *testing.T) {
	urls := testdb.NewURLs(t, false)
	const runtimeRole = "matura_test_app"
	owner := connect(t, urls.Owner)
	if err := store.MigrateBefore(ctx, owner, runtimeRole, "0056"); err != nil {
		t.Fatal(err)
	}
	su := connect(t, urls.Super)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := su.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	app, server := ids.New(), ids.New()
	exec(`INSERT INTO app (id, slug, name, client_id, manifest, status, version)
		VALUES ($1, 'notes', 'Notes', 'notes', '{"slug":"notes"}', 'active', 1)`, app)
	exec(`INSERT INTO service_instance (id, name, host, admin_user, admin_secret, status, version)
		VALUES ($1, 'pg', 'db.example.test', 'admin', '\x01', 'active', 1)`, server)
	exec(`INSERT INTO tenant (id, slug, name, kind, status, version)
		SELECT gen_random_uuid(), 'tenant-' || g, 'T', 'company', 'active', 1 FROM generate_series(1, 600) g`)
	exec(`INSERT INTO binding (id, tenant_id, app_id, mode, manager, state, version, instance_id, role_name,
			password_changed_at)
		SELECT gen_random_uuid(), id, $1, CASE WHEN right(slug, 1) = '0' THEN 'shared' ELSE 'database' END, 'platform',
			'ready', 1, $2, 'r', now() FROM tenant`, app, server)
	if err := store.Migrate(ctx, owner, runtimeRole); err != nil {
		t.Fatal(err)
	}
	var days, most, shared int
	var inside bool
	if err := su.QueryRow(ctx, `WITH due AS (SELECT mode, password_changed_at + interval '720 hours' AS at FROM binding)
		SELECT count(DISTINCT date_trunc('day', at)) FILTER (WHERE mode <> 'shared'),
			(SELECT max(n) FROM (SELECT count(*) n FROM due WHERE mode <> 'shared' GROUP BY date_trunc('day', at)) x),
			count(DISTINCT at) FILTER (WHERE mode = 'shared'),
			bool_and(at > now() - interval '1 minute' AND at <= now() + interval '720 hours')
		FROM due`).Scan(&days, &most, &shared, &inside); err != nil {
		t.Fatal(err)
	}
	if days < 28 || most > 60 || shared != 1 || !inside {
		t.Errorf("540 passwords fall due on %d days (at most %d on one), the shared group at %d times, within the period: %v",
			days, most, shared, inside)
	}
}
