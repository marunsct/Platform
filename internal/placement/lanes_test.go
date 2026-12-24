// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// gated is a driver whose calls can be held open, one organisation's at a time. The provisioner's lanes call it from
// goroutines of their own, so everything it notes is read and written under mu.
type gated struct {
	mu      sync.Mutex
	calls   []string                 // as they began: "<operation> <organisation>"
	at      map[uuid.UUID]int        // calls under way, by organisation
	overlap []string                 // calls that began while another for the same organisation was under way
	gates   map[string]chan struct{} // by call: it does not end before its gate is closed
}

func newGated() *gated {
	return &gated{at: map[uuid.UUID]int{}, gates: map[string]chan struct{}{}}
}

func call(op string, tid uuid.UUID) string { return op + " " + tid.String() }

// hold keeps the calls of op for the organisation open until the function it returns is called.
func (g *gated) hold(op string, tid uuid.UUID) (open func()) {
	gate := make(chan struct{})
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gates[call(op, tid)] = gate
	return sync.OnceFunc(func() { close(gate) })
}

func (g *gated) do(ctx context.Context, op string, tid uuid.UUID) error {
	g.mu.Lock()
	g.calls = append(g.calls, call(op, tid))
	if g.at[tid]++; g.at[tid] > 1 {
		g.overlap = append(g.overlap, call(op, tid))
	}
	gate := g.gates[call(op, tid)]
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.at[tid]--
	}()
	if gate == nil {
		return nil
	}
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gated) began(op string, tid uuid.UUID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.calls, call(op, tid))
}

// working says whether a call for the organisation is under way.
func (g *gated) working(tid uuid.UUID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.at[tid] > 0
}

func (g *gated) overlaps() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.overlap)
}

func (g *gated) Check(context.Context, uuid.UUID) (store.ServerCheck, error) {
	return store.ServerCheck{OK: true}, nil
}
func (g *gated) Admit(store.PlacementJob) error { return nil }
func (g *gated) Ensure(ctx context.Context, _ uuid.UUID, j store.PlacementJob, l placement.Login) (store.Provisioned,
	error) {
	return store.Provisioned{Database: "ns", Label: "ns", Role: "role-" + j.ID.String(), RolePassword: l.Password},
		g.do(ctx, "ensure", j.TenantID)
}
func (g *gated) Suspend(ctx context.Context, j store.RoleJob) error {
	return g.do(ctx, "suspend", j.TenantID)
}
func (g *gated) Resume(ctx context.Context, j store.RoleJob) error {
	return g.do(ctx, "resume", j.TenantID)
}
func (g *gated) Rotate(_ context.Context, _ uuid.UUID, change func(placement.SetPasswords) error) error {
	return change(func(string, string, string, string) error { return nil })
}
func (g *gated) Drop(ctx context.Context, j store.PlacementJob) error {
	return g.do(ctx, "drop", j.TenantID)
}
func (g *gated) Observe(ctx context.Context, j store.DriftJob) ([]placement.Finding, error) {
	return nil, g.do(ctx, "observe", j.TenantID)
}

// running runs the provisioner until the test ends.
func running(t *testing.T, p *placement.Provisioner) {
	t.Helper()
	p.Interval = 20 * time.Millisecond
	run, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		p.Run(run)
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("did not happen: %s", what)
}

// never watches for a while that something does not happen: many of the provisioner's intervals (running).
func never(t *testing.T, what string, happened func() bool) {
	t.Helper()
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if happened() {
			t.Fatal(what)
		}
	}
}

// closedLogin says whether the organisation's own logins are recorded as disabled.
func (e *env) closedLogin(tid uuid.UUID) (closed bool) {
	e.t.Helper()
	if err := e.su.QueryRow(ctx, `SELECT coalesce(bool_and(login_disabled), false) FROM binding
		WHERE tenant_id = $1 AND role_name IS NOT NULL`, tid).Scan(&closed); err != nil {
		e.t.Fatal(err)
	}
	return closed
}

// another gives the organisation one more binding of the fake engine, waiting to be provisioned.
func (e *env) another(tid uuid.UUID, service string) {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `INSERT INTO binding (id, tenant_id, app_id, service, kind, mode, manager, state, version)
		VALUES ($1, $2, $3, $4, 'valkey', 'schema', 'platform', 'requested', 1)`, ids.New(), tid, e.app.ID,
		service); err != nil {
		e.t.Fatal(err)
	}
}

func gatedEnv(t *testing.T) (*env, *gated) {
	e, _, _ := fakeEnv(t, 1)
	e.st.SetPasswordRotation(0)
	g := newGated()
	e.prov.Drivers = map[string]placement.Driver{"valkey": g}
	return e, g
}

// TestASuspensionDoesNotWaitForSlowWork: while an organisation's storage is being created, or dropped, for as long as
// that takes, another organisation that is suspended loses its login, and gets it back when it is resumed.
func TestASuspensionDoesNotWaitForSlowWork(t *testing.T) {
	for _, op := range []string{"ensure", "drop"} {
		t.Run(op, func(t *testing.T) {
			e, g := gatedEnv(t)
			unpaid := e.fakeTenant("unpaid")
			e.round(1)
			slow := e.fakeTenant("slow")
			if op == "drop" {
				e.round(1)
				if _, err := e.st.ChangeTenantStatus(ctx, operator, slow, store.TenantAction{Do: "delete"}); err != nil {
					t.Fatal(err)
				}
				if _, err := e.st.PurgeDueTenants(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := e.st.PlacementDataDeleted(ctx, e.app, slow); err != nil {
					t.Fatal(err)
				}
			}
			open := g.hold(op, slow)
			defer open()
			running(t, e.prov)
			eventually(t, "the slow work begins", func() bool { return g.began(op, slow) })

			e.act(unpaid, "suspend")
			eventually(t, "the suspension takes effect during the slow work", func() bool { return e.closedLogin(unpaid) })
			e.act(unpaid, "resume")
			eventually(t, "so does the return", func() bool { return !e.closedLogin(unpaid) })

			want := map[string]string{"ensure": "provisioned", "drop": "deleted"}[op]
			if s := e.placement(slow).State; s == want {
				t.Fatalf("the slow work had ended (%s): the test proves nothing", s)
			}
			open()
			eventually(t, "the slow work ends", func() bool { return e.placement(slow).State == want })
		})
	}
}

// TestOneLaneAtATimeForAnOrganisation: an organisation's login is not changed while other work on its storage is under
// way, nor is such work begun while its login is being changed; other organisations' work goes on meanwhile.
func TestOneLaneAtATimeForAnOrganisation(t *testing.T) {
	t.Run("its storage is being created", func(t *testing.T) {
		e, g := gatedEnv(t)
		one, other := e.fakeTenant("one"), e.fakeTenant("other")
		e.round(2)
		open := g.hold("ensure", one)
		defer open()
		e.another(one, "second")
		running(t, e.prov)
		eventually(t, "the storage is being created", func() bool { return g.working(one) })
		e.act(one, "suspend")
		e.act(other, "suspend") // due after the one that has to wait
		eventually(t, "the other organisation's suspension", func() bool { return e.closedLogin(other) })
		never(t, "the login was changed while the storage was being created", func() bool { return g.began("suspend", one) })
		open()
		eventually(t, "the suspension follows", func() bool { return e.closedLogin(one) })
		if o := g.overlaps(); len(o) != 0 {
			t.Fatalf("two lanes worked on one organisation at once: %v", o)
		}
	})
	t.Run("its login is being changed", func(t *testing.T) {
		e, g := gatedEnv(t)
		one := e.fakeTenant("one")
		e.round(1)
		open := g.hold("suspend", one)
		defer open()
		e.act(one, "suspend")
		running(t, e.prov)
		eventually(t, "the login is being changed", func() bool { return g.began("suspend", one) })
		e.another(one, "second")
		other := e.fakeTenant("other")
		eventually(t, "the other organisation's storage", func() bool { return e.placement(other).State == "provisioned" })
		never(t, "work on the storage began while the login was being changed", func() bool { return len(e.unmade(one)) == 0 })
		open()
		eventually(t, "the storage follows", func() bool { return len(e.unmade(one)) == 0 })
		if o := g.overlaps(); len(o) != 0 {
			t.Fatalf("two lanes worked on one organisation at once: %v", o)
		}
	})
}

// unmade are the services of the organisation whose storage is not made yet.
func (e *env) unmade(tid uuid.UUID) []string {
	e.t.Helper()
	var out []string
	if err := e.su.QueryRow(ctx, `SELECT coalesce(array_agg(service), '{}') FROM binding
		WHERE tenant_id = $1 AND state = 'requested'`, tid).Scan(&out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// ownLogin gives an organisation of the data environment a login of its own on an instance of the fake engine.
func (e *dataEnv) ownLogin(tid, instance uuid.UUID, disabled bool) {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `INSERT INTO binding (id, tenant_id, app_id, service, kind, mode, manager, state, version,
			instance_id, role_name, login_disabled, drift_check_at)
		VALUES ($1, $2, $3, 'cache', 'valkey', 'schema', 'platform', 'ready', 1, $4, $5, $6, now() + interval '1 day')`,
		ids.New(), tid, e.app.ID, instance, "role-"+tid.String(), disabled); err != nil {
		e.t.Fatal(err)
	}
}

// TestASuspensionTakesEffectDuringADeletion: while Matura deletes an organisation's rows in an app's database and the
// deletion is kept from going on, another organisation's suspension is applied, and the login of the one being deleted
// is left alone until the turn has ended.
func TestASuspensionTakesEffectDuringADeletion(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	gone, unpaid := e.tenant("gone"), e.tenant("unpaid")
	e.rows(gone, 3)
	e.deleteLogin()
	e.approve()
	instance := ids.New()
	if _, err := e.su.Exec(ctx, `INSERT INTO service_instance (id, kind, name, host, admin_user, admin_secret, status, version)
		VALUES ($1, 'valkey', 'cache', 'nowhere.invalid', 'x', '\x01', 'active', 1)`, instance); err != nil {
		t.Fatal(err)
	}
	e.ownLogin(gone, instance, true) // to be opened again, as the organisation is being deleted
	e.ownLogin(unpaid, instance, false)
	g := newGated()
	e.prov.Drivers = map[string]placement.Driver{"valkey": g}

	// the app's table is locked, so the turn waits in the database
	lock, err := e.appDB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx) //nolint:errcheck // ended below
	if _, err := lock.Exec(ctx, `LOCK TABLE note IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	turnWaits := func() bool {
		var n int
		if err := e.su.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = $1
			AND application_name = 'matura delete' AND wait_event_type = 'Lock'`, e.dbName).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	e.deleting(gone)
	// the login of the one being deleted becomes due only once the turn holds the organisation
	if _, err := e.su.Exec(ctx, `UPDATE binding SET next_attempt_at = now() + interval '1 hour'
		WHERE tenant_id = $1 AND service = 'cache'`, gone); err != nil {
		t.Fatal(err)
	}
	running(t, e.prov)
	eventually(t, "the deletion waits", turnWaits)
	if _, err := e.su.Exec(ctx, `UPDATE binding SET next_attempt_at = now() - interval '1 hour'
		WHERE tenant_id = $1 AND service = 'cache'`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ChangeTenantStatus(ctx, operator, unpaid, store.TenantAction{Do: "suspend",
		Reason: "unpaid"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the suspension takes effect", func() bool {
		var closed bool
		if err := e.su.QueryRow(ctx, `SELECT login_disabled FROM binding WHERE tenant_id = $1 AND service = 'cache'`,
			unpaid).Scan(&closed); err != nil {
			t.Fatal(err)
		}
		return closed
	})
	early := g.began("resume", gone)
	if !turnWaits() {
		t.Fatal("the deletion's turn had ended: the test proves nothing")
	}
	if early {
		t.Fatal("the login of the organisation being deleted was changed during the deletion's turn")
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the login follows", func() bool { return g.began("resume", gone) })
	eventually(t, "the deletion ends", func() bool { return e.binding(gone).State == "deleted" })
}

// TestAFailingKindDoesNotStopTheOthers: a count whose outcome cannot be recorded is that kind's failure: the deletion
// that is due in the same round has its turn, and the round's error names what failed.
func TestAFailingKindDoesNotStopTheOthers(t *testing.T) {
	e := newDataEnv(t, true, "")
	e.matura()
	gone, counted := e.tenant("gone"), e.tenant("counted")
	e.rows(gone, 2)
	e.rows(counted, 2)
	e.registerReal()
	e.deleteLogin()
	e.approve()
	e.deleting(gone)
	if _, err := e.su.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION refuse_count() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'refused by the test'; END $$;
		CREATE TRIGGER refuse_count BEFORE UPDATE ON data_run FOR EACH ROW
			WHEN (NEW.tenant_id = '%s' AND NEW.kind = 'plan' AND NEW.state <> 'running') EXECUTE FUNCTION refuse_count();
		INSERT INTO data_run (id, tenant_id, app_id, service, binding_id, kind, state, runner, actor)
			SELECT '%s', tenant_id, app_id, service, id, 'plan', 'queued', 'matura', '{}' FROM binding WHERE tenant_id = '%s'`,
		counted, ids.New(), counted)); err != nil {
		t.Fatal(err)
	}
	_, err := e.prov.Round(ctx)
	if err == nil || !strings.Contains(err.Error(), "refused by the test") {
		t.Fatalf("the round's error: %v", err)
	}
	if n := len(e.runs(gone, "delete")); n == 0 {
		t.Fatal("the deletion had no turn in the round in which a count failed")
	}
}

// TestBindingsAreReconciledWhenThereIsAReason: the leader looks for missing bindings, which reads every organisation's
// apps, at once when an app changed, and otherwise on a slower clock than its rounds.
func TestBindingsAreReconciledWhenThereIsAReason(t *testing.T) {
	e, _ := gatedEnv(t)
	tid := e.fakeTenant("one")
	e.prov.ReconcileEvery = time.Hour
	extra := func(name string) store.Service {
		return store.Service{Name: name, Kind: "valkey", Modes: []string{"tenant"}, Default: "tenant", Manager: "platform"}
	}
	services := func() (n int) {
		t.Helper()
		if err := e.su.QueryRow(ctx, `SELECT count(*) FROM binding WHERE tenant_id = $1 AND service <> 'main'`, tid).
			Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	running(t, e.prov)
	eventually(t, "the leader works", func() bool { return e.placement(tid).State == "provisioned" })
	if err := e.apply(func(m *store.Manifest) { m.Services = []store.Service{extra("cache")} }); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new service gets its binding", func() bool { return services() == 1 })
	eventually(t, "and its storage", func() bool { return len(e.unmade(tid)) == 0 })
	time.Sleep(100 * time.Millisecond) // the round after the one that found work finds none
	if _, err := e.su.Exec(ctx, `DELETE FROM binding WHERE tenant_id = $1 AND service = 'cache'`, tid); err != nil {
		t.Fatal(err)
	}
	never(t, "reconciled at every round", func() bool { return services() == 1 })
	if err := e.apply(func(m *store.Manifest) { m.Name = "Renamed" }); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a change of the app looks again", func() bool { return services() == 1 })
}
