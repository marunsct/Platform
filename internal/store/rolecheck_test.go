// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestRoleCheckReadsOnlyWhatChanged: the provisioner asks every round which role differs from what its tenant asks
// for. The answer does not read every binding, and still follows every change that can make a role differ, whoever
// writes it (a replica of an earlier release runs plain statements).
func TestRoleCheckReadsOnlyWhatChanged(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime+"&pool_max_conns=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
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
	exec(`INSERT INTO plan (id, name, limits) VALUES ('pro', 'Pro', '{}'), ('big', 'Big', '{"postgres":{"connection_limit":9}}')`)
	exec(`INSERT INTO tenant (id, slug, name, kind, status, plan, version) SELECT gen_random_uuid(),
		'tenant-' || g, 'T', 'company', 'active', CASE WHEN g <= 3 THEN 'pro' END, 1 FROM generate_series(1, 5000) g`)
	exec(`INSERT INTO binding (id, tenant_id, app_id, mode, manager, state, version, instance_id, role_name)
		SELECT gen_random_uuid(), id, $1, 'schema', 'platform', 'ready', 1, $2, 'r_' || slug FROM tenant`, app, server)
	exec(`ANALYZE`)

	// next is the role the provisioner would change, applied at once
	next := func() string {
		t.Helper()
		j, err := st.NextRoleJob(ctx, "postgres")
		if errors.Is(err, store.ErrNotFound) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RoleChanging(ctx, j); err != nil {
			t.Fatal(err)
		}
		if err := st.RoleApplied(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j.Role
	}
	all := func() string {
		t.Helper()
		var out []string
		for range 20 {
			r := next()
			if r == "" {
				return strings.Join(out, " ")
			}
			out = append(out, r)
		}
		t.Fatalf("does not settle: %v", out)
		return ""
	}
	if got := all(); got != "" {
		t.Fatalf("nothing differs: %q", got)
	}

	read := func() (n int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		if err := su.QueryRow(ctx, `SELECT coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
			FROM pg_stat_user_tables WHERE relname = 'binding'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := read()
	for range 3 {
		next()
	}
	if n := read() - before; n > 100 {
		t.Errorf("three checks with nothing to do read %d of 5000 bindings", n)
	}

	for _, c := range []struct{ change, want string }{
		{`UPDATE tenant SET status = 'suspended' WHERE slug = 'tenant-7'`, "r_tenant-7"},
		{`UPDATE tenant SET status = 'active' WHERE slug = 'tenant-7'`, "r_tenant-7"},
		{`UPDATE tenant SET plan = 'big' WHERE slug = 'tenant-8'`, "r_tenant-8"},
		{`UPDATE tenant SET entitlement_overrides = '{"postgres":{"connection_limit":3}}' WHERE slug = 'tenant-9'`, "r_tenant-9"},
		{`UPDATE plan SET limits = '{"postgres":{"statement_timeout_ms":1000}}' WHERE id = 'pro'`,
			"r_tenant-1 r_tenant-2 r_tenant-3"},
		{`UPDATE binding SET access_pending = true WHERE role_name = 'r_tenant-10'`, "r_tenant-10"},
		{`UPDATE tenant SET name = 'renamed' WHERE slug = 'tenant-11'`, ""},
	} {
		exec(c.change)
		got := strings.Fields(all())
		if want := strings.Fields(c.want); len(got) != len(want) || !sameSet(got, want) {
			t.Errorf("%s: changed %v, want %v", c.change, got, want)
		}
	}

	// a change that is being made while the check runs is not lost
	tx, err := su.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `UPDATE tenant SET status = 'suspended' WHERE slug = 'tenant-12'`); err != nil {
		t.Fatal(err)
	}
	if got := all(); got != "" {
		t.Errorf("before the commit: %q", got)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := all(); got != "r_tenant-12" {
		t.Errorf("after the commit: %q", got)
	}

	// a role that cannot be changed waits for its retry and holds no other back
	exec(`UPDATE tenant SET status = 'suspended' WHERE slug = 'tenant-13'`)
	j, err := st.NextRoleJob(ctx, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RoleFailed(ctx, j, errors.New("the server is away")); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE tenant SET status = 'suspended' WHERE slug = 'tenant-14'`)
	if got := all(); got != "r_tenant-14" {
		t.Errorf("beside a failed one: %q", got)
	}
	exec(`UPDATE binding SET next_attempt_at = now() WHERE role_name = 'r_tenant-13'`)
	if got := all(); got != "r_tenant-13" {
		t.Errorf("the retry: %q", got)
	}
}

func sameSet(a, b []string) bool {
	seen := map[string]int{}
	for _, x := range a {
		seen[x]++
	}
	for _, x := range b {
		seen[x]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}
