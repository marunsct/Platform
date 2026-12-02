// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestPasswordJobsDoNotReadEveryBinding: the provisioner asks for the next password change on every turn, so with
// 10,000 bindings of which few are due neither query reads them all, and both still find the ones that are.
func TestPasswordJobsDoNotReadEveryBinding(t *testing.T) {
	urls := testdb.NewURLs(t, true)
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
	exec(`INSERT INTO service_instance (id, kind, name, host, port, admin_user, admin_secret, status, version)
		VALUES ($1, 'postgres', 'pg', 'db.invalid', 5432, 'admin', '\x01', 'active', 1)`, server)
	exec(`INSERT INTO tenant (id, slug, name, kind, status, version)
		SELECT gen_random_uuid(), 'seed-' || n, 'T', 'company', 'active', 1 FROM generate_series(1, 10000) n`)
	// half have logins of their own, half share the app's; none is due
	exec(`INSERT INTO binding (id, tenant_id, app_id, service, mode, manager, state, version, instance_id, role_name,
			role_secret)
		SELECT gen_random_uuid(), t.id, $1, 'main', CASE WHEN right(t.slug, 1) < '5' THEN 'database' ELSE 'shared' END,
			'platform', 'ready', 1, $2, 'r', '\x01' FROM tenant t`, app, server)
	exec(`ANALYZE`)

	own, shared := store.PasswordQueries()
	runtime := connect(t, urls.Runtime)
	args := []any{[]string{"postgres"}, true, "86400 seconds", []uuid.UUID{}}
	inScope := func(f func(pgx.Tx)) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, runtime, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			f(tx)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	plans := func(when string) {
		t.Helper()
		for name, query := range map[string]string{"own": own, "shared": shared} {
			inScope(func(tx pgx.Tx) {
				rows, err := tx.Query(ctx, "EXPLAIN "+query, args...)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				plan := strings.Join(lines, "\n")
				if strings.Contains(plan, "Seq Scan on binding") || !strings.Contains(plan, "binding_") {
					t.Errorf("%s, the %s query reads every binding:\n%s", when, name, plan)
				}
			})
		}
	}
	found := func(query string) (n int) {
		t.Helper()
		inScope(func(tx pgx.Tx) {
			rows, err := tx.Query(ctx, query, args...)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				n++
			}
			if rows.Err() != nil {
				t.Fatal(rows.Err())
			}
		})
		return n
	}
	plans("with nothing due")
	if found(own) != 0 || found(shared) != 0 {
		t.Fatalf("found work where there is none: %d %d", found(own), found(shared))
	}
	// a few fall due, one has a change to finish, and one shared binding lacks the password
	exec(`UPDATE binding SET password_changed_at = now() - interval '2 days'
		WHERE id IN (SELECT id FROM binding WHERE mode = 'database' ORDER BY id LIMIT 3)`)
	exec(`ANALYZE binding`)
	plans("with a few due")
	if found(own) != 1 || found(shared) != 0 {
		t.Fatalf("own logins due: %d %d", found(own), found(shared))
	}
	exec(`UPDATE binding SET role_secret = NULL WHERE id = (SELECT id FROM binding WHERE mode = 'shared' LIMIT 1)`)
	if found(shared) != 1 {
		t.Fatal("a shared binding without the password was not found")
	}
}
