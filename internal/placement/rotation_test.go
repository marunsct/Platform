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

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

const period = 24 * time.Hour

// age makes every password older than the rotation period, and a failed change due again.
func (e *env) age() {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE placement SET password_changed_at = now() - interval '25 hours',
		rotation_attempt_at = now()`); err != nil {
		e.t.Fatal(err)
	}
}

// wrongPassword is the database server refusing the password. A server that trusts every connection cannot.
func (e *env) wrongPassword(c store.Credentials) {
	e.t.Helper()
	conn, err := dial(c)
	if err == nil {
		conn.Close(ctx)
		e.t.Fatalf("%s still connects with a replaced password (the test server must check passwords)", c.User)
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "28P01" {
		e.t.Fatalf("%s: %v, want a refused password", c.User, err)
	}
}

func (e *env) expiresIn(c store.Credentials, want time.Duration) {
	e.t.Helper()
	if d := time.Until(c.ExpiresAt); d > want+time.Second || d < want-30*time.Second {
		e.t.Errorf("%s: expires in %s, want about %s", c.User, d, want)
	}
}

// TestPasswordsRotateInPlace: when the rotation period has passed every platform-managed role gets a new password in
// place; sessions already open are not affected, the old password is refused, the credentials call hands out the new
// one and says when it will next be replaced. With a superuser admin and with a managed server's admin.
func TestPasswordsRotateInPlace(t *testing.T) {
	for _, admin := range []string{"superuser", "managed"} {
		t.Run(admin, func(t *testing.T) {
			e := newEnv(t, false)
			if admin == "managed" {
				e.managedServer()
			} else {
				e.server("")
			}
			e.st.SetPasswordRotation(period)
			tenants := map[string]uuid.UUID{}
			for name, plan := range map[string]string{"sh1": "", "sh2": "", "sa": "schema", "da": "database"} {
				tenants[name] = e.tenant(name+"-"+e.sfx, plan)
			}
			e.round(4)
			type held struct {
				runtime, owner store.Credentials
				open           *pgx.Conn
			}
			before := map[string]held{}
			for name, tid := range tenants {
				h := held{runtime: e.credentials(tid, false), owner: e.credentials(tid, true)}
				h.open = e.connect(h.runtime)
				e.expiresIn(h.runtime, period)
				before[name] = h
			}
			e.round(0) // not due

			e.age()
			for _, tid := range tenants { // due and not changed yet: ask again soon
				e.expiresIn(e.credentials(tid, false), time.Minute)
			}
			e.round(3) // sa, da, and shared mode's pair of roles once
			e.round(0)
			after := map[string]store.Credentials{}
			for name, tid := range tenants {
				c, o, was := e.credentials(tid, false), e.credentials(tid, true), before[name]
				if c.Password == was.runtime.Password || o.Password == was.owner.Password {
					t.Errorf("%s: a password was not replaced", name)
				}
				same := was.runtime
				same.Password, same.ExpiresAt = c.Password, c.ExpiresAt
				if c != same {
					t.Errorf("%s: more than the password changed: %+v", name, c)
				}
				e.expiresIn(c, period)
				e.wrongPassword(was.runtime)
				e.wrongPassword(was.owner)
				e.connect(c)
				e.connect(o)
				if err := alive(was.open); err != nil {
					t.Errorf("%s: the open session did not survive: %v", name, err)
				}
				e.provisioned(tid)
				after[name] = c
			}
			if after["sh1"] != after["sh2"] {
				t.Errorf("shared mode's tenants hold different credentials: %+v %+v", after["sh1"], after["sh2"])
			}
			var audited, pending int
			if err := e.su.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_event
				WHERE action = 'placement.password.rotated'), (SELECT count(*) FROM placement
				WHERE pending_role_secret IS NOT NULL OR pending_owner_secret IS NOT NULL)`).Scan(&audited, &pending); err != nil ||
				audited != 4 || pending != 0 {
				t.Errorf("audited %d changes, %d left pending (%v)", audited, pending, err)
			}

			// a tenant that joins shared mode later holds the same password, as old as the others'
			late := e.tenant("sh3-"+e.sfx, "")
			e.round(1)
			if c := e.credentials(late, false); c != after["sh1"] {
				t.Errorf("a later shared tenant: %+v, want %+v", c, after["sh1"])
			}
		})
	}
}

// TestRotationOffAndWaiting: without a rotation period nothing changes and expires_at is an hour ahead; a suspended
// tenant's own role waits for it to return, and a tenant being deleted keeps the password its app holds.
func TestRotationOffAndWaiting(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	asleep := e.tenant("asleep-"+e.sfx, "database")
	gone := e.tenant("gone-"+e.sfx, "schema")
	e.round(2)
	was := e.credentials(asleep, false)
	e.expiresIn(was, time.Hour)
	e.age()
	e.round(0) // rotation is off

	e.st.SetPasswordRotation(period)
	e.act(asleep, "suspend")
	e.act(gone, "delete")
	if _, err := e.su.Exec(ctx, `UPDATE tenant SET purge_after = now() WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	e.age()
	e.round(1) // the suspended role's login only
	var changed int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM placement WHERE password_changed_at > now() - interval '1 hour'`).
		Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("%d passwords changed (%v)", changed, err)
	}
	e.act(asleep, "resume")
	e.age()
	e.round(2) // the login, then the password
	c := e.credentials(asleep, false)
	if c.Password == was.Password {
		t.Error("the resumed tenant's password was not replaced")
	}
	e.connect(c)
}

// TestInterruptedRotationIsFinished: the next password is stored before the server hears of it, so a change that
// stopped at any point is finished with that password; meanwhile expires_at asks the app to come back soon.
func TestInterruptedRotationIsFinished(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	e.st.SetPasswordRotation(period)
	sh := e.tenant("sh-"+e.sfx, "")
	da := e.tenant("da-"+e.sfx, "database")
	e.round(2)
	e.age()
	for range 2 {
		j, err := e.st.NextPasswordJob(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tid, suffix := da, "da"
		if j.Shared {
			tid, suffix = sh, "sh"
		}
		old := e.credentials(tid, false)
		if err := e.st.PreparePasswords(ctx, e.keys, j, "next-"+suffix, "next-owner-"+suffix); err != nil {
			t.Fatal(err)
		}
		// preparing again keeps what was prepared: the server may already have it
		if err := e.st.PreparePasswords(ctx, e.keys, j, "another", "another-owner"); err != nil {
			t.Fatal(err)
		}
		failed := errors.New("the connection was lost")
		if err := e.st.ApplyPasswords(ctx, e.keys, j, func(string, string, string, string) error { return failed }); !errors.Is(err, failed) {
			t.Fatalf("apply: %v", err)
		}
		pending := e.credentials(tid, false)
		if pending.Password != old.Password {
			t.Fatalf("%s: a password the server was not told is handed out", suffix)
		}
		e.expiresIn(pending, time.Minute)
		// the server has the new one, and recording that failed
		if _, err := e.su.Exec(ctx, "ALTER ROLE "+pgx.Identifier{old.User}.Sanitize()+" PASSWORD 'next-"+suffix+"'"); err != nil {
			t.Fatal(err)
		}
		if err := e.st.PasswordFailed(ctx, j, failed); err != nil {
			t.Fatal(err)
		}
		if p := e.placement(tid); p.Error == nil || !strings.Contains(*p.Error, "connection was lost") {
			t.Errorf("%s: the failure is not shown: %+v", suffix, p)
		}
	}
	e.round(0) // not before the retry is due
	if _, err := e.su.Exec(ctx, `UPDATE placement SET rotation_attempt_at = now(), password_changed_at = now()`); err != nil {
		t.Fatal(err)
	}
	e.st.SetPasswordRotation(0) // a change that was started is finished even so
	e.round(2)
	for tid, want := range map[uuid.UUID]string{sh: "next-sh", da: "next-da"} {
		c := e.credentials(tid, false)
		if c.Password != want {
			t.Errorf("password %q, want %q", c.Password, want)
		}
		e.connect(c)
		e.connect(e.credentials(tid, true))
		e.provisioned(tid)
	}
}

// TestCredentialsWaitForAChangeUnderWay: a call made while the server is being told the new password answers with it,
// not with the one being replaced.
func TestCredentialsWaitForAChangeUnderWay(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	e.st.SetPasswordRotation(period)
	tid := e.tenant("busy-"+e.sfx, "database")
	e.round(1)
	user := e.credentials(tid, false).User
	e.age()
	j, err := e.st.NextPasswordJob(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.PreparePasswords(ctx, e.keys, j, "new-one", ""); err != nil {
		t.Fatal(err)
	}
	changing, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- e.st.ApplyPasswords(ctx, e.keys, j, func(role, _, pw, _ string) error {
			if _, err := e.su.Exec(ctx, "ALTER ROLE "+pgx.Identifier{role}.Sanitize()+" PASSWORD '"+pw+"'"); err != nil {
				return err
			}
			close(changing)
			time.Sleep(700 * time.Millisecond)
			return nil
		})
	}()
	select {
	case <-changing:
	case err := <-done:
		t.Fatalf("apply: %v", err)
	}
	c, err := e.st.PlacementCredentials(ctx, e.keys, e.app, tid, false)
	if err != nil || c.User != user || c.Password != "new-one" {
		t.Fatalf("during a change: %q (%v), want the new password", c.Password, err)
	}
	e.connect(c)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// refusingKeys cannot seal anything for one placement, as when its tenant's key is unavailable.
type refusingKeys struct {
	secrets.KeyManager
	placement string
}

func (k refusingKeys) Seal(plain []byte, aad string) ([]byte, error) {
	if k.placement != "" && strings.Contains(aad, k.placement) {
		return nil, errors.New("the key is unavailable")
	}
	return k.KeyManager.Seal(plain, aad)
}

// TestOneUnavailableKeyDoesNotStopSharedRotation: shared mode's other tenants get the new password; the tenant whose
// key is unavailable has none until its key returns, and then the same one.
func TestOneUnavailableKeyDoesNotStopSharedRotation(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	e.st.SetPasswordRotation(period)
	locked := e.tenant("locked-"+e.sfx, "")
	other := e.tenant("other-"+e.sfx, "")
	e.round(2)
	old := e.credentials(other, false)
	e.prov.Keys = refusingKeys{e.keys, e.placement(locked).ID.String()}
	e.age()
	e.round(2) // the change, then a repair that fails
	c := e.credentials(other, false)
	if c.Password == old.Password {
		t.Fatal("the password was not replaced")
	}
	e.connect(c)
	if _, err := e.st.PlacementCredentials(ctx, e.keys, e.app, locked, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a tenant without the password: %v", err)
	}
	e.round(0) // the repair waits before it is tried again
	e.prov.Keys = e.keys
	if _, err := e.su.Exec(ctx, `UPDATE placement SET rotation_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	e.round(0)
	if got := e.credentials(locked, false); got != c {
		t.Fatalf("repaired: %+v, want %+v", got, c)
	}
	if got := e.credentials(locked, true); got.Password == "" {
		t.Fatal("no owner password")
	}
	e.connect(e.credentials(locked, true))
}
