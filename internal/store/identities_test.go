// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestSyncUserIdentities: each link made or gone is recorded once, in the person's organisations' logs and the
// installation's, and announced once to a confirmed address, however many syncs run at the same time; a link to
// the same provider naming another account is a link gone and another made; the person's export lists the links
// and their erasure forgets them (docs/review/2026-11-30-portals-roles-linking.md §3.3).
func TestSyncUserIdentities(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	alice, bob := ids.New(), ids.New()
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: alice, Email: "alice@acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: bob, Email: "bob@acme.test"}); err != nil { // unconfirmed
		t.Fatal(err)
	}
	acme, err := st.CreateTenant(ctx, store.Scope{UserID: alice}, store.NewTenant{Slug: "acme-ids", Name: "Acme"}, alice)
	if err != nil {
		t.Fatal(err)
	}
	carol := ids.New()
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: carol, Email: "carol@acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	// bob is not its only owner, so that he can be erased below
	other, err := st.CreateTenant(ctx, store.Scope{UserID: carol}, store.NewTenant{Slug: "other-ids", Name: "Other"},
		carol, bob)
	if err != nil {
		t.Fatal(err)
	}
	actx := store.WithActor(ctx, store.Actor{Kind: "user", ID: alice, Email: "alice@acme.test"})
	mail := func(c store.IdentityChange) store.Email {
		what := "connected"
		if !c.Linked {
			what = "disconnected"
		}
		return store.Email{Subject: c.Alias + " " + what, Body: c.ExternalUsername}
	}
	syncAs := func(user uuid.UUID, disconnected string, links ...store.LinkedIdentity) ([]store.UserIdentity,
		[]store.IdentityChange) {
		t.Helper()
		rows, changes, err := st.SyncUserIdentities(actx, user, store.IdentitySync{Current: links,
			Disconnected: disconnected, Mail: mail})
		if err != nil {
			t.Fatal(err)
		}
		return rows, changes
	}
	google := func(name string) store.LinkedIdentity { return store.LinkedIdentity{Alias: "google", Username: name} }
	github := store.LinkedIdentity{Alias: "github", Username: "alice-gh"}
	events := func(tenant *uuid.UUID) []string {
		t.Helper()
		q := store.AuditQuery{Tenant: tenant, Installation: tenant == nil, Action: "account.identity.", Limit: 100}
		list, err := st.ListAudit(ctx, store.Scope{Operator: true}, q)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for i := len(list) - 1; i >= 0; i-- { // oldest first
			e := list[i]
			var data map[string]any
			if err := json.Unmarshal(e.Data, &data); err != nil {
				t.Fatal(err)
			}
			canon, _ := json.Marshal(data) // keys sorted, as want writes them
			out = append(out, e.Action+" "+e.Target[strings.LastIndexByte(e.Target, '/')+1:]+" "+string(canon))
		}
		return out
	}
	mails := func(to string) []string {
		t.Helper()
		out := []string{}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT subject FROM email_outbox WHERE to_address = $1 ORDER BY id`, to)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	rows, changes := syncAs(alice, "", google("alice@gmail.com"))
	if len(changes) != 1 || !changes[0].Linked || len(rows) != 1 || rows[0].ExternalUsername != "alice@gmail.com" ||
		rows[0].FirstSeenAt.IsZero() {
		t.Fatalf("first link: rows %+v changes %+v", rows, changes)
	}
	if _, changes := syncAs(alice, "", google("alice@gmail.com")); len(changes) != 0 {
		t.Fatalf("an unchanged link was recorded again: %+v", changes)
	}

	// syncs at the same time (the portal's GET and its sync after a return from Keycloak) record github once
	var wg sync.WaitGroup
	var mu sync.Mutex
	linked := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, changes, err := st.SyncUserIdentities(actx, alice, store.IdentitySync{
				Current: []store.LinkedIdentity{google("alice@gmail.com"), github}, Mail: mail})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			linked += len(changes)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if linked != 1 {
		t.Fatalf("eight syncs at once recorded %d changes, want 1", linked)
	}

	// the same provider now names another account: gone, then made
	_, changes = syncAs(alice, "", google("ann.other@gmail.com"), github)
	if len(changes) != 2 || changes[0].Linked || changes[0].ExternalUsername != "alice@gmail.com" ||
		!changes[1].Linked || changes[1].ExternalUsername != "ann.other@gmail.com" {
		t.Fatalf("another account at the same provider: %+v", changes)
	}

	// disconnected through maturad (google), and gone on Keycloak's own page (github)
	rows, changes = syncAs(alice, "google")
	if len(rows) != 0 || len(changes) != 2 {
		t.Fatalf("both gone: rows %+v changes %+v", rows, changes)
	}
	for _, c := range changes {
		if c.Linked || c.Here != (c.Alias == "google") {
			t.Fatalf("gone: %+v", changes)
		}
	}

	want := []string{
		`account.identity.linked google {"external_username":"alice@gmail.com","provider":"google","source":"keycloak","user_id":"` + alice.String() + `"}`,
		`account.identity.linked github {"external_username":"alice-gh","provider":"github","source":"keycloak","user_id":"` + alice.String() + `"}`,
		`account.identity.unlinked google {"external_username":"alice@gmail.com","provider":"google","source":"keycloak","user_id":"` + alice.String() + `"}`,
		`account.identity.linked google {"external_username":"ann.other@gmail.com","provider":"google","source":"keycloak","user_id":"` + alice.String() + `"}`,
	}
	for _, tenant := range []*uuid.UUID{&acme.ID, nil} {
		got := events(tenant)
		if len(got) != 6 {
			t.Fatalf("log of %v: %d events, want 6:\n%s", tenant, len(got), strings.Join(got, "\n"))
		}
		for i, w := range want {
			if got[i] != w {
				t.Fatalf("log of %v, event %d:\n got %s\nwant %s", tenant, i, got[i], w)
			}
		}
		for _, g := range got[4:] {
			source := `"source":"keycloak"`
			if strings.Contains(g, "unlinked google") {
				source = `"source":"matura"`
			}
			if !strings.HasPrefix(g, "account.identity.unlinked") || !strings.Contains(g, source) {
				t.Fatalf("log of %v: %s", tenant, g)
			}
		}
		v, err := st.VerifyAudit(ctx, store.Scope{Operator: true}, func() uuid.UUID {
			if tenant == nil {
				return uuid.Nil
			}
			return *tenant
		}())
		if err != nil || !v.OK {
			t.Fatalf("chain of %v: %+v %v", tenant, v, err)
		}
	}
	if got := events(&other.ID); len(got) != 0 {
		t.Fatalf("an organisation alice is not in records her links: %v", got)
	}
	if got := mails("alice@acme.test"); strings.Join(got, ",") != "google connected,github connected,"+
		"google disconnected,google connected,google disconnected,github disconnected" {
		t.Fatalf("mails: %v", got)
	}

	// an unconfirmed address gets no mail; the change is recorded all the same
	if _, changes := syncAs(bob, "", github); len(changes) != 1 {
		t.Fatalf("bob: %+v", changes)
	}
	if got := mails("bob@acme.test"); len(got) != 0 {
		t.Fatalf("mail to an unconfirmed address: %v", got)
	}
	if got := events(&other.ID); len(got) != 1 {
		t.Fatalf("bob's organisation: %v", got)
	}

	// the person's own export lists the links; their erasure forgets them
	syncAs(alice, "", google("alice@gmail.com"))
	data, err := st.ExportUserData(ctx, alice)
	if err != nil || len(data.Identities) != 1 || data.Identities[0].Alias != "google" {
		t.Fatalf("export: %+v %v", data.Identities, err)
	}
	if got, err := st.UserIdentities(ctx, bob); err != nil || len(got) != 1 {
		t.Fatalf("bob's rows: %+v %v", got, err)
	}
	if err := st.DeleteUser(ctx, store.Scope{Operator: true}, bob); err != nil {
		t.Fatal(err)
	}
	if got, err := st.UserIdentities(ctx, bob); err != nil || len(got) != 0 {
		t.Fatalf("after erasure: %+v %v", got, err)
	}
}

// TestIdentitySSO: an organisation's own provider is listed when the account is linked to it, or when the person is
// an active member of the organisation that verified their address's domain; it counts as a way in only when linked
// and the domain matches (what a sign-in through it checks).
func TestIdentitySSO(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	alice, bob := ids.New(), ids.New()
	for id, email := range map[uuid.UUID]string{alice: "alice@acme.test", bob: "bob@elsewhere.test"} {
		if _, err := st.UpsertUser(ctx, store.UserProfile{ID: id, Email: email, EmailVerified: true}); err != nil {
			t.Fatal(err)
		}
	}
	acme, err := st.CreateTenant(ctx, store.Scope{UserID: alice}, store.NewTenant{Slug: "acme-sso", Name: "Acme"}, alice)
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
			VALUES ($1, 'acme.test', 'challenge', now(), 1)`, acme.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, config, version)
			VALUES ($1, 'acme-oidc', 'oidc', 'Acme', '{}', 1)`, acme.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.IdentitySSO(ctx, alice, nil)
	if err != nil || len(got) != 1 || got[0].TenantID != acme.ID || got[0].Name != "Acme" || got[0].Linked ||
		got[0].SignIn {
		t.Fatalf("a member of the domain's organisation, not linked: %+v %v", got, err)
	}
	got, err = st.IdentitySSO(ctx, alice, []string{"acme-oidc", "unknown"})
	if err != nil || len(got) != 1 || !got[0].Linked || !got[0].SignIn {
		t.Fatalf("linked: %+v %v", got, err)
	}
	got, err = st.IdentitySSO(ctx, bob, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("someone else: %+v %v", got, err)
	}
	got, err = st.IdentitySSO(ctx, bob, []string{"acme-oidc"})
	if err != nil || len(got) != 1 || !got[0].Linked || got[0].SignIn {
		t.Fatalf("linked from another domain: listed, but not a way in: %+v %v", got, err)
	}
}
