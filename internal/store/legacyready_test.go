// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The legacy grace repair: an installation upgraded from a Matura before the setting "ready" has apps whose stored
// manifest says nothing about who confirms shared storage, and bindings that wait for an app that never confirms.
// After the grace period they are marked ready, once, with a label and an audit entry that say so.
func TestLegacyReadyGraceRepair(t *testing.T) {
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
	for slug, ready := range map[string]string{"legacy": "", "explicit": "app", "selfconfirm": ""} {
		app, _, err := st.ApplyApp(ctx, op, readyApp(slug, ready))
		if err != nil {
			t.Fatal(err)
		}
		apps[slug] = app
	}
	// what the Matura of the previous build stored for the apps that said nothing: no ready anywhere
	if _, err := su.Exec(ctx, `UPDATE app SET manifest = manifest #- '{tenancy,ready}' WHERE slug IN ('legacy', 'selfconfirm')`); err != nil {
		t.Fatal(err)
	}
	// two organisations of the owner-like app, long waiting; one that enabled it a moment ago; the explicit app; the
	// app that confirms itself
	orgs := map[string]store.Tenant{}
	for _, c := range []struct{ org, app, age string }{
		{"orga", "legacy", "5 days"}, {"orgb", "legacy", "5 days"}, {"orgfresh", "legacy", "10 minutes"},
		{"orgexplicit", "explicit", "5 days"}, {"orgself", "selfconfirm", "10 minutes"},
	} {
		tn := tenant(t, st, owner, c.org)
		if _, err := st.EnableApp(ctx, sc, tn.ID, c.app); err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, `UPDATE binding SET state = 'requested', location_label = NULL,
			updated_at = now() - $2::interval WHERE tenant_id = $1`, tn.ID, c.age); err != nil {
			t.Fatal(err)
		}
		orgs[c.org] = tn
	}
	// the app that confirms itself registers and confirms within the grace period, as the handshake says
	if _, err := st.RegisterBinding(ctx, apps["selfconfirm"], orgs["orgself"].ID, "main",
		store.AppStorage{LocationLabel: "mine"}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.BindingReady(ctx, apps["selfconfirm"], orgs["orgself"].ID, "main"); err != nil || got.State != "ready" {
		t.Fatalf("the app's :ready: %v %+v", err, got)
	}

	// without a grace period (the default of a Store; MATURA_APP_READY_GRACE=off) nothing is assumed
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 0 || bindingOf(t, st, orgs["orga"].ID, "legacy").State != "requested" {
		t.Fatalf("with the repair off: %d %v", n, err)
	}
	st.SetReadyGrace(time.Hour)

	// what a person is told while they wait
	fresh := bindingOf(t, st, orgs["orgfresh"].ID, "legacy")
	if fresh.State != "requested" || fresh.WaitingFor != store.WaitApp || !strings.Contains(fresh.Waiting, "assumes the storage ready") {
		t.Errorf("waiting text of a binding in its grace period: %+v", fresh)
	}
	if exp := bindingOf(t, st, orgs["orgexplicit"].ID, "explicit"); strings.Contains(exp.Waiting, "assumes") {
		t.Errorf("an app that said ready: app is told it will be assumed ready: %q", exp.Waiting)
	}

	before := bindingOf(t, st, orgs["orga"].ID, "legacy").Version
	n, err := st.ReconcileBindings(ctx)
	if err != nil || n != 2 {
		t.Fatalf("one round: %d %v, want the two long-waiting bindings", n, err)
	}
	for _, org := range []string{"orga", "orgb"} {
		b := bindingOf(t, st, orgs[org].ID, "legacy")
		if b.State != "ready" || b.Version <= before || b.LocationLabel == nil ||
			*b.LocationLabel != "assumed ready: no confirmation from the app after 1h" || b.WaitingFor != "" {
			t.Errorf("%s after the round: %+v", org, b)
		}
	}
	if b := bindingOf(t, st, orgs["orgfresh"].ID, "legacy"); b.State != "requested" {
		t.Errorf("a binding inside its grace period: %s", b.State)
	}
	if b := bindingOf(t, st, orgs["orgexplicit"].ID, "explicit"); b.State != "requested" {
		t.Errorf("an app that said ready: app was repaired: %s", b.State)
	}
	if b := bindingOf(t, st, orgs["orgself"].ID, "selfconfirm"); b.State != "ready" || *b.LocationLabel != "mine" {
		t.Errorf("an app that confirmed in time: %+v", b)
	}
	// the same events as any ready transition, and an audit entry that names the rule
	var ready, entries int
	var rule string
	if err := su.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE tenant_id = $1
		AND type IN ('matura.binding.ready', 'matura.placement.ready')`, orgs["orga"].ID).Scan(&ready); err != nil || ready != 2 {
		t.Errorf("ready events: %d %v", ready, err)
	}
	if err := su.QueryRow(ctx, `SELECT count(*), coalesce(max(data->>'rule'), '') FROM audit_event
		WHERE tenant_id = $1 AND action = 'placement.assumed-ready' AND actor_kind = 'system'`, orgs["orga"].ID).
		Scan(&entries, &rule); err != nil || entries != 1 || rule != "legacy-ready-grace" {
		t.Errorf("audit entries: %d %q %v", entries, rule, err)
	}
	// once: nothing more to do, and the app's later :ready is harmless
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 0 {
		t.Errorf("second round: %d %v", n, err)
	}
	if got, err := st.BindingReady(ctx, apps["legacy"], orgs["orga"].ID, "main"); err != nil || got.State != "ready" {
		t.Errorf("the app's late :ready: %v %+v", err, got)
	}
	// a manifest applied again says ready: what waits then is marked at once, by the existing repair
	if _, _, err := st.ApplyApp(ctx, op, readyApp("legacy", "")); err != nil {
		t.Fatal(err)
	}
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 1 || bindingOf(t, st, orgs["orgfresh"].ID, "legacy").State != "ready" {
		t.Errorf("after applying the manifest: %d %v", n, err)
	}
}

// Review M5 for the grace repair: bindings that wait for their app, however many and however old, never keep it from
// reaching a legacy binding, and a round with nothing to do is one cheap query.
func TestLegacyReadyRepairIsNotStarved(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := store.New(pool)
	st.SetReadyGrace(time.Hour)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = su.Close(ctx) })
	op := store.Scope{Operator: true}
	owner := user(t, st, "owner@acme.test")
	if _, _, err := st.ApplyApp(ctx, op, readyApp("legacy", "")); err != nil {
		t.Fatal(err)
	}
	// two modes and nothing said, and ready: app: the app confirms, whatever the age
	two := readyApp("byapp", "")
	two.Tenancy.Modes = []string{"shared", "schema"}
	if _, _, err := st.ApplyApp(ctx, op, two); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ApplyApp(ctx, op, readyApp("explicit", "app")); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE app SET manifest = manifest #- '{tenancy,ready}' WHERE slug = 'legacy'`); err != nil {
		t.Fatal(err)
	}
	tn := tenant(t, st, owner, "orglegacy")
	if _, err := st.EnableApp(ctx, store.Scope{UserID: owner}, tn.ID, "legacy"); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `UPDATE binding SET state = 'requested', location_label = NULL,
		updated_at = now() - interval '1 hour 5 minutes' WHERE tenant_id = $1`, tn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(ctx, `INSERT INTO tenant (id, slug, name, kind, status, data_mode_default, version)
		SELECT gen_random_uuid(), 'many-' || g, 'many', 'company', 'active', 'shared', 1 FROM generate_series(1, 240) g`); err != nil {
		t.Fatal(err)
	}
	// 240 older bindings that wait for their app: 120 of each kind
	if _, err := su.Exec(ctx, `INSERT INTO binding (id, tenant_id, app_id, service, kind, mode, manager, state, version,
			updated_at)
		SELECT gen_random_uuid(), t.id, a.id, 'main', 'postgres', 'shared', 'app', 'requested', 1, now() - interval '30 days'
		FROM (SELECT id, row_number() OVER () AS n FROM tenant WHERE slug LIKE 'many-%') t
		JOIN app a ON a.slug = CASE WHEN t.n <= 120 THEN 'byapp' ELSE 'explicit' END`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 1 || bindingOf(t, st, tn.ID, "legacy").State != "ready" {
		t.Fatalf("reconcile: %d %v", n, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("a round took %s", d)
	}
	if n, err := st.ReconcileBindings(ctx); err != nil || n != 0 {
		t.Errorf("second round: %d %v", n, err)
	}
	var rows int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM binding WHERE state = 'requested'`).Scan(&rows); err != nil || rows != 240 {
		t.Errorf("bindings left waiting for their app: %d %v", rows, err)
	}
}
