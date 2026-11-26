// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
)

// managedServer registers the test server with an admin that has what a managed Postgres gives one: CREATEDB and
// CREATEROLE, and no superuser.
func (e *env) managedServer() store.DBServer {
	e.t.Helper()
	admin := "pv" + e.sfx + "zz_admin"
	if _, err := e.su.Exec(ctx, "CREATE ROLE "+pgx.Identifier{admin}.Sanitize()+
		" LOGIN NOSUPERUSER CREATEDB CREATEROLE PASSWORD 'managed-test'"); err != nil {
		e.t.Fatal(err)
	}
	return e.register(store.NewDBServer{Name: "managed-" + e.sfx, AdminUser: admin, AdminPassword: "managed-test"})
}

// TestNonSuperuserAdmin: every step of the lifecycle works with an admin that is not a superuser, the second tenant of
// a mode and a retried attempt included.
func TestNonSuperuserAdmin(t *testing.T) {
	e := newEnv(t, false)
	e.managedServer()
	var tenants []uuid.UUID
	for _, mode := range []string{"", "schema", "database"} {
		for _, name := range []string{"a", "b"} {
			tid := e.tenant(name+mode+"-"+e.sfx, mode)
			e.round(1)
			e.provisioned(tid)
			e.connect(e.credentials(tid, false))
			e.connect(e.credentials(tid, true))
			tenants = append(tenants, tid)
		}
	}
	// as if the record of what was created had been lost
	if _, err := e.su.Exec(ctx, `UPDATE placement SET state = 'requested', db_server_id = NULL, database_name = NULL,
		schema_name = NULL, role_name = NULL, role_secret = NULL, owner_role_name = NULL, owner_role_secret = NULL,
		next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	e.round(6)
	for _, tid := range tenants {
		e.provisioned(tid)
		// the owner of a tenant's database or schema creates tables (in database mode, in public)
		conn := e.connect(e.credentials(tid, true))
		if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS t`+tid.String()[24:]+` (id int)`); err != nil {
			t.Errorf("migrating: %v", err)
		}
	}
	// a database-mode retry with the tables in place, and the drops
	for _, tid := range tenants {
		e.deleteTenant(tid)
	}
}
