// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// privileges lists who may do what with the schema's objects, a missing list read as PostgreSQL's default for it.
const privileges = `SELECT format('%s %s: %s may %s', kind, name,
		CASE grantee WHEN 0 THEN 'PUBLIC' ELSE grantee::regrole::text END, privilege_type)
	FROM (
		SELECT 'schema' AS kind, n.nspname::text AS name, a.grantee, a.privilege_type FROM pg_namespace n,
			aclexplode(coalesce(n.nspacl, acldefault('n', n.nspowner))) a WHERE n.nspname = 'public'
		UNION ALL SELECT 'function', p.oid::regprocedure::text, a.grantee, a.privilege_type FROM pg_proc p,
			aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a WHERE p.pronamespace = 'public'::regnamespace
		UNION ALL SELECT 'relation', c.relname::text, a.grantee, a.privilege_type FROM pg_class c,
			aclexplode(coalesce(c.relacl, acldefault(CASE c.relkind WHEN 'S' THEN 's'::"char" ELSE 'r'::"char" END,
				c.relowner))) a
			WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
		UNION ALL SELECT 'column', c.relname || '.' || t.attname, a.grantee, a.privilege_type
			FROM pg_attribute t JOIN pg_class c ON c.oid = t.attrelid, aclexplode(t.attacl) a
			WHERE c.relnamespace = 'public'::regnamespace
		UNION ALL SELECT 'type', t.typname::text, a.grantee, a.privilege_type FROM pg_type t,
			aclexplode(coalesce(t.typacl, acldefault('T', t.typowner))) a WHERE t.typnamespace = 'public'::regnamespace
	) p ORDER BY 1`

// TestMigrateRepairsRestoredPrivileges: a dump leaves out privileges (scripts/backup.sh), so a restored database has
// PostgreSQL's defaults, under which PUBLIC may execute every function. Migrating it, again too, leaves exactly the
// privileges a fresh migration leaves: a migration that takes a privilege back must have Migrate take it back.
func TestMigrateRepairsRestoredPrivileges(t *testing.T) {
	ctx := context.Background()
	urls := testdb.NewURLs(t, true)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	defer su.Close(ctx)
	owner, err := pgx.Connect(ctx, urls.Owner)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	runtime, err := pgx.Connect(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(ctx)
	var role string
	if err := runtime.QueryRow(ctx, `SELECT current_user::text`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	snapshot := func() []string {
		t.Helper()
		rows, err := su.Query(ctx, privileges)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	fresh := snapshot()

	for _, stmt := range []string{
		`UPDATE pg_proc SET proacl = NULL WHERE pronamespace = 'public'::regnamespace`,
		`UPDATE pg_class SET relacl = NULL WHERE relnamespace = 'public'::regnamespace`,
		`UPDATE pg_type SET typacl = NULL WHERE typnamespace = 'public'::regnamespace`,
		`UPDATE pg_attribute SET attacl = NULL WHERE attrelid IN
			(SELECT oid FROM pg_class WHERE relnamespace = 'public'::regnamespace)`,
		`REVOKE USAGE ON SCHEMA public FROM ` + pgx.Identifier{role}.Sanitize(),
	} {
		if _, err := su.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	for _, run := range []string{"after a restore", "migrating again"} {
		if err := store.Migrate(ctx, owner, role); err != nil {
			t.Fatal(err)
		}
		got := snapshot()
		for _, p := range got {
			if !slices.Contains(fresh, p) {
				t.Errorf("%s, more open than a fresh migration: %s", run, p)
			}
		}
		for _, p := range fresh {
			if !slices.Contains(got, p) {
				t.Errorf("%s, missing: %s", run, p)
			}
		}
	}
}
