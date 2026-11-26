// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
)

// apply applies the app's manifest again, changed by edit.
func (e *env) apply(edit func(*store.Manifest)) error {
	e.t.Helper()
	m := e.app.Manifest
	m.Services = slices.Clone(m.Services)
	edit(&m)
	a, _, err := e.st.ApplyApp(ctx, operator, m)
	if err == nil {
		e.app = a
	}
	return err
}

var reports = store.Service{Name: "reports", Kind: "postgres", Modes: []string{"shared", "schema"}, Manager: "platform"}

func (e *env) binding(tid uuid.UUID, service string) store.Binding {
	e.t.Helper()
	var b store.Binding
	err := e.su.QueryRow(ctx, `SELECT state, mode, service, coalesce(database_name, ''), schema_name, instance_id, id
		FROM binding WHERE tenant_id = $1 AND app_id = $2 AND service = $3`, tid, e.app.ID, service).
		Scan(&b.State, &b.Mode, &b.Service, new(string), &b.SchemaName, &b.InstanceID, &b.ID)
	if err != nil {
		e.t.Fatalf("binding %s of %s: %v", service, tid, err)
	}
	return b
}

// login is a binding's runtime role, database and password, read as the store hands them to the driver.
func (e *env) login(tid uuid.UUID, app store.App, service string) store.Credentials {
	e.t.Helper()
	var c store.Credentials
	var id uuid.UUID
	var sealed []byte
	if err := e.su.QueryRow(ctx, `SELECT b.id, b.role_name, b.database_name, b.role_secret, s.host, s.port
		FROM binding b JOIN service_instance s ON s.id = b.instance_id
		WHERE b.tenant_id = $1 AND b.app_id = $2 AND b.service = $3`, tid, app.ID, service).
		Scan(&id, &c.User, &c.Database, &sealed, &c.Host, &c.Port); err != nil {
		e.t.Fatalf("login %s: %v", service, err)
	}
	pw, err := e.keys.Open(sealed, "placement:"+id.String()+":runtime")
	if err != nil {
		e.t.Fatal(err)
	}
	c.Password = string(pw)
	return c
}

func (e *env) events(tid uuid.UUID) (out []string) {
	e.t.Helper()
	rows, err := e.su.Query(ctx, `SELECT type || ' ' || coalesce(payload->>'service', '') FROM outbox
		WHERE tenant_id = $1 AND (type LIKE 'matura.binding.%' OR type LIKE 'matura.placement.%') ORDER BY id`, tid)
	if err == nil {
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// TestTwoServicesGetTwoBindings: an app with two Postgres services gets a binding of each, on storage of its own,
// through the whole life of a tenant; the placement is the binding of "main" and nothing about it changes.
func TestTwoServicesGetTwoBindings(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	if err := e.apply(func(m *store.Manifest) { m.Services = []store.Service{reports} }); err != nil {
		t.Fatal(err)
	}
	e.st.SetPasswordRotation(period)
	own := e.tenant("own-"+e.sfx, "schema")
	one, two := e.tenant("one-"+e.sfx, ""), e.tenant("two-"+e.sfx, "")
	// the plan that requires database mode cannot be had: the second service does not list it
	if _, err := e.st.CreateTenant(ctx, operator, store.NewTenant{Slug: "da-" + e.sfx, Name: "da", Plan: "database"},
		e.owner); err != nil {
		t.Fatal(err)
	}
	e.round(6)
	for _, tid := range []uuid.UUID{own, one, two} {
		e.provisioned(tid)
		if b := e.binding(tid, "reports"); b.State != "provisioned" {
			t.Fatalf("reports is %s", b.State)
		}
	}
	if got := e.events(one); !slices.Equal(got, []string{"matura.binding.requested reports",
		"matura.binding.requested main", "matura.placement.requested ", "matura.binding.provisioned reports",
		"matura.binding.provisioned main", "matura.placement.provisioned "}) &&
		!slices.Equal(got, []string{"matura.binding.requested reports", "matura.binding.requested main",
			"matura.placement.requested ", "matura.binding.provisioned main", "matura.placement.provisioned ",
			"matura.binding.provisioned reports"}) {
		t.Errorf("events: %v", got)
	}

	main, rep := e.login(own, e.app, "main"), e.login(own, e.app, "reports")
	if main.Database == rep.Database || main.User == rep.User || !strings.Contains(rep.User, "$reports") {
		t.Fatalf("the services share names: %+v %+v", main, rep)
	}
	e.connect(main).Close(ctx)
	e.connect(rep).Close(ctx)
	cross := rep
	cross.Database = main.Database
	if c, err := dial(cross); err == nil {
		c.Close(ctx)
		t.Fatal("the login of one service reaches the other's database")
	}
	// shared mode: the two tenants have the same login per service, and the services different ones
	sm, sr := e.login(one, e.app, "main"), e.login(one, e.app, "reports")
	if e.login(two, e.app, "main") != sm || e.login(two, e.app, "reports") != sr || sm.User == sr.User ||
		sm.Password == sr.Password {
		t.Fatalf("shared logins: %+v %+v", sm, sr)
	}

	// rotation changes each service's logins by themselves
	if _, err := e.su.Exec(ctx, `UPDATE binding SET password_changed_at = now() - interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	e.round(4) // own's two, and the shared pair of each service
	for _, service := range []string{"main", "reports"} {
		a, b := e.login(one, e.app, service), e.login(two, e.app, service)
		if a != b || a.Password == sm.Password || a.Password == sr.Password {
			t.Fatalf("%s after rotation: %+v %+v", service, a, b)
		}
		e.connect(a).Close(ctx)
	}

	e.act(own, "suspend")
	e.round(2)
	e.refused(e.login(own, e.app, "main"))
	e.refused(e.login(own, e.app, "reports"))
	e.act(own, "resume")
	e.round(2)
	e.connect(e.login(own, e.app, "reports")).Close(ctx)
	rep = e.login(own, e.app, "reports")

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
	if n, err := e.st.FinishDeletedTenants(ctx); err != nil || n != 0 {
		t.Fatalf("a tenant with a binding left was finished: %d %v", n, err)
	}
	if _, err := e.st.BindingDataDeleted(ctx, e.app, own, "reports"); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	if _, role := e.exists("", rep.User); role {
		t.Fatal("the role of the second service was not dropped")
	}
	if n, err := e.st.FinishDeletedTenants(ctx); err != nil || n != 1 {
		t.Fatalf("finish: %d %v", n, err)
	}
}

// TestServiceAddedLaterIsBound: tenants that enabled the app before a service was added get its binding; tenants that
// disabled it do not, until they enable it again. Removing a service from the manifest removes nothing.
func TestServiceAddedLaterIsBound(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	a, b := e.tenant("a-"+e.sfx, ""), e.tenant("b-"+e.sfx, "database")
	off := e.tenant("off-"+e.sfx, "")
	if err := e.st.DisableApp(ctx, operator, off, e.app.Slug); err != nil {
		t.Fatal(err)
	}
	e.round(3)
	count := func() (n int) {
		t.Helper()
		if err := e.su.QueryRow(ctx, `SELECT count(*) FROM binding WHERE app_id = $1`, e.app.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count() != 3 {
		t.Fatalf("an app without services has %d bindings for 3 tenants", count())
	}
	// b's plan requires database mode, which the new service lacks
	err := e.apply(func(m *store.Manifest) { m.Services = []store.Service{reports} })
	if !isInvalid(err) || !strings.Contains(err.Error(), "b-"+e.sfx) {
		t.Fatalf("a service a tenant cannot have: %v", err)
	}
	with := reports
	with.Modes = []string{"shared", "database"}
	if err := e.apply(func(m *store.Manifest) { m.Services = []store.Service{with} }); err != nil {
		t.Fatal(err)
	}
	e.round(2)
	if count() != 5 || e.binding(a, "reports").Mode != "shared" || e.binding(b, "reports").Mode != "database" ||
		e.binding(b, "reports").State != "provisioned" {
		t.Fatalf("after adding the service: %d bindings", count())
	}
	e.round(0)
	if count() != 5 {
		t.Fatalf("reconciling again: %d bindings", count())
	}
	if _, err := e.st.EnableApp(ctx, operator, off, e.app.Slug); err != nil {
		t.Fatal(err)
	}
	e.round(1)
	if count() != 6 {
		t.Fatalf("enabling again: %d bindings", count())
	}
	if err := e.apply(func(m *store.Manifest) { m.Services = nil }); err != nil {
		t.Fatal(err)
	}
	e.round(0)
	if count() != 6 || e.binding(a, "reports").State != "provisioned" {
		t.Fatalf("removing the service removed bindings: %d", count())
	}

	// a replica from before linked services purges a tenant and retires "main" only
	if _, err := e.su.Exec(ctx, `UPDATE tenant SET status = 'deleting' WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	e.round(0)
	if e.binding(a, "reports").State != "retiring" || e.binding(a, "main").State != "retiring" {
		t.Fatalf("bindings of a deleting tenant: %s %s", e.binding(a, "main").State, e.binding(a, "reports").State)
	}
}

// TestServicesOfDifferentAppsNeverShareNames: the service "y" of the app "x" and the app "x-y" would both give the
// names x_y_… if names were only joined.
func TestServicesOfDifferentAppsNeverShareNames(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	svc := reports
	svc.Modes = []string{"shared"}
	if err := e.apply(func(m *store.Manifest) { m.Services = []store.Service{svc} }); err != nil {
		t.Fatal(err)
	}
	other := e.app.Manifest
	other.Slug, other.ClientID, other.Services = e.app.Slug+"-reports", "", nil
	other.Tenancy = store.Tenancy{Modes: []string{"shared"}, Managers: []string{"platform"}}
	second, _, err := e.st.ApplyApp(ctx, operator, other)
	if err != nil {
		t.Fatal(err)
	}
	tid := e.tenant("t-"+e.sfx, "")
	if _, err := e.st.EnableApp(ctx, operator, tid, second.Slug); err != nil {
		t.Fatal(err)
	}
	e.round(3)
	a, b := e.login(tid, e.app, "reports"), e.login(tid, second, "main")
	if a.User == b.User || a.Database == b.Database {
		t.Fatalf("two apps share names: %+v %+v", a, b)
	}
	e.connect(a).Close(ctx)
	e.connect(b).Close(ctx)
}

// TestDedicatedService: a plan may ask for an instance of the tenant's own per kind; every such binding waits until
// an operator assigns one.
func TestDedicatedService(t *testing.T) {
	e := newEnv(t, false)
	e.server("")
	svc := reports
	svc.Modes = []string{"database"}
	if err := e.apply(func(m *store.Manifest) { m.Services = []store.Service{svc} }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.PutPlan(ctx, operator, store.Plan{ID: "silo",
		Limits: []byte(`{"services":{"postgres":{"mode":"database","dedicated":true}}}`)}); err != nil {
		t.Fatal(err)
	}
	tid := e.tenant("silo-"+e.sfx, "silo")
	e.round(0)
	for _, service := range []string{"main", "reports"} {
		if b := e.binding(tid, service); b.State != "requested" || b.Mode != "database" || b.InstanceID != nil {
			t.Fatalf("%s: %+v", service, b)
		}
	}
	own := e.serverNamed("own-"+e.sfx, true)
	b, err := e.st.AssignInstance(ctx, operator, tid, e.app.Slug, "reports", own.ID)
	if err != nil || b.Service != "reports" || *b.InstanceID != own.ID {
		t.Fatalf("assign: %+v %v", b, err)
	}
	e.round(1)
	if b := e.binding(tid, "reports"); b.State != "provisioned" || *b.InstanceID != own.ID {
		t.Fatalf("reports: %+v", b)
	}
	if p := e.placement(tid); p.State != "requested" || p.Error == nil || !strings.Contains(*p.Error, "/db-server") {
		t.Fatalf("main still waits: %+v", p)
	}
	// the server now holds this tenant's data: it cannot be given to another or stop being dedicated
	no := false
	if _, err := e.st.UpdateDBServer(ctx, operator, e.keys, own.ID, store.DBServerPatch{Dedicated: &no}); !isInvalid(err) {
		t.Fatalf("dedicated flag changed under a service's binding: %v", err)
	}
	if err := e.st.DeleteDBServer(ctx, operator, own.ID); !isInvalid(err) {
		t.Fatalf("deleted a server a service's binding uses: %v", err)
	}
}
