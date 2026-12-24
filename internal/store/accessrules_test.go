// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// audits counts the organisation's audit records of an action whose data holds the reason.
func (w collectionWorld) audits(t *testing.T, action, reason string) int {
	t.Helper()
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = $2
		AND data->>'reason' = $3`, w.t.ID, action, reason).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// exec changes rows directly, for states the store does not make.
func (w collectionWorld) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, q, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSignupJoinGivesNoFullAccessCollection: a collection given to everyone who joins that holds an app's owner role
// reaches people an owner adds, not those who come by a sign-up link; the log says it was left out.
func TestSignupJoinGivesNoFullAccessCollection(t *testing.T) {
	w := newCollectionWorld(t, 0)
	on := true
	everyone := w.collection(t, "Everyone", item("notes", "editor"))
	if _, err := w.st.CreateRoleCollection(ctx, w.sc, w.t.ID, store.NewRoleCollection{Name: "Readers",
		OnJoin: true, Items: []store.RoleCollectionItem{item("notes", "reader")}}); err != nil {
		t.Fatal(err)
	}
	code, err := w.signupLink(t, "open", false)
	if err != nil {
		t.Fatal(err)
	}
	// not a change the store allows while the link works; a manifest that names another owner role brings it about
	w.exec(t, `UPDATE role_collection SET on_join = true WHERE id = $1`, everyone.ID)
	want(t, "joined by link", w.roles(t, w.joinByLink(t, code, "link@acme.test")), "notes:reader")
	if n := w.audits(t, "authz.denied", "signup-collection-refused"); n != 1 {
		t.Fatalf("%d records of the collection left out, want 1", n)
	}
	invited := user(t, w.st, "invited@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, invited, "member"); err != nil {
		t.Fatal(err)
	}
	want(t, "added by hand", w.roles(t, invited), "notes:editor", "notes:reader")

	// while a link works, no change makes such a collection; a change of its name alone is not one
	name := "Everyone here"
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, everyone.ID, store.RoleCollectionPatch{Name: &name}, 0); err != nil {
		t.Fatalf("renaming: %v", err)
	}
	if _, err := w.st.CreateRoleCollection(ctx, w.sc, w.t.ID, store.NewRoleCollection{Name: "Another", OnJoin: true,
		Items: []store.RoleCollectionItem{item("notes", "editor")}}); !isInvalid(err) {
		t.Fatalf("a new one while a link works: %v", err)
	}
	editors := w.collection(t, "Editors", item("notes", "editor"))
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, editors.ID, store.RoleCollectionPatch{OnJoin: &on}, 0); !isInvalid(err) {
		t.Fatalf("giving it to everyone who joins while a link works: %v", err)
	}
	links, _, err := w.st.ListSignupLinks(ctx, w.sc, w.t.ID, store.Page{})
	if err != nil || len(links) != 1 {
		t.Fatalf("links: %v %v", links, err)
	}
	if _, err := w.st.RevokeSignupLink(ctx, w.sc, w.t.ID, links[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, editors.ID, store.RoleCollectionPatch{OnJoin: &on}, 0); err != nil {
		t.Fatalf("without a link that works: %v", err)
	}
	if _, err := w.signupLink(t, "second", false); !isInvalid(err) || !strings.Contains(err.Error(), "Editors") {
		t.Fatalf("a link beside such a collection: %v", err)
	}
}

// TestSignupLinkDefaultRoles: grant_defaults gives no app's default role that is its owner role or holds every
// permission: such a link is not made, and one made before gives the other defaults only.
func TestSignupLinkDefaultRoles(t *testing.T) {
	w := newCollectionWorld(t, 0)
	code, err := w.signupLink(t, "before", true)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*store.Manifest){
		"owner role":       func(m *store.Manifest) { m.OwnerRole = "reader" },
		"every permission": func(m *store.Manifest) { m.DefaultRole, m.OwnerRole = "editor", "reader" },
	} {
		m := notesApp
		change(&m)
		if _, _, err := w.st.ApplyApp(ctx, store.Scope{Operator: true}, m); err != nil {
			t.Fatal(err)
		}
		refused := w.audits(t, "authz.denied", "signup-default-role-refused")
		want(t, name, w.roles(t, w.joinByLink(t, code, ids.New().String()[24:]+"@acme.test")), "devflow:viewer")
		if n := w.audits(t, "authz.denied", "signup-default-role-refused"); n != refused+1 {
			t.Fatalf("%s: %d records of the role left out", name, n-refused)
		}
		if _, err := w.signupLink(t, "after", true); !isInvalid(err) || !strings.Contains(err.Error(), "notes") {
			t.Fatalf("%s: a new link with the default roles: %v", name, err)
		}
	}
	if _, err := w.signupLink(t, "without", false); err != nil {
		t.Fatalf("a link without them: %v", err)
	}
}

// TestRejoinBringsTheProfile: a person who comes back brings their profile as it is now, after the membership; the
// person's first joining sends none.
func TestRejoinBringsTheProfile(t *testing.T) {
	w := newCollectionWorld(t, 1)
	u := w.members[0]
	app, err := w.st.GetApp(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	var after int64
	next := func() []store.Change {
		t.Helper()
		list, to, err := w.st.Changes(ctx, app, after, 1000)
		if err != nil {
			t.Fatal(err)
		}
		after = to
		return list
	}
	next()
	if err := w.st.RemoveMember(ctx, w.sc, w.t.ID, u); err != nil {
		t.Fatal(err)
	}
	now, err := w.st.UpsertUser(ctx, store.UserProfile{ID: u, Email: "new@acme.test", EmailVerified: true, DisplayName: "New"})
	if err != nil {
		t.Fatal(err)
	}
	next()
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, u, "member"); err != nil {
		t.Fatal(err)
	}
	got := next()
	if len(got) != 2 || got[0].Type != "matura.membership.added" || got[1].Type != "matura.user.updated" ||
		got[1].Version != now.Version || !strings.Contains(string(got[1].Payload), "new@acme.test") {
		t.Fatalf("after coming back: %+v", got)
	}
	other := user(t, w.st, "first@acme.test")
	next()
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, other, "member"); err != nil {
		t.Fatal(err)
	}
	if got := next(); len(got) != 1 || got[0].Type != "matura.membership.added" {
		t.Fatalf("a first joining: %+v", got)
	}
}

// TestProfileChangesOfRemovedPeople: an app hears of profile changes of the people in the organisations that use it,
// not of those who left; an account's deletion still reaches it.
func TestProfileChangesOfRemovedPeople(t *testing.T) {
	w := newCollectionWorld(t, 2)
	left, stays := w.members[0], w.members[1]
	app, err := w.st.GetApp(ctx, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.st.RemoveMember(ctx, w.sc, w.t.ID, left); err != nil {
		t.Fatal(err)
	}
	_, after, err := w.st.Changes(ctx, app, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []uuid.UUID{left, stays} {
		if _, err := w.pool.Exec(ctx, `INSERT INTO outbox (type, subject, version, payload)
			SELECT 'matura.user.' || k, 'users/' || $1, 1, jsonb_build_object('id', $1::text)
			FROM unnest(ARRAY['updated', 'deleted']) k`, u.String()); err != nil {
			t.Fatal(err)
		}
	}
	list, _, err := w.st.Changes(ctx, app, after, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range list {
		got = append(got, strings.TrimPrefix(c.Type, "matura.")+" "+strings.TrimPrefix(c.Subject, "users/"))
	}
	slices.Sort(got)
	expected := []string{"user.deleted " + left.String(), "user.deleted " + stays.String(), "user.updated " + stays.String()}
	slices.Sort(expected)
	want(t, "feed", got, expected...)

	snap, err := w.st.AppSnapshot(ctx, app, store.SnapshotQuery{Tenant: w.t.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Users) != 2 || slices.ContainsFunc(snap.Users, func(u store.User) bool { return u.ID == left }) {
		t.Fatalf("the snapshot's people: %+v", snap.Users)
	}
	if !slices.ContainsFunc(snap.Members, func(m store.Membership) bool { return m.UserID == left && m.Status == "removed" }) {
		t.Fatal("the snapshot no longer says that the person left")
	}
}

// TestGrantWhileMemberIsRemoved: whichever comes first, a removed member is left without an active grant.
func TestGrantWhileMemberIsRemoved(t *testing.T) {
	w := newCollectionWorld(t, 0)
	for i := range 40 {
		u := user(t, w.st, "r"+ids.New().String()[24:]+"@acme.test")
		if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, u, "member"); err != nil {
			t.Fatal(err)
		}
		start, done := make(chan struct{}), make(chan error, 1)
		go func() {
			<-start
			_, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "notes", UserID: u, Role: "reader"})
			done <- err
		}()
		close(start)
		if err := w.st.RemoveMember(ctx, w.sc, w.t.ID, u); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil && !isInvalid(err) {
			t.Fatal(err)
		}
		if got := w.roles(t, u); len(got) != 0 {
			t.Fatalf("round %d: a removed member holds %v", i, got)
		}
	}
}

// TestRevokeDirectoryGrant: a grant a directory group's mapping made is refused by itself as it is in a list.
func TestRevokeDirectoryGrant(t *testing.T) {
	w := newCollectionWorld(t, 1)
	g, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "notes", UserID: w.members[0], Role: "reader"})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(t, `INSERT INTO scim_managed_grant (tenant_id, grant_id, user_id) VALUES ($1, $2, $3)`,
		w.t.ID, g.ID, w.members[0])
	if err := w.st.RevokeGrant(ctx, w.sc, w.t.ID, g.ID); !errors.Is(err, store.ErrConflict) ||
		!strings.Contains(err.Error(), "directory") {
		t.Fatalf("revoking a directory group's grant: %v", err)
	}
	want(t, "after", w.roles(t, w.members[0]), "notes:reader")
}
