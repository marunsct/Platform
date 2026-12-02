// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The setting ready says who confirms that an organisation's storage is ready: auto is allowed only for Postgres the
// app keeps in shared tables, and is the default there.
func TestManifestReadySetting(t *testing.T) {
	parse := func(storage string) (store.Manifest, error) {
		var m store.Manifest
		raw := `{"slug":"notes","auth":{},"roles":[{"name":"user","permissions":["a.b"]}],"default_role":"user"` +
			storage + `}`
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m, m.Normalize()
	}
	auto := func(m store.Manifest) string {
		var out []string
		for _, s := range m.StorageServices() {
			if s.AutoReady() {
				out = append(out, s.Name)
			}
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ name, in, auto, refused string }{
		{"no tenancy section", ``, "main", ""},
		{"shared and app, nothing said", `,"tenancy":{"modes":["shared"],"managers":["app"]}`, "main", ""},
		{"auto said", `,"tenancy":{"ready":"auto"}`, "main", ""},
		{"app said", `,"tenancy":{"ready":"app"}`, "", ""},
		{"auto with schema mode", `,"tenancy":{"modes":["schema"],"ready":"auto"}`, "", "ready: auto"},
		{"auto with the platform", `,"tenancy":{"managers":["platform"],"ready":"auto"}`, "", "ready: auto"},
		{"auto with two managers", `,"tenancy":{"managers":["app","platform"],"ready":"auto"}`, "", "ready: auto"},
		{"two managers, nothing said", `,"tenancy":{"managers":["app","platform"]}`, "", ""},
		{"two modes, nothing said", `,"tenancy":{"modes":["shared","schema"]}`, "", ""},
		{"platform, nothing said", `,"tenancy":{"managers":["platform"]}`, "", ""},
		{"an unknown value", `,"tenancy":{"ready":"yes"}`, "", `must be auto or app`},
		{"services: main and a second", `,"services":[{"name":"main","kind":"postgres"},
			{"name":"logs","kind":"postgres","ready":"app"}]`, "main", ""},
		{"services: main says app", `,"services":[{"name":"main","kind":"postgres","ready":"app"}]`, "", ""},
		{"services: auto on a platform service", `,"services":[{"name":"logs","kind":"postgres","manager":"platform",
			"ready":"auto"}]`, "", `service "logs": ready: auto`},
		{"services: auto on a cache", `,"services":[{"name":"cache","kind":"valkey","ready":"auto"}]`, "",
			`service "cache": ready: auto is for postgres`},
		{"services: a cache says nothing", `,"services":[{"name":"cache","kind":"valkey"}]`, "", ""},
		{"tenancy and main disagree", `,"tenancy":{"ready":"app"},"services":[{"name":"main","kind":"postgres",
			"ready":"auto"}]`, "", "describe the same storage"},
	} {
		m, err := parse(c.in)
		switch {
		case c.refused != "":
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: %v, want a refusal containing %q", c.name, err, c.refused)
			}
			continue
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := auto(m); got != c.auto {
			t.Errorf("%s: auto-ready services %q, want %q", c.name, got, c.auto)
		}
		// what maturad stores can be applied again and says the same
		stored, _ := json.Marshal(m)
		var again store.Manifest
		if err := json.Unmarshal(stored, &again); err != nil {
			t.Fatal(err)
		}
		if err := again.Normalize(); err != nil {
			t.Errorf("%s: applying the stored manifest again: %v", c.name, err)
		}
		if twice, _ := json.Marshal(again); string(twice) != string(stored) || auto(again) != c.auto {
			t.Errorf("%s: applied again: %s, want %s", c.name, twice, stored)
		}
	}
	// review M4: a manifest stored before the setting existed has none, and keeps the app-confirmed flow it was
	// registered with; applying it again writes auto out, which the apply's preview shows
	var old store.Manifest
	if err := json.Unmarshal([]byte(`{"slug":"old","auth":{},"roles":[{"name":"user","permissions":["a.b"]}],
		"default_role":"user","tenancy":{"workspace_scoped":false,"modes":["shared"],"managers":["app"],
		"default":{"mode":"shared","manager":"app"}}}`), &old); err != nil {
		t.Fatal(err)
	}
	if auto(old) != "" {
		t.Errorf("a stored manifest without the setting: %q", auto(old))
	}
	if err := old.Normalize(); err != nil || auto(old) != "main" || old.Tenancy.Ready != "auto" {
		t.Errorf("the same manifest applied again: %v %q %q", err, auto(old), old.Tenancy.Ready)
	}
}

// Review M4: an app whose manifest was stored before ready existed keeps waiting for its own :ready after the upgrade;
// nothing is marked ready behind its back. Applying the manifest again shows the change in the preview and from then
// on the default holds.
func TestStoredManifestKeepsTheAppConfirmedFlow(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = su.Close(ctx) })
	op := store.Scope{Operator: true}
	owner := user(t, st, "owner@acme.test")
	m := readyApp("older", "")
	if _, _, err := st.ApplyApp(ctx, op, m); err != nil {
		t.Fatal(err)
	}
	// what an older Matura stored: no ready anywhere
	if _, err := su.Exec(ctx, `UPDATE app SET manifest = manifest #- '{tenancy,ready}' WHERE slug = 'older'`); err != nil {
		t.Fatal(err)
	}
	tn := tenant(t, st, owner, "orgolder")
	if _, err := st.EnableApp(ctx, store.Scope{UserID: owner}, tn.ID, "older"); err != nil {
		t.Fatal(err)
	}
	if b := bindingOf(t, st, tn.ID, "older"); b.State != "requested" {
		t.Fatalf("a new binding of a stored manifest: %s", b.State)
	}
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 0 || bindingOf(t, st, tn.ID, "older").State != "requested" {
		t.Fatalf("reconcile marked a binding the app confirms: %d %v", n, err)
	}
	res, err := st.ApplyManifest(ctx, op, m, true)
	if err != nil || !res.Changed {
		t.Fatalf("dry run: %v %+v", err, res)
	}
	shown := false
	for _, c := range res.Changes {
		shown = shown || strings.Contains(c.Path, "ready")
	}
	if !shown {
		t.Fatalf("the preview does not show the change: %+v", res.Changes)
	}
	if _, _, err := st.ApplyApp(ctx, op, m); err != nil {
		t.Fatal(err)
	}
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 1 || bindingOf(t, st, tn.ID, "older").State != "ready" {
		t.Fatalf("after the apply: %d %v", n, err)
	}
}

// Review M5: bindings that wait for their app, however many and however old, never keep the repair from reaching an
// auto-ready binding.
func TestAutoReadyRepairIsNotStarved(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = su.Close(ctx) })
	op := store.Scope{Operator: true}
	owner := user(t, st, "owner@acme.test")
	if _, _, err := st.ApplyApp(ctx, op, readyApp("auto", "")); err != nil {
		t.Fatal(err)
	}
	// an app whose storage the app confirms because it offers two modes: nothing is said about ready
	two := readyApp("byapp", "")
	two.Tenancy.Modes = []string{"shared", "schema"}
	if _, _, err := st.ApplyApp(ctx, op, two); err != nil {
		t.Fatal(err)
	}
	tn := tenant(t, st, owner, "orgauto")
	if _, err := st.EnableApp(ctx, store.Scope{UserID: owner}, tn.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE binding SET state = 'requested', updated_at = now() WHERE tenant_id = $1`,
		tn.ID); err != nil {
		t.Fatal(err)
	}
	// 120 requested bindings of the app that confirms itself, older than the one to repair
	if _, err := su.Exec(ctx, `INSERT INTO tenant (id, slug, name, kind, status, data_mode_default, version)
		SELECT gen_random_uuid(), 'many-' || g, 'many', 'company', 'active', 'shared', 1 FROM generate_series(1, 120) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO binding (id, tenant_id, app_id, service, kind, mode, manager, state, version,
			updated_at)
		SELECT gen_random_uuid(), t.id, a.id, 'main', 'postgres', 'shared', 'app', 'requested', 1, now() - interval '1 day'
		FROM tenant t, app a WHERE t.slug LIKE 'many-%' AND a.slug = 'byapp'`); err != nil {
		t.Fatal(err)
	}
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 1 || bindingOf(t, st, tn.ID, "auto").State != "ready" {
		t.Fatalf("reconcile: %d %v", n, err)
	}
}

func readyApp(slug, ready string) store.Manifest {
	m := devflow
	m.Slug, m.Name, m.ClientID = slug, slug, slug
	m.Tenancy = store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}, Ready: ready}
	m.Launch = &store.Launch{URL: "http://localhost:8000/login?org={tenant}"}
	return m
}

func bindingOf(t *testing.T, st *store.Store, tid uuid.UUID, app string) store.Binding {
	t.Helper()
	bs, err := st.ListTenantBindings(ctx, store.Scope{Operator: true}, tid)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		if b.Service == "main" {
			// the app's slug is not on a binding; these tests enable one app per organisation
			return b
		}
	}
	t.Fatalf("no binding: %+v", bs)
	return store.Binding{}
}

// Matura marks the binding of auto-ready storage ready when it makes it, and shows the launcher's tile ready; storage
// that says ready: app waits for the app, and shows setting-up.
func TestAutoReadyBindingAndLauncher(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	owner := user(t, st, "owner@acme.test")
	for _, slug := range []string{"auto", "byapp"} {
		ready := ""
		if slug == "byapp" {
			ready = "app"
		}
		if _, _, err := st.ApplyApp(ctx, op, readyApp(slug, ready)); err != nil {
			t.Fatal(err)
		}
	}
	sc := store.Scope{UserID: owner}
	for _, c := range []struct{ app, binding, tile string }{{"auto", "ready", "ready"}, {"byapp", "requested", "setting-up"}} {
		tn := tenant(t, st, owner, "org-"+c.app)
		if _, err := st.EnableApp(ctx, sc, tn.ID, c.app); err != nil {
			t.Fatal(err)
		}
		b := bindingOf(t, st, tn.ID, c.app)
		if b.State != c.binding {
			t.Errorf("%s: binding %s, want %s", c.app, b.State, c.binding)
		}
		if c.binding == "ready" && (b.LocationLabel == nil || *b.LocationLabel != "kept by the app" || b.WaitingFor != "") {
			t.Errorf("%s: %+v", c.app, b)
		}
		if c.binding == "requested" && (b.WaitingFor != store.WaitApp || b.Waiting == "" || b.WaitingSince == nil) {
			t.Errorf("%s: what it waits for: %+v", c.app, b)
		}
		items, err := st.Launcher(ctx, sc, tn.ID, owner, "owner")
		if err != nil || len(items) != 1 || items[0].State != c.tile || !items[0].Launchable {
			t.Errorf("%s: launcher %v %+v, want the tile %s", c.app, err, items, c.tile)
		}
	}
}

// Reconciling marks ready the requested bindings of auto-ready storage that an older Matura left waiting, once, and
// leaves what must be confirmed by the app; the app's later calls change nothing. Deleting is never confirmed.
func TestReconcileMarksAutoReadyAndDeletionWaits(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = su.Close(ctx) })
	op := store.Scope{Operator: true}
	owner := user(t, st, "owner@acme.test")
	sc := store.Scope{UserID: owner}
	apps := map[string]store.App{}
	for _, slug := range []string{"auto", "byapp"} {
		ready := ""
		if slug == "byapp" {
			ready = "app"
		}
		app, _, err := st.ApplyApp(ctx, op, readyApp(slug, ready))
		if err != nil {
			t.Fatal(err)
		}
		apps[slug] = app
	}
	tauto, tapp := tenant(t, st, owner, "orgauto"), tenant(t, st, owner, "orgapp")
	for slug, tn := range map[string]store.Tenant{"auto": tauto, "byapp": tapp} {
		if _, err := st.EnableApp(ctx, sc, tn.ID, slug); err != nil {
			t.Fatal(err)
		}
	}
	// the state an older Matura left: requested
	if _, err := su.Exec(ctx, `UPDATE binding SET state = 'requested', location_label = NULL WHERE tenant_id = $1`,
		tauto.ID); err != nil {
		t.Fatal(err)
	}
	if bindingOf(t, st, tauto.ID, "auto").State != "requested" {
		t.Fatal("the row was not made requested")
	}
	before := bindingOf(t, st, tauto.ID, "auto").Version
	n, err := st.ReconcileBindings(ctx)
	if err != nil || n != 1 {
		t.Fatalf("reconcile: %d %v, want 1 binding marked ready", n, err)
	}
	b := bindingOf(t, st, tauto.ID, "auto")
	if b.State != "ready" || b.Version <= before || b.LocationLabel == nil {
		t.Errorf("after reconcile: %+v", b)
	}
	if got := bindingOf(t, st, tapp.ID, "byapp"); got.State != "requested" {
		t.Errorf("an app that confirms itself: %s", got.State)
	}
	// binding.ready and placement.ready, once when the binding was made and once by the reconcile; never requested
	var ready, requested int
	if err := su.QueryRow(ctx, `SELECT count(*) FILTER (WHERE type IN ('matura.binding.ready', 'matura.placement.ready')),
		count(*) FILTER (WHERE type LIKE 'matura.%.requested') FROM outbox WHERE tenant_id = $1`,
		tauto.ID).Scan(&ready, &requested); err != nil || ready != 4 || requested != 0 {
		t.Errorf("events: %d ready, %d requested (%v), want 4 and 0", ready, requested, err)
	}
	// again: nothing to do, and the app's own calls are harmless
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 0 {
		t.Errorf("second reconcile: %d %v", n, err)
	}
	if _, err := st.RegisterBinding(ctx, apps["auto"], tauto.ID, "main", store.AppStorage{LocationLabel: "mine"}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.BindingReady(ctx, apps["auto"], tauto.ID, "main"); err != nil || got.State != "ready" {
		t.Errorf("the app's :ready: %v %+v", err, got)
	}

	// an organisation that is deleted: nobody confirms for the app
	if _, err := su.Exec(ctx, `UPDATE tenant SET status = 'deleting' WHERE id = $1`, tauto.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReconcileBindings(ctx); err != nil {
		t.Fatal(err)
	}
	b = bindingOf(t, st, tauto.ID, "auto")
	if b.State != "retiring" || b.WaitingFor != store.WaitApp || !strings.Contains(b.Waiting, ":deleted") {
		t.Fatalf("deleted organisation: %+v", b)
	}
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 0 {
		t.Errorf("reconcile of a retiring binding: %d %v", n, err)
	}
	if got := bindingOf(t, st, tauto.ID, "auto"); got.State != "retiring" {
		t.Errorf("deletion was confirmed without anyone: %s", got.State)
	}
	// the operator's word is what confirms it, and both audit entries name the operator
	operator := user(t, st, "operator@example.test")
	octx := store.WithActor(ctx, store.Actor{Kind: "operator", ID: operator, Email: "operator@example.test"})
	if got, err := st.ConfirmBindingDataDeleted(octx, store.Scope{Operator: true, UserID: operator}, tauto.ID, "auto",
		"main"); err != nil || got.State != "deleted" {
		t.Fatalf("the operator's confirmation: %v %+v", err, got)
	}
	var inTenant, inInstallation int
	if err := su.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE tenant_id = $1 AND action = 'binding.data_deleted_confirmed' AND actor_kind = 'operator'
			AND actor_id = $2),
		count(*) FILTER (WHERE tenant_id IS NULL AND action = 'operator.binding.data_deleted_confirmed'
			AND actor_kind = 'operator' AND actor_id = $2)
		FROM audit_event`, tauto.ID, operator).Scan(&inTenant, &inInstallation); err != nil {
		t.Fatal(err)
	}
	if inTenant != 1 || inInstallation != 1 {
		t.Errorf("audit entries naming the operator: %d in the organisation's log, %d in the installation's",
			inTenant, inInstallation)
	}
}
