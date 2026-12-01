// SPDX-License-Identifier: Apache-2.0

package reconcile_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/reconcile"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestReconcile: every kind of difference between the database and Keycloak is reported; nothing changes without
// --repair; with it only the safe repairs are made, and what is left afterwards is what a person has to decide.
func TestReconcile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { su.Close(context.Background()) })
	st := store.New(pool)
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := su.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	operator := store.Scope{Operator: true}
	person := func(id uuid.UUID, name string) uuid.UUID {
		t.Helper()
		if _, err := st.UpsertUser(ctx, store.UserProfile{ID: id, Email: name + "@acme.test", EmailVerified: true}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	account := func(name string) uuid.UUID { return uuid.MustParse(fake.AddAccount(name+"@acme.test", name, "")) }

	owner := person(account("owner"), "owner")
	person(account("bea"), "bea")
	gone := person(ids.New(), "gone") // no account
	back := person(account("back"), "back")
	exec(`UPDATE app_user SET status = 'deleted' WHERE id = $1`, back) // erased, and the restore brought the account back
	queued := person(ids.New(), "queued")
	exec(`INSERT INTO directory_deletion (user_id) VALUES ($1)`, queued)
	imported := account("imported")
	fake.Lock()
	fake.Accounts[imported.String()]["attributes"] = map[string]any{"matura_import_source": []string{"auth0"}}
	fake.Unlock()
	account("selfregistered") // an account nobody has used Matura with yet: nothing to report

	tenant, err := st.CreateTenant(ctx, operator, store.NewTenant{Slug: "acme", Name: "Acme"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	type agent struct {
		id               uuid.UUID
		clientID, client string
	}
	newAgent := func(clientID, status string, inKeycloak bool) agent {
		t.Helper()
		a := agent{id: ids.New(), clientID: clientID, client: "lost-" + clientID}
		if inKeycloak {
			made, err := kc.CreateAgentClient(ctx, keycloak.AgentClient{ClientID: clientID, Name: clientID,
				TenantID: tenant.ID.String(), Kind: "agent"})
			if err != nil {
				t.Fatal(err)
			}
			a.client = made.UUID
		}
		exec(`INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'agent', 'active', 1)`, a.id)
		exec(`INSERT INTO agent (id, tenant_id, kind, name, client_id, client_uuid, status, version)
			VALUES ($1, $2, 'agent', $3, $3, $4, $5, 1)`, a.id, tenant.ID, clientID, a.client, status)
		return a
	}
	newAgent("agent-fine", "active", true)
	newAgent("agent-off", "deactivated", true)
	newAgent("agent-deleted", "deleted", true)
	newAgent("agent-deleted-cleanly", "deleted", false)
	newAgent("agent-lost", "active", false)
	moved := newAgent("agent-moved", "active", true)
	exec(`UPDATE agent SET client_uuid = 'before-the-restore' WHERE id = $1`, moved.id)
	if _, err := kc.CreateAgentClient(ctx, keycloak.AgentClient{ClientID: "agent-newer", Name: "newer",
		TenantID: tenant.ID.String(), Kind: "agent"}); err != nil {
		t.Fatal(err)
	}

	newApp := func(slug string) store.App {
		t.Helper()
		a, _, err := st.ApplyApp(ctx, operator, store.Manifest{Slug: slug, Name: slug,
			Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:9000/cb"}, PublicClient: true},
			Roles: []store.RoleDef{{Name: "user", Permissions: []string{"thing.read"}}}, DefaultRole: "user",
			Tenancy: store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	appClient := func(a store.App, mark string) {
		t.Helper()
		id, _, err := kc.CreateAppClient(ctx, mark, keycloak.AppClient{ClientID: a.Slug, Name: a.Slug, Public: true})
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO app_client (app_id, client_id, client_uuid) VALUES ($1, $2, $3)`, a.ID, a.Slug, id)
	}
	fine, other := newApp("fine"), newApp("other")
	appClient(fine, fine.ID.String())
	appClient(other, ids.New().String()) // marked as another app's
	if _, _, err := kc.CreateAppClient(ctx, ids.New().String(), keycloak.AppClient{ClientID: "newer-app",
		Name: "newer", Public: true}); err != nil {
		t.Fatal(err)
	}
	portal := "matura-portal-" + tenant.ID.String()
	if _, _, err := kc.CreatePortalClient(ctx, keycloak.PortalClient{ClientID: portal, Name: "portal",
		TenantID: tenant.ID.String(), Public: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetFGAStore(ctx, "store-1"); err != nil {
		t.Fatal(err)
	}
	cursor := int64(41)
	if err := st.SetFGACursor(ctx, &cursor); err != nil {
		t.Fatal(err)
	}

	r := &reconcile.Reconciler{Store: st, Keys: keys, Keycloak: kc, PageSize: 2}
	summary := func(rep reconcile.Report) []string {
		var out []string
		for _, f := range rep.Findings {
			s := f.Kind + " " + f.Subject
			switch {
			case f.Repaired:
				s += " repaired"
			case f.Repair != "":
				s += " repairable"
			}
			if f.Error != "" {
				s += " " + f.Error
			}
			out = append(out, s)
		}
		sort.Strings(out)
		return out
	}
	run := func(opt reconcile.Options, want ...string) reconcile.Report {
		t.Helper()
		rep, err := r.Run(ctx, opt)
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(want)
		if got := summary(rep); !slices.Equal(got, want) {
			t.Errorf("%+v:\n got  %s\n want %s", opt, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
		}
		if len(rep.Unchecked) != 0 {
			t.Errorf("not checked: %v", rep.Unchecked)
		}
		return rep
	}
	enabled := func(clientID string) bool { return fake.ClientByClientID(clientID)["enabled"] == true }
	left := []string{
		"user_without_account users/" + gone.String(),
		"imported_account_without_user accounts/" + imported.String(),
		"client_missing clients/agent-lost",
		"client_not_marked clients/other",
		"client_unrecorded clients/newer-app",
	}
	repairable := []string{
		"erased_user_with_account users/" + back.String(),
		"client_still_enabled clients/agent-off",
		"client_still_enabled clients/agent-deleted",
		"client_id_changed clients/agent-moved",
	}
	afterRestore := []string{"client_unrecorded clients/agent-newer", "client_unrecorded clients/" + portal}
	with := func(suffix string, lists ...[]string) []string {
		out := slices.Clone(left)
		for _, l := range lists {
			for _, s := range l {
				out = append(out, s+suffix)
			}
		}
		return out
	}

	// on a serving installation clients that are not recorded may be ones being made now
	rep := run(reconcile.Options{}, with(" repairable", repairable)...)
	if rep.Clean() || rep.FullSyncRequested || rep.Checked["people"] != 5 || rep.Checked["agents"] != 6 ||
		rep.Checked["apps"] != 2 {
		t.Errorf("read only: %+v", rep)
	}
	run(reconcile.Options{AfterRestore: true}, with(" repairable", repairable, afterRestore,
		[]string{"permissions_not_resynced openfga"})...)
	for _, c := range []string{"agent-off", "agent-deleted", "agent-newer", portal} {
		if !enabled(c) {
			t.Errorf("a run without --repair disabled %s", c)
		}
	}
	var n int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM directory_deletion`).Scan(&n); err != nil || n != 1 {
		t.Errorf("queued without --repair: %d %v", n, err)
	}
	if s, err := st.FGAState(ctx); err != nil || s.Cursor == nil {
		t.Errorf("the cursor without --repair: %v %v", s.Cursor, err)
	}

	rep = run(reconcile.Options{AfterRestore: true, Repair: true}, with(" repaired", repairable, afterRestore)...)
	if !rep.FullSyncRequested || rep.Clean() {
		t.Errorf("repair: %+v", rep)
	}
	for c, want := range map[string]bool{"agent-off": false, "agent-deleted": false, "agent-newer": false,
		portal: false, "agent-fine": true, "agent-moved": true, "fine": true, "other": true, "newer-app": true} {
		if enabled(c) != want {
			t.Errorf("%s enabled: %v, want %v", c, !want, want)
		}
	}
	var recorded string
	if err := su.QueryRow(ctx, `SELECT client_uuid FROM agent WHERE id = $1`, moved.id).Scan(&recorded); err != nil ||
		recorded != moved.client {
		t.Errorf("recorded uuid %q, want %q (%v)", recorded, moved.client, err)
	}
	if err := su.QueryRow(ctx, `SELECT count(*) FROM directory_deletion WHERE user_id = $1`, back).Scan(&n); err != nil || n != 1 {
		t.Errorf("the erased person's account is not queued: %d %v", n, err)
	}
	if err := su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action LIKE 'reconcile.%'`).Scan(&n); err != nil || n != 5 {
		t.Errorf("%d repairs audited, want 5 (%v)", n, err)
	}
	if s, err := st.FGAState(ctx); err != nil || s.Cursor != nil {
		t.Errorf("the cursor after --repair: %v %v", s.Cursor, err)
	}
	// a round of the sync that was under way cannot put the cursor back
	if err := st.AdvanceFGACursor(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if s, err := st.FGAState(ctx); err != nil || s.Cursor != nil {
		t.Errorf("an advance brought the cursor back: %v %v", s.Cursor, err)
	}
	run(reconcile.Options{AfterRestore: true, Repair: true}, left...)

	// without Keycloak, and with Keycloak failing, the run says what it did not compare
	for what, kc := range map[string]*keycloak.Client{"not configured": nil, "503": kc} {
		fake.Lock()
		fake.Down = true
		fake.Unlock()
		rep, err := (&reconcile.Reconciler{Store: st, Keys: keys, Keycloak: kc}).Run(ctx, reconcile.Options{Repair: true})
		if err != nil || rep.Clean() || len(rep.Findings) != 0 || !strings.Contains(strings.Join(rep.Unchecked, ";"), what) {
			t.Errorf("%s: %+v %v", what, rep, err)
		}
	}
}
