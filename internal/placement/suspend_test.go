// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/store"
)

func (e *env) act(tid uuid.UUID, do string) {
	e.t.Helper()
	a := store.TenantAction{Do: do, Reason: "unpaid"}
	if do == "delete" {
		a.Grace = time.Hour
	}
	if _, err := e.st.ChangeTenantStatus(ctx, operator, tid, a); err != nil {
		e.t.Fatalf("%s: %v", do, err)
	}
}

// refused is the database server turning a role away because it may not log in.
func (e *env) refused(c store.Credentials) {
	e.t.Helper()
	conn, err := dial(c)
	if err == nil {
		conn.Close(ctx)
		e.t.Fatalf("%s connected to %s", c.User, c.Database)
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "28000" {
		e.t.Fatalf("%s: %v, want a refused login", c.User, err)
	}
}

func alive(c *pgx.Conn) error {
	_, err := c.Exec(ctx, `SELECT 1`)
	return err
}

// TestSuspensionClosesTheTenantsRole: suspending a tenant in schema or database mode ends its role's sessions and
// refuses new ones, and resuming reverses it; the credentials call refuses a suspended tenant in every mode; other
// tenants, the shared ones included, notice nothing. With a superuser admin and with a managed server's admin.
func TestSuspensionClosesTheTenantsRole(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			tenants := map[string]uuid.UUID{}
			for name, plan := range map[string]string{"sa": "schema", "sb": "schema", "da": "database", "db": "database",
				"sh1": "", "sh2": ""} {
				tenants[name] = e.tenant(name+"-"+e.sfx, plan)
			}
			e.round(6)
			creds, open := map[string]store.Credentials{}, map[string]*pgx.Conn{}
			for name, tid := range tenants {
				creds[name] = e.credentials(tid, false)
				open[name] = e.connect(creds[name])
			}
			second := e.connect(creds["da"]) // every session goes, not one
			suspended := []string{"sa", "da", "sh1"}
			for _, name := range suspended {
				e.act(tenants[name], "suspend")
				for _, migrate := range []bool{false, true} {
					if _, err := e.st.PlacementCredentials(ctx, e.keys, e.app, tenants[name], migrate); !errors.Is(err,
						store.ErrTenantSuspended) {
						t.Errorf("%s credentials (migrate %v) while suspended: %v", name, migrate, err)
					}
				}
			}
			e.round(2) // sa and da: shared mode has no role of the tenant's own
			e.round(0)
			for _, name := range []string{"sa", "da"} {
				e.refused(creds[name])
				if alive(open[name]) == nil {
					t.Errorf("%s: the open session survived the suspension", name)
				}
				if p := e.placement(tenants[name]); p.State != "provisioned" || p.Error != nil {
					t.Errorf("%s: %+v", name, p)
				}
			}
			if alive(second) == nil {
				t.Error("da: a second session survived")
			}
			for _, name := range []string{"sb", "db", "sh1", "sh2"} {
				if err := alive(open[name]); err != nil {
					t.Errorf("%s: session lost: %v", name, err)
				}
				e.connect(creds[name])
			}
			for _, name := range []string{"sb", "db", "sh2"} {
				e.credentials(tenants[name], false)
			}

			for _, name := range suspended {
				e.act(tenants[name], "resume")
			}
			// until the role may log in again, no password the server would refuse is handed out
			for _, name := range []string{"sa", "da"} {
				for _, migrate := range []bool{false, true} {
					if _, err := e.st.PlacementCredentials(ctx, e.keys, e.app, tenants[name], migrate); !errors.Is(err,
						store.ErrConflict) {
						t.Errorf("%s credentials (migrate %v) before its role is open again: %v", name, migrate, err)
					}
				}
			}
			e.credentials(tenants["sh1"], false) // shared mode's roles were never closed
			e.round(2)
			for _, name := range suspended {
				c := e.credentials(tenants[name], false)
				was := creds[name]
				was.ExpiresAt = c.ExpiresAt
				if c != was {
					t.Errorf("%s: credentials changed over a suspension: %+v", name, c)
				}
				e.connect(c)
			}
			var n int
			if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action IN
				('placement.access.suspended', 'placement.access.resumed')`).Scan(&n); err != nil || n != 4 {
				t.Errorf("audited %d changes (%v), want 4", n, err)
			}
		})
	}
}

// TestRoleStaysClosedUntilTheTenantReturns: a tenant waiting for deletion is closed like a suspended one, a restore
// to suspended keeps it closed, and a tenant being deleted is opened again so that the app can remove its data.
func TestRoleStaysClosedUntilTheTenantReturns(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	tid := e.tenant("gone-"+e.sfx, "database")
	e.round(1)
	c := e.credentials(tid, false)

	e.act(tid, "delete")
	e.round(1)
	e.refused(c)
	if _, err := e.st.PlacementCredentials(ctx, e.keys, e.app, tid, false); !errors.Is(err, store.ErrTenantSuspended) {
		t.Fatalf("credentials while pending deletion: %v", err)
	}
	e.act(tid, "restore")
	e.round(1)
	e.connect(c).Close(ctx)

	e.act(tid, "suspend")
	e.round(1)
	e.act(tid, "delete")
	e.act(tid, "restore") // back to suspended
	e.round(0)
	e.refused(c)

	e.act(tid, "delete")
	if _, err := e.su.Exec(ctx, `UPDATE tenant SET purge_after = now() WHERE id = $1`, tid); err != nil {
		t.Fatal(err)
	}
	if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	e.round(1)
	e.connect(c).Close(ctx)
	if _, err := e.st.PlacementDataDeleted(ctx, e.app, tid); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	if db, role := e.exists(c.Database, c.User); db || role {
		t.Fatalf("after the drop: database %v, role %v", db, role)
	}
}

// TestSuspensionCatchesUp: a tenant suspended before its storage exists is closed once it does; a change interrupted
// halfway is applied again, whatever the tenant's status has become; and one that fails is retried within minutes.
func TestSuspensionCatchesUp(t *testing.T) {
	e := newEnv(t, false)
	server := e.server("")
	tid := e.tenant("early-"+e.sfx, "schema")
	e.act(tid, "suspend")
	e.round(2) // created, then closed
	var role string
	login := func() (ok bool) {
		t.Helper()
		if err := e.su.QueryRow(ctx, `SELECT rolcanlogin FROM pg_roles WHERE rolname = $1`, role).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if err := e.su.QueryRow(ctx, `SELECT role_name FROM placement WHERE tenant_id = $1`, tid).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if login() {
		t.Fatal("the role of a suspended tenant can log in")
	}

	// the server was changed and the record of it lost, then the tenant resumed
	e.act(tid, "resume")
	e.round(1)
	if _, err := e.su.Exec(ctx, `ALTER ROLE `+pgx.Identifier{role}.Sanitize()+` NOLOGIN`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.su.Exec(ctx, `UPDATE placement SET access_pending = true WHERE tenant_id = $1`, tid); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	if !login() {
		t.Fatal("an interrupted suspension left the role closed")
	}

	if _, err := e.su.Exec(ctx, `UPDATE db_server SET port = 1 WHERE id = $1`, server.ID); err != nil {
		t.Fatal(err)
	}
	e.act(tid, "suspend")
	e.round(1)
	p := e.placement(tid)
	var wait time.Duration
	if err := e.su.QueryRow(ctx, `SELECT next_attempt_at - now() FROM placement WHERE tenant_id = $1`, tid).
		Scan(&wait); err != nil {
		t.Fatal(err)
	}
	if p.State != "provisioned" || p.Error == nil || !strings.Contains(*p.Error, "connect to database server") ||
		wait <= 0 || wait > time.Minute {
		t.Fatalf("after a failed suspension: %+v, next in %s", p, wait)
	}
	e.round(0)
	if _, err := e.su.Exec(ctx, `UPDATE db_server SET port = $2 WHERE id = $1`, server.ID, server.Port); err != nil {
		t.Fatal(err)
	}
	e.due()
	e.round(1)
	if p := e.placement(tid); p.Error != nil || login() {
		t.Fatalf("after the retry: %+v, can log in %v", p, login())
	}
}

// TestResumeDuringASuspension: a tenant resumed while its role is still being disabled gets no credentials until the
// role is open again; a change of limits alone never withholds them.
func TestResumeDuringASuspension(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	tid := e.tenant("quick-"+e.sfx, "schema")
	e.round(1)
	c := e.credentials(tid, false)

	limits := func(raw string) {
		t.Helper()
		if _, err := e.su.Exec(ctx, `UPDATE tenant SET entitlement_overrides = $2::jsonb WHERE id = $1`, tid,
			raw); err != nil {
			t.Fatal(err)
		}
	}
	limits(`{"postgres": {"connection_limit": 7}}`)
	j, err := e.st.NextRoleJob(ctx)
	if err != nil || j.Disabled || !j.SetLimits {
		t.Fatalf("job %+v, %v", j, err)
	}
	if err := e.st.RoleChanging(ctx, j); err != nil {
		t.Fatal(err)
	}
	e.credentials(tid, false) // the limits are being changed, or that failed: the tenant is served
	limits(`{}`)              // and what may be half applied is applied again, though the plan asks what it asked before
	if again, err := e.st.NextRoleJob(ctx); err != nil || !again.SetLimits {
		t.Fatalf("an interrupted change of limits is forgotten: %+v, %v", again, err)
	}
	e.round(1)

	e.act(tid, "suspend")
	j, err = e.st.NextRoleJob(ctx)
	if err != nil || !j.Disabled {
		t.Fatalf("job %+v, %v", j, err)
	}
	if err := e.st.RoleChanging(ctx, j); err != nil {
		t.Fatal(err)
	}
	// the provisioner has closed the login and is still ending sessions
	if _, err := e.su.Exec(ctx, `ALTER ROLE `+pgx.Identifier{c.User}.Sanitize()+` NOLOGIN`); err != nil {
		t.Fatal(err)
	}
	e.act(tid, "resume")
	if _, err := e.st.PlacementCredentials(ctx, e.keys, e.app, tid, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("credentials while the role may be closed: %v", err)
	}
	e.round(1)
	e.connect(e.credentials(tid, false))
}
