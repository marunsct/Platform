// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestWhatEachModeSeparates holds technical specification §7.9.6 to what a real server does with the credentials
// Matura hands out: Postgres has no privilege for notifications or advisory locks, which belong to a database, and
// lets every role read a database's catalogues.
func TestWhatEachModeSeparates(t *testing.T) {
	for _, mode := range []string{"schema", "database"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t, false)
			e.server("")
			a, b := e.tenant("a-"+e.sfx, mode), e.tenant("b-"+e.sfx, mode)
			e.round(2)
			ca, cb := e.credentials(a, false), e.credentials(b, false)
			one, two := e.connect(ca), e.connect(cb)
			e.sql(two, `CREATE TABLE customers AS SELECT g AS id FROM generate_series(1, 1234) g`, `ANALYZE customers`)
			shared := mode == "schema"
			ask := func(c *pgx.Conn, sql string, args ...any) (b bool) {
				t.Helper()
				if err := c.QueryRow(ctx, sql, args...).Scan(&b); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				return b
			}

			// notifications
			e.sql(one, `LISTEN changed`)
			e.sql(two, `NOTIFY changed, 'of b'`)
			wait, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			n, err := one.WaitForNotification(wait)
			if got := err == nil && n.Payload == "of b"; got != shared {
				t.Errorf("a received b's notification: %v, want %v (%v)", got, shared, err)
			}
			if one.IsClosed() { // waiting out a deadline may close the connection
				one = e.connect(ca)
			}

			// advisory locks
			e.sql(two, `SELECT pg_advisory_lock(42)`)
			if got := !ask(one, `SELECT pg_try_advisory_lock(42)`); got != shared {
				t.Errorf("a is refused the lock b holds: %v, want %v", got, shared)
			}
			// whatever the mode, a can see that the key is held somewhere on the server
			if !ask(one, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND objid = 42
				AND pid <> pg_backend_pid() AND database = (SELECT oid FROM pg_database WHERE datname = $1))`, cb.Database) {
				t.Error("b's lock is not listed in pg_locks")
			}

			// table names, row estimates and sizes
			if got := ask(one, `SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE c.relname = 'customers' AND n.nspname = $1 AND c.reltuples = 1234
					AND pg_relation_size(c.oid) > 0)`, "t_b_"+e.sfx); shared && !got {
				t.Error("a does not read the row estimate and size of b's table")
			}
			if !shared {
				var found int
				if err := one.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname = 'customers'`).Scan(&found); err != nil ||
					found != 0 {
					t.Errorf("a sees b's tables: %d %v", found, err)
				}
				if _, err := one.Exec(ctx, `SELECT pg_database_size($1::name)`, cb.Database); err == nil {
					t.Error("a reads the size of b's database")
				}
				// names are not hidden on a shared server
				if !ask(one, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, cb.Database) ||
					!ask(one, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, cb.User) {
					t.Error("database and role names are listed")
				}
			}
			if _, err := one.Exec(ctx, `SELECT * FROM "t_b_`+e.sfx+`".customers`); err == nil {
				t.Error("a reads b's rows")
			}
		})
	}
}
