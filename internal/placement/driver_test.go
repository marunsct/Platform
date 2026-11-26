// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// fake is a driver for an engine that is not Postgres: it keeps what it "made" in memory.
type fake struct {
	calls     []string
	logins    map[uuid.UUID]placement.Login // by binding
	passwords map[string]string             // by role
	fail      error
}

func (f *fake) note(format string, a ...any) { f.calls = append(f.calls, fmt.Sprintf(format, a...)) }

func (f *fake) Check(context.Context, uuid.UUID) (store.ServerCheck, error) {
	return store.ServerCheck{OK: true}, nil
}

func (f *fake) Admit(j store.PlacementJob) error {
	f.note("admit %s", j.Mode)
	return nil
}

func (f *fake) Ensure(_ context.Context, _ uuid.UUID, j store.PlacementJob, l placement.Login) (store.Provisioned, error) {
	f.note("ensure %s", j.Mode)
	if f.fail != nil {
		return store.Provisioned{}, f.fail
	}
	out := store.Provisioned{Database: "ns-" + j.Mode, Label: "ns-" + j.Mode, Role: "fake-" + j.Mode,
		RolePassword: l.Password}
	if j.Mode != "shared" {
		out.Role += "-" + j.TenantID.String()
	} else { // one owner too, as for an engine that has one
		out.Owner, out.OwnerPassword = "fake-owner", l.OwnerPassword
	}
	f.logins[j.ID] = l
	f.passwords[out.Role] = l.Password
	return out, nil
}

func (f *fake) Suspend(_ context.Context, j store.RoleJob) error {
	f.note("suspend %s", j.Role)
	return nil
}

func (f *fake) Resume(_ context.Context, j store.RoleJob) error {
	f.note("resume %s", j.Role)
	return nil
}

func (f *fake) Rotate(_ context.Context, _ uuid.UUID, change func(placement.SetPasswords) error) error {
	f.note("rotate")
	return change(func(role, owner, password, _ string) error {
		f.note("set %s %s", role, owner)
		f.passwords[role] = password
		return nil
	})
}

func (f *fake) Drop(_ context.Context, j store.PlacementJob) error {
	f.note("drop %s", j.Mode)
	return nil
}

func (f *fake) Observe(_ context.Context, j store.DriftJob) ([]placement.Finding, error) {
	f.note("observe %s", j.Mode)
	return nil, nil
}

func (f *fake) count(prefix string) (n int) {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// TestLoopIsEngineNeutral: bindings of another engine go through their whole life by that engine's driver alone, and
// a provisioner without the driver leaves them as they are.
func TestLoopIsEngineNeutral(t *testing.T) {
	e := newEnv(t, false)
	instance := ids.New()
	// an instance nothing could connect to
	if _, err := e.su.Exec(ctx, `INSERT INTO service_instance (id, kind, name, host, admin_user, admin_secret, status, version)
		VALUES ($1, 'valkey', 'cache', 'nowhere.invalid', 'x', '\x01', 'active', 1)`, instance); err != nil {
		t.Fatal(err)
	}
	e.st.SetPasswordRotation(period)
	one, two := e.tenant("one-"+e.sfx, ""), e.tenant("two-"+e.sfx, "")
	own := e.tenant("own-"+e.sfx, "schema")
	if _, err := e.su.Exec(ctx, `UPDATE binding SET kind = 'valkey'`); err != nil {
		t.Fatal(err)
	}

	e.prov.Drivers = map[string]placement.Driver{"postgres": &placement.Postgres{Store: e.st, Keys: e.keys}}
	e.round(0) // a provisioner that has only Postgres does not touch them
	if p := e.placement(one); p.State != "requested" || p.Error != nil {
		t.Fatalf("a binding of an engine without a driver: %+v", p)
	}

	f := &fake{logins: map[uuid.UUID]placement.Login{}, passwords: map[string]string{}}
	e.prov = &placement.Provisioner{Store: e.st, Keys: e.keys, Drivers: map[string]placement.Driver{"valkey": f}}
	f.fail = errors.New("the engine is down")
	e.round(3)
	if p := e.placement(one); p.State != "failed" || p.Error == nil || !strings.Contains(*p.Error, "engine is down") {
		t.Fatalf("a failed step: %+v", p)
	}
	f.fail = nil
	e.due()
	e.round(3)
	for _, tid := range []uuid.UUID{one, two, own} {
		if p := e.provisioned(tid); *p.DBServerID != instance {
			t.Fatalf("provisioned on %v", p.DBServerID)
		}
	}
	a, b := f.logins[e.placement(one).ID], f.logins[e.placement(two).ID]
	if a != b || a.Password == "" || a.OwnerPassword == "" || f.logins[e.placement(own).ID].OwnerPassword != "" {
		t.Fatalf("logins: shared %+v and %+v, own %+v", a, b, f.logins[e.placement(own).ID])
	}

	role := "fake-schema-" + own.String()
	f.calls = nil
	e.act(own, "suspend")
	e.round(1)
	e.act(own, "resume")
	e.round(1)
	if !slices.Equal(f.calls, []string{"suspend " + role, "resume " + role}) {
		t.Fatalf("suspend and resume: %v", f.calls)
	}

	f.calls = nil
	was := f.passwords[role]
	e.age()
	e.round(2) // the tenant's own login, and the shared pair once
	if f.count("rotate") != 2 || f.count("set "+role) != 1 || f.count("set fake-shared fake-owner") != 1 ||
		f.passwords[role] == was {
		t.Fatalf("rotation: %v", f.calls)
	}

	f.calls = nil
	if _, err := e.st.ChangeTenantStatus(ctx, operator, own,
		store.TenantAction{Do: "delete", Grace: time.Nanosecond}); err != nil {
		t.Fatal(err)
	}
	if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if _, err := e.st.PlacementDataDeleted(ctx, e.app, own); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	if p := e.placement(own); p.State != "deleted" || f.count("drop schema") != 1 {
		t.Fatalf("drop: %+v %v", p, f.calls)
	}
}
