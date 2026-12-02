// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/ids"
)

// TestMigrationBoundsNames: migration 0096 applies to a database that holds longer names, refuses new ones and changes
// to them, and leaves the organisations that have one working: every other change to their rows goes through.
func TestMigrationBoundsNames(t *testing.T) {
	connect := scratchDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := connect()
	if err := applyMigrations(ctx, c, "", "0096"); err != nil {
		t.Fatal(err)
	}
	long, fits := strings.Repeat("x", 300), strings.Repeat("é", 120)
	tenant, other, ws := ids.New(), ids.New(), ids.New()
	exec := func(sql string, args ...any) error {
		_, err := c.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const newTenant = `INSERT INTO tenant (id, slug, name, kind, status, version) VALUES ($1, $2, $3, 'company', 'active', 1)`
	const newWorkspace = `INSERT INTO workspace (id, tenant_id, name, status, version) VALUES ($1, $2, $3, 'active', 1)`
	must(`SELECT set_config('matura.scope', 'operator', false)`)
	must(newTenant, tenant, "long-name", long)
	must(newWorkspace, ws, tenant, long)

	if err := Migrate(ctx, c, ""); err != nil {
		t.Fatalf("migrating with longer names stored: %v", err)
	}
	must(`SELECT set_config('matura.scope', 'operator', false)`)
	refused := func(what, constraint, sql string, args ...any) {
		t.Helper()
		var pg *pgconn.PgError
		if err := exec(sql, args...); !errors.As(err, &pg) || pg.Code != "23514" || pg.ConstraintName != constraint {
			t.Errorf("%s: %v, want a check violation of %s", what, err, constraint)
		}
	}
	refused("a new tenant", "tenant_name_length", newTenant, ids.New(), "too-long", fits+"é")
	refused("a new workspace", "workspace_name_length", newWorkspace, ids.New(), tenant, fits+"é")
	must(newTenant, other, "fits", fits)
	must(newWorkspace, ids.New(), other, fits)
	// the stored longer names stay, and their rows can be changed, also by statements that write the name as it was
	must(`UPDATE tenant SET status = 'suspended', version = 2 WHERE id = $1`, tenant)
	must(`UPDATE tenant SET name = coalesce(NULL, name), plan = NULL WHERE id = $1`, tenant)
	must(`UPDATE workspace SET name = coalesce(NULL, name), status = 'archived' WHERE id = $1`, ws)
	refused("another long name", "tenant_name_length", `UPDATE tenant SET name = $2 WHERE id = $1`, tenant, long+"y")
	refused("a workspace's long name", "workspace_name_length", `UPDATE workspace SET name = $2 WHERE id = $1`, ws, long+"y")
	must(`UPDATE tenant SET name = $2 WHERE id = $1`, tenant, "Short")
	refused("back to the long name", "tenant_name_length", `UPDATE tenant SET name = $2 WHERE id = $1`, tenant, long)
}
