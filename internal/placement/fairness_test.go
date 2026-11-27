// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
)

// fakeEnv is an environment whose bindings are of another engine, served by a driver that keeps everything in memory,
// with this many instances of it.
func fakeEnv(t *testing.T, instances int) (*env, *fake, []uuid.UUID) {
	t.Helper()
	e := newEnv(t, false)
	var at []uuid.UUID
	for i := range instances {
		id := ids.New()
		if _, err := e.su.Exec(ctx, `INSERT INTO service_instance (id, kind, name, host, admin_user, admin_secret, status, version)
			VALUES ($1, 'valkey', $2, 'nowhere.invalid', 'x', '\x01', 'active', 1)`, id, "cache-"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
		at = append(at, id)
	}
	f := &fake{logins: map[uuid.UUID]placement.Login{}, passwords: map[string]string{}}
	e.prov.Drivers = map[string]placement.Driver{"valkey": f}
	e.st.SetPasswordRotation(period)
	return e, f, at
}

func (e *env) fakeTenant(name string) uuid.UUID {
	e.t.Helper()
	tid := e.tenant(name+"-"+e.sfx, "schema")
	if _, err := e.su.Exec(ctx, `UPDATE binding SET kind = 'valkey' WHERE tenant_id = $1`, tid); err != nil {
		e.t.Fatal(err)
	}
	return tid
}

func (f *fake) first(prefix string) int {
	return slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// TestProvisioningDoesNotWaitForABacklog: a new tenant's storage is not made after every password that is due has been
// changed, nor after every login that is to change.
func TestProvisioningDoesNotWaitForABacklog(t *testing.T) {
	e, f, _ := fakeEnv(t, 1)
	var tenants []uuid.UUID
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		tenants = append(tenants, e.fakeTenant(name))
	}
	e.round(10)

	e.age()
	late := e.fakeTenant("late")
	f.calls = nil
	e.round(11)
	if made, changed := f.first("ensure"), f.count("set "); made < 0 || changed != 10 ||
		made > slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "set ") })+2 {
		t.Errorf("the new tenant waited behind the passwords: %v", f.calls)
	}
	e.provisioned(late)

	// logins go first, a few at a time: a suspension does not wait behind storage, and storage is still made
	for _, tid := range tenants {
		e.act(tid, "suspend")
	}
	later := e.fakeTenant("later")
	f.calls = nil
	e.round(11)
	made := f.first("ensure")
	if made < 1 || made > 5 || !strings.HasPrefix(f.calls[0], "suspend ") {
		t.Errorf("the new tenant's place among %d suspensions: %d of %v", f.count("suspend "), made, f.calls)
	}
	e.provisioned(later)
}

// down is a driver whose server cannot be connected to at one instance.
type down struct {
	*fake
	at       uuid.UUID
	attempts int
}

func (d *down) Rotate(c context.Context, instance uuid.UUID, change func(placement.SetPasswords) error) error {
	if instance == d.at {
		d.attempts++
		return errors.New("connect: timed out")
	}
	return d.fake.Rotate(c, instance, change)
}

// TestAServerThatIsDownIsNotTriedForEveryPassword: each attempt on it may take the whole connection timeout, so the
// other passwords due there wait, and those of other servers are changed.
func TestAServerThatIsDownIsNotTriedForEveryPassword(t *testing.T) {
	e, f, at := fakeEnv(t, 2)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		e.fakeTenant(name)
	}
	e.round(8)
	d := &down{fake: f, at: at[0]}
	e.prov.Drivers = map[string]placement.Driver{"valkey": d}
	e.age()
	f.calls = nil
	e.round(5) // the four on the other server, and one attempt at the one that is down
	if d.attempts != 1 || f.count("set ") != 4 {
		t.Fatalf("%d attempts on the server that is down, %d passwords changed elsewhere", d.attempts, f.count("set "))
	}
	e.round(0) // nor the next one at once
	// the others there are still due, untouched, for when it is back
	var waiting int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM binding WHERE instance_id = $1 AND rotation_attempts = 0
		AND password_changed_at < now() - interval '24 hours'`, at[0]).Scan(&waiting); err != nil || waiting != 3 {
		t.Fatalf("%d waiting (%v)", waiting, err)
	}
	// a provisioner that takes over tries again
	e.prov = &placement.Provisioner{Store: e.st, Keys: e.keys, Drivers: map[string]placement.Driver{"valkey": f}}
	e.round(3)
}
