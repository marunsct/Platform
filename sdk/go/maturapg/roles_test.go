// SPDX-License-Identifier: Apache-2.0

package maturapg_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/sdk/go/maturapg"
)

func TestRolePermissionsReadsTheRoleTable(t *testing.T) {
	pool, _ := contractDB(t)
	ctx := context.Background()
	role := func(name, status string, perms ...string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO matura_app_role (name, permissions, status, version, updated_at)
			VALUES ($1, $2, $3, 1, now()) ON CONFLICT (name) DO UPDATE SET permissions = excluded.permissions`,
			name, perms, status); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	source := maturapg.RolePermissionsAt(pool, func() time.Time { return now })
	check := func(want ...string) {
		t.Helper()
		got, err := source(ctx, []string{"reader", "gone", "unknown"})
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%v, %v, want %v", got, err, want)
		}
	}
	role("reader", "active", "note.read")
	role("gone", "deleted", "note.delete")
	check("note.read")
	role("reader", "active", "note.read", "note.list")
	now = now.Add(59 * time.Second)
	check("note.read") // from memory
	now = now.Add(time.Second)
	check("note.read", "note.list")
	now = now.Add(time.Minute)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := source(stopped, []string{"reader"}); err == nil {
		t.Fatal("a table that cannot be read gave permissions")
	}
	check("note.read", "note.list")
}

// loginAs returns a pool of a new role with these attributes on the database at address.
func loginAs(t *testing.T, owner *pgxpool.Pool, address, attributes string, grants ...string) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	role := randomName("matura_role_")
	if _, err := owner.Exec(ctx, `CREATE ROLE `+role+` LOGIN PASSWORD 'x' `+attributes); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = owner.Exec(ctx, `DROP OWNED BY `+role)
		_, _ = owner.Exec(ctx, `DROP ROLE `+role)
	})
	for _, g := range grants {
		if _, err := owner.Exec(ctx, strings.ReplaceAll(g, "ROLE", role)); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(address)
	u.User = url.UserPassword(role, "x")
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, role
}

func TestCheckRuntimeRole(t *testing.T) {
	super, address := contractDB(t)
	ctx := context.Background()
	runtime, _ := loginAs(t, super, address, "", `GRANT SELECT ON matura_tenant TO ROLE`)
	bypass, _ := loginAs(t, super, address, "BYPASSRLS")
	owner, ownerRole := loginAs(t, super, address, "", `ALTER TABLE matura_tenant OWNER TO ROLE`)
	member, _ := loginAs(t, super, address, "", `GRANT `+ownerRole+` TO ROLE`)
	for name, c := range map[string]struct {
		pool *pgxpool.Pool
		why  string
	}{"runtime": {runtime, ""}, "superuser": {super, "superuser"}, "bypass": {bypass, "BYPASSRLS"},
		"owner": {owner, "owns matura_tenant"}, "member of the owner": {member, "owns matura_tenant"}} {
		err := maturapg.CheckRuntimeRole(ctx, c.pool)
		if c.why == "" && err != nil || c.why != "" && (!errors.Is(err, maturapg.ErrRuntimeRole) ||
			!strings.Contains(err.Error(), c.why)) {
			t.Errorf("%s: %v", name, err)
		}
	}

	var logged bytes.Buffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(was)
	use := func(pool *pgxpool.Pool) int {
		t.Helper()
		logged.Reset()
		for range 2 {
			if err := maturapg.WithTenant(ctx, pool, T1, func(pgx.Tx) error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		return strings.Count(logged.String(), "level=ERROR")
	}
	if n := use(runtime); n != 0 {
		t.Errorf("runtime role: logged %d errors", n)
	}
	if n := use(owner); n != 1 {
		t.Errorf("owner: logged %d errors, want 1", n)
	}
	maturapg.AllowOwnerRole(bypass)
	if n := use(bypass); n != 0 {
		t.Errorf("allowed: logged %d errors", n)
	}
}
