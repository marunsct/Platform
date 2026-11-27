// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"strings"
	"testing"
)

// TestSharedRuntimeRoleCannotCreateInPublic: where a server lets PUBLIC create in schema public (PostgreSQL's default
// up to 14, kept by upgraded templates), shared mode's runtime role would plant functions the owner then runs. The
// grant is taken away when a shared tenant is provisioned and by the drift pass, which also reports what the role
// already made.
func TestSharedRuntimeRoleCannotCreateInPublic(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			first := e.tenant("a-"+e.sfx, "")
			e.round(1)
			c := e.credentials(first, false)
			in := e.superIn(c.Database)
			open := func() {
				e.sql(in, `GRANT CREATE ON SCHEMA public TO PUBLIC`)
			}
			refused := func(when string) {
				t.Helper()
				if _, err := e.connect(c).Exec(ctx, `CREATE TABLE planted (id int)`); err == nil {
					t.Errorf("%s: the runtime role created a table in public", when)
					e.sql(in, `DROP TABLE planted`)
				}
			}

			open() // as a database made from such a template
			second := e.tenant("b-"+e.sfx, "")
			e.round(1)
			e.provisioned(second)
			refused("after provisioning")

			open() // as an existing database
			e.sql(e.connect(c), `CREATE FUNCTION public.upper(varchar) RETURNS text LANGUAGE sql AS $$ SELECT 'hijacked' $$`)
			e.driftDue()
			e.round(1)
			refused("after the drift pass")
			if got := e.drifted(first); !strings.Contains(got, "upper") || !strings.Contains(got, c.User) {
				t.Errorf("what the runtime role made is not reported: %q", got)
			}
			var repaired string
			if err := e.su.QueryRow(ctx, `SELECT coalesce(string_agg(data::text, ' '), '') FROM audit_event
				WHERE action = 'binding.drift.repaired'`).Scan(&repaired); err != nil ||
				!strings.Contains(repaired, "create in schema public") {
				t.Errorf("the repair is not audited: %q %v", repaired, err)
			}
			// the owner keeps its right to create, and the runtime role its use of the schema
			e.sql(e.connect(e.credentials(first, true)), `CREATE TABLE item (id int)`)
			e.sql(e.connect(c), `SELECT * FROM item`)

			e.sql(in, `DROP FUNCTION public.upper(varchar)`)
			e.driftDue()
			e.round(1)
			if got := e.drifted(first); got != "" {
				t.Errorf("after removing it: %q", got)
			}
		})
	}
}
