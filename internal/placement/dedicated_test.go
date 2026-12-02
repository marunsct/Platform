// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// plan creates a database-mode plan, dedicated or not.
func (e *env) plan(id string, dedicated bool) {
	e.t.Helper()
	mode := "database"
	if _, err := e.st.PutPlan(ctx, operator, store.Plan{ID: id, DataModeRequired: &mode, Dedicated: dedicated}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) assign(tid, server uuid.UUID) error {
	_, err := e.st.AssignDBServer(ctx, operator, tid, e.app.Slug, server)
	return err
}

func (e *env) waiting(tid uuid.UUID) {
	e.t.Helper()
	p := e.placement(tid)
	if p.State != "requested" || !p.Dedicated || p.DBServerID != nil || p.Error == nil ||
		!strings.Contains(*p.Error, "waiting for an operator to assign a dedicated database server") {
		msg := ""
		if p.Error != nil {
			msg = *p.Error
		}
		e.t.Fatalf("placement %s %q (dedicated %v, server %v), want requested and waiting", p.State, msg, p.Dedicated,
			p.DBServerID)
	}
}

func isInvalid(err error) bool {
	var inv *store.InvalidError
	return errors.As(err, &inv)
}

// TestDedicatedTenantWaitsForItsServer: a tenant on a dedicated plan stays requested, saying why, until an operator
// assigns a dedicated server; its storage is then created on that server and no other, no second tenant gets onto it,
// and no tenant that is not dedicated is ever placed there.
func TestDedicatedTenantWaitsForItsServer(t *testing.T) {
	e := newEnv(t, false)
	pooled := e.serverNamed("pooled-"+e.sfx, false)
	own := e.serverNamed("own-"+e.sfx, true)
	e.plan("silo", true)

	silo := e.tenant("silo-"+e.sfx, "silo")
	e.round(0)
	e.waiting(silo)
	if _, err := e.st.PlacementCredentials(ctx, e.keys, e.app, silo, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("credentials while waiting: %v", err)
	}
	if err := e.assign(silo, pooled.ID); !isInvalid(err) {
		t.Fatalf("a shared server assigned to a dedicated tenant: %v", err)
	}
	if err := e.assign(silo, uuid.New()); !isInvalid(err) {
		t.Fatalf("a server that does not exist: %v", err)
	}
	e.waiting(silo)

	// a tenant that is not dedicated goes to the shared server, however empty the dedicated one is
	var others []uuid.UUID
	for _, name := range []string{"p1", "p2"} {
		others = append(others, e.tenant(name+"-"+e.sfx, "database"))
	}
	late := e.tenant("late-"+e.sfx, "") // shared mode
	e.round(3)
	for _, tid := range append(others, late) {
		if p := e.provisioned(tid); p.Dedicated || *p.DBServerID != pooled.ID {
			t.Fatalf("a tenant that is not dedicated landed on %v (dedicated %v)", p.DBServerID, p.Dedicated)
		}
	}
	waits := e.tenant("waits-"+e.sfx, "database")
	if err := e.assign(waits, own.ID); !isInvalid(err) {
		t.Fatalf("a dedicated server assigned to another tenant: %v", err)
	}
	e.round(1)

	if err := e.assign(silo, own.ID); err != nil {
		t.Fatal(err)
	}
	if p := e.placement(silo); p.State != "requested" || p.Error != nil || *p.DBServerID != own.ID {
		t.Fatalf("after assigning: %+v", p)
	}
	e.round(1)
	if p := e.provisioned(silo); *p.DBServerID != own.ID {
		t.Fatalf("the dedicated tenant landed on %v, want %s", p.DBServerID, own.ID)
	}
	e.connect(e.credentials(silo, false))
	if err := e.assign(silo, own.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("assigning storage that exists: %v", err)
	}

	// the same tenant's other apps may use its server; one that manages its own storage has nothing to assign
	other := func(suffix, manager string) store.App {
		m := e.app.Manifest
		m.Slug, m.ClientID = e.app.Slug+suffix, ""
		m.Tenancy.Managers, m.Tenancy.Default.Manager = []string{manager}, manager
		app, _, err := e.st.ApplyApp(ctx, operator, m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.EnableApp(ctx, operator, silo, app.Slug); err != nil {
			t.Fatal(err)
		}
		return app
	}
	more, own2 := other("-more", "platform"), other("-self", "app")
	if _, err := e.st.AssignDBServer(ctx, operator, silo, more.Slug, own.ID); err != nil {
		t.Fatalf("the tenant's second app on its server: %v", err)
	}
	e.round(1)
	if p, err := e.st.AppPlacement(ctx, own2, silo); err != nil || !p.Dedicated || p.Error != nil || p.State != "requested" {
		t.Fatalf("an app-managed dedicated placement: %+v %v", p, err)
	}
	if _, err := e.st.AssignDBServer(ctx, operator, silo, own2.Slug, own.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a server for app-managed storage: %v", err)
	}

	second := e.tenant("silo2-"+e.sfx, "silo")
	if err := e.assign(second, own.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a second tenant on a dedicated server: %v", err)
	}
	e.round(0)
	e.waiting(second)

	// the flag cannot change under the placements that rely on it
	no, yes := false, true
	if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, own.ID, store.DBServerPatch{Dedicated: &no}); !isInvalid(err) {
		t.Fatalf("a server holding a dedicated tenant made shared: %v", err)
	}
	if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, pooled.ID, store.DBServerPatch{Dedicated: &yes}); !isInvalid(err) {
		t.Fatalf("a shared server in use made dedicated: %v", err)
	}
	if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, own.ID, store.DBServerPatch{Dedicated: &yes}); err != nil {
		t.Fatalf("repeating the flag: %v", err)
	}

	// deleting a tenant that never got a server finishes
	e.deleteTenant(second)
}

// TestAssignedServerIsNeverReplaced: while the assigned server cannot be used, the placement fails and waits; it is
// not provisioned on another one.
func TestAssignedServerIsNeverReplaced(t *testing.T) {
	e := newEnv(t, false)
	e.serverNamed("pooled-"+e.sfx, false)
	own := e.serverNamed("own-"+e.sfx, true)
	spare := e.serverNamed("spare-"+e.sfx, true)
	e.plan("silo", true)
	silo := e.tenant("silo-"+e.sfx, "silo")
	if err := e.assign(silo, own.ID); err != nil {
		t.Fatal(err)
	}
	draining := "draining"
	if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, own.ID, store.DBServerPatch{Status: &draining}); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	if p := e.placement(silo); p.State != "failed" || *p.DBServerID != own.ID || p.Error == nil ||
		!strings.Contains(*p.Error, "draining") {
		t.Fatalf("on a draining server: %+v", p)
	}
	if err := e.assign(silo, own.ID); !isInvalid(err) {
		t.Fatalf("assigning a draining server: %v", err)
	}
	if err := e.assign(silo, spare.ID); err != nil { // a failed placement can be given another, and is tried at once
		t.Fatal(err)
	}
	e.round(1)
	if p := e.provisioned(silo); *p.DBServerID != spare.ID {
		t.Fatalf("landed on %v, want %s", p.DBServerID, spare.ID)
	}
}

// TestDedicatedPlanNeedsDatabaseMode: only database mode gives a tenant storage that can live on its own server.
func TestDedicatedPlanNeedsDatabaseMode(t *testing.T) {
	e := newEnv(t, false)
	schema := "schema"
	for _, required := range []*string{nil, &schema} {
		if _, err := e.st.PutPlan(ctx, operator, store.Plan{ID: "bad", DataModeRequired: required, Dedicated: true}); !isInvalid(err) {
			t.Fatalf("dedicated plan requiring %v: %v", required, err)
		}
	}
}
