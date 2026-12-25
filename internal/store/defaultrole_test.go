// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// enable turns notes on with a choice of who gets its default role, "reader".
func (w collectionWorld) enable(t *testing.T, choice string) store.TenantApp {
	t.Helper()
	out, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", choice)
	if err != nil {
		t.Fatalf("enable with %q: %v", choice, err)
	}
	return out
}

func (w collectionWorld) everyone(t *testing.T) *store.RoleCollection {
	t.Helper()
	list, err := w.st.ListRoleCollections(ctx, w.sc, w.t.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Name == "Everyone" {
			return &c
		}
	}
	return nil
}

func (w collectionWorld) join(t *testing.T, email string) uuid.UUID {
	t.Helper()
	if _, err := w.st.CreateInvitation(ctx, w.sc, w.t.ID, store.NewInvitation{Email: email, InvitedBy: w.owner,
		Token: "token-" + email}, nil); err != nil {
		t.Fatal(err)
	}
	u := user(t, w.st, email)
	if _, _, err := w.st.AcceptInvitation(ctx, u, email, true, "token-"+email); err != nil {
		t.Fatal(err)
	}
	return u
}

// everyoneRole is what the organisation's list of apps says of notes, as "role by collection".
func (w collectionWorld) everyoneRole(t *testing.T) string {
	t.Helper()
	apps, err := w.st.ListTenantApps(ctx, w.sc, w.t.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range apps {
		if a.AppSlug == "notes" && a.EveryoneRole != nil {
			return a.EveryoneRole.Role + " by " + a.EveryoneRole.Collection
		}
	}
	return ""
}

func TestEnableAppDefaultRoleOffByDefault(t *testing.T) {
	w := newCollectionWorld(t, 1)
	if got := w.enable(t, ""); got.DefaultRole != nil {
		t.Fatalf("answer %+v", got.DefaultRole)
	}
	if c := w.everyone(t); c != nil {
		t.Fatalf("made %+v", c)
	}
	want(t, "a member", w.roles(t, w.members[0]))
	want(t, "who joins", w.roles(t, w.join(t, "new@acme.test")))
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", "everyone"); !isInvalid(err) {
		t.Fatalf("an unknown choice: %v", err)
	}
}

func TestEnableAppNewMembers(t *testing.T) {
	w := newCollectionWorld(t, 2)
	got := w.enable(t, "new_members").DefaultRole
	c := w.everyone(t)
	if c == nil || !c.OnJoin || len(c.Items) != 1 || c.Items[0].App != "notes" || c.Items[0].Role != "reader" {
		t.Fatalf("Everyone: %+v", c)
	}
	if got == nil || *got != (store.DefaultRoleGiven{Mode: "new_members", Role: "reader", CollectionID: c.ID}) {
		t.Fatalf("answer %+v", got)
	}
	want(t, "a member already", w.roles(t, w.members[0]))
	want(t, "who joins", w.roles(t, w.join(t, "new@acme.test")), "notes:reader")
	if r := w.everyoneRole(t); r != "reader by Everyone" {
		t.Fatalf("the list of apps says %q", r)
	}

	// whoever holds the collection gets another app's role with it, and a role in it of an app that is off is no obstacle
	w.assign(t, *c, w.members[0])
	if err := w.st.DisableApp(ctx, w.sc, w.t.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	other, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "devflow", "new_members")
	if err != nil || other.DefaultRole.People != 2 || other.DefaultRole.CollectionID != c.ID {
		t.Fatalf("a second app: %v %+v", err, other.DefaultRole)
	}
	want(t, "who holds it", w.roles(t, w.members[0]), "devflow:viewer", "notes:reader")
	want(t, "who does not", w.roles(t, w.members[1]))

	// again: nothing more
	before := w.everyone(t).Version
	w.enable(t, "new_members")
	if after := w.everyone(t); after.Version != before || len(after.Items) != 2 {
		t.Fatalf("again: %+v", after)
	}

	events, err := w.st.ListAudit(ctx, w.sc.InTenant(w.t.ID), store.AuditQuery{Tenant: &w.t.ID, Action: "tenant_app.enabled"})
	if err != nil || len(events) == 0 {
		t.Fatalf("audit: %v", err)
	}
	var said struct {
		DefaultRole string `json:"default_role"`
	}
	if err := json.Unmarshal(events[0].Data, &said); err != nil || said.DefaultRole != "new_members" {
		t.Fatalf("audit: %v %s", err, events[0].Data)
	}
}

func TestEnableAppAllMembers(t *testing.T) {
	w := newCollectionWorld(t, 3)
	agent := ids.New()
	if _, err := w.st.CreateAgent(ctx, w.sc, w.t.ID, store.NewAgent{Kind: "agent", Name: "Bot", OwnerID: w.owner,
		Consent: "implicit"}, "agent-bot", "uuid-bot", agent); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.UpdateMember(ctx, w.sc, w.t.ID, w.members[2], store.MemberPatch{Status: ptr("deactivated")}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second changes nothing
		got := w.enable(t, "all_members").DefaultRole
		if got == nil || got.Mode != "all_members" || got.People != 3 || got.Applying {
			t.Fatalf("answer %+v", got)
		}
		for _, u := range []uuid.UUID{w.owner, w.members[0], w.members[1]} {
			want(t, "an active member", w.roles(t, u), "notes:reader")
		}
		want(t, "a deactivated member", w.roles(t, w.members[2]))
		want(t, "an agent", w.roles(t, agent))
	}
	want(t, "who joins", w.roles(t, w.join(t, "new@acme.test")), "notes:reader")
}

func TestEnableAppDefaultRoleFullAccessRefused(t *testing.T) {
	w := newCollectionWorld(t, 1)
	open := notesApp
	open.Slug, open.Name, open.DefaultRole = "open", "Open", "editor"
	if _, _, err := w.st.ApplyApp(ctx, store.Scope{Operator: true}, open); err != nil {
		t.Fatal(err)
	}
	for _, choice := range []string{"new_members", "all_members"} {
		if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "open", choice); !errors.Is(err, store.ErrDefaultRoleFullAccess) {
			t.Fatalf("%s: %v", choice, err)
		}
	}
	if w.everyone(t) != nil {
		t.Fatal("the collection was made")
	}
	apps, err := w.st.ListTenantApps(ctx, w.sc, w.t.ID)
	if err != nil || len(apps) != 2 {
		t.Fatalf("a refused choice left the app on: %v %+v", err, apps)
	}
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "open", "off"); err != nil {
		t.Fatal(err)
	}
}

// TestEnableAppAllMembersHoldsBackFullAccess: every member would get what else the collection holds.
func TestEnableAppAllMembersHoldsBackFullAccess(t *testing.T) {
	w := newCollectionWorld(t, 1)
	if _, err := w.st.CreateRoleCollection(ctx, w.sc, w.t.ID, store.NewRoleCollection{Name: "Everyone", OnJoin: true,
		Items: []store.RoleCollectionItem{item("devflow", "admin")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", "all_members"); !errors.Is(err, store.ErrEveryoneFullAccess) {
		t.Fatalf("all members: %v", err)
	}
	want(t, "a member", w.roles(t, w.members[0]))
	w.enable(t, "new_members")
}

func TestEnableAppEveryoneNotOnJoin(t *testing.T) {
	w := newCollectionWorld(t, 0)
	c := w.collection(t, "EVERYONE")
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", "new_members"); !errors.Is(err, store.ErrEveryoneNotOnJoin) {
		t.Fatalf("not given to who joins: %v", err)
	}
	// renamed, it is out of the way
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, c.ID, store.RoleCollectionPatch{Name: ptr("Staff")}, 0); err != nil {
		t.Fatal(err)
	}
	w.enable(t, "new_members")
	if w.everyone(t) == nil {
		t.Fatal("no new collection")
	}
}

func TestEnableAppDefaultRoleOff(t *testing.T) {
	w := newCollectionWorld(t, 2)
	if _, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "notes", UserID: w.members[0], Role: "reader"}); err != nil {
		t.Fatal(err)
	}
	w.enable(t, "all_members")
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "devflow", "new_members"); err != nil {
		t.Fatal(err)
	}
	if got := w.enable(t, "off"); got.DefaultRole != nil {
		t.Fatalf("answer %+v", got.DefaultRole)
	}
	want(t, "given by hand too", w.roles(t, w.members[0]), "devflow:viewer", "notes:reader")
	want(t, "by the collection alone", w.roles(t, w.members[1]), "devflow:viewer")
	if r := w.everyoneRole(t); r != "" {
		t.Fatalf("the list of apps says %q", r)
	}
	w.enable(t, "off")
}

// TestDefaultRoleKeepsTheRoleItNamed: a manifest that names another default role later changes nobody's access.
func TestDefaultRoleKeepsTheRoleItNamed(t *testing.T) {
	w := newCollectionWorld(t, 1)
	w.enable(t, "all_members")
	next := notesApp
	next.Roles = append([]store.RoleDef{{Name: "commenter", Permissions: []string{"note.read"}}}, notesApp.Roles...)
	next.DefaultRole = "commenter"
	if _, _, err := w.st.ApplyApp(ctx, store.Scope{Operator: true}, next); err != nil {
		t.Fatal(err)
	}
	want(t, "after the manifest", w.roles(t, w.members[0]), "notes:reader")
	if r := w.everyoneRole(t); r != "reader by Everyone" {
		t.Fatalf("the list of apps says %q", r)
	}
}

func TestDefaultRoleBeforeAccessChange(t *testing.T) {
	w := newCollectionWorld(t, 0)
	testdb.BeforeAccessChange(t, w.pool, w.t.ID)
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", "new_members"); !errors.Is(err, store.ErrAccessChangePending) {
		t.Fatalf("before the change: %v", err)
	}
	w.enable(t, "")
}

func TestDefaultRoleWithScimJoin(t *testing.T) {
	w := newCollectionWorld(t, 0)
	w.enable(t, "new_members")
	id := ids.New()
	if _, err := w.st.ProvisionSCIMUser(ctx, store.SCIMUser{TenantID: w.t.ID, UserID: id, UserName: "ann", Active: true,
		Email: "ann@acme.test", Account: &store.UserProfile{ID: id, Email: "ann@acme.test", EmailVerified: true}}); err != nil {
		t.Fatal(err)
	}
	want(t, "provisioned", w.roles(t, id), "notes:reader")
	want(t, "source", assignmentSources(t, w, *w.everyone(t), id), "directory")

	// held through a group as well, it stays when the choice is taken back
	if _, err := w.st.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: w.t.ID, DisplayName: "Engineering",
		Members: []store.SCIMRef{{ID: id}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.CreateSCIMGroupMapping(ctx, w.sc, w.t.ID, "Engineering", "notes", "reader"); err != nil {
		t.Fatal(err)
	}
	w.enable(t, "off")
	want(t, "through the group", w.roles(t, id), "notes:reader")
}

func TestDefaultRoleWithSignupLink(t *testing.T) {
	w := newCollectionWorld(t, 0)
	code, err := w.signupLink(t, "open-day", false)
	if err != nil {
		t.Fatal(err)
	}
	w.enable(t, "new_members")
	want(t, "by the link", w.roles(t, w.joinByLink(t, code, "guest@acme.test")), "notes:reader")
}

func TestDefaultRoleAtMemberLimit(t *testing.T) {
	w := newCollectionWorld(t, 0)
	w.enable(t, "all_members")
	if _, err := w.st.SetTenantPlan(ctx, store.Scope{Operator: true}, w.t.ID, "", json.RawMessage(`{"max_members":1}`)); err != nil {
		t.Fatal(err)
	}
	u := user(t, w.st, "late@acme.test")
	var limit *store.LimitError
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, u, "member"); !errors.As(err, &limit) {
		t.Fatalf("over the limit: %v", err)
	}
	want(t, "refused", w.roles(t, u))
	if c := w.everyone(t); c.People != 1 {
		t.Fatalf("held by %d", c.People)
	}
}

func TestDefaultRoleLargeOrganisationApplies(t *testing.T) {
	defer func(n int) { store.CollectionInRequest = n }(store.CollectionInRequest)
	store.CollectionInRequest = 2
	w := newCollectionWorld(t, 3)
	if got := w.enable(t, "all_members").DefaultRole; !got.Applying || got.People != 4 {
		t.Fatalf("answer %+v", got)
	}
	want(t, "not yet", w.roles(t, w.members[0]))
	apply := func() {
		t.Helper()
		if n, err := w.st.ApplyRoleCollections(ctx); err != nil || n != 1 {
			t.Fatalf("apply: %d %v", n, err)
		}
	}
	apply()
	for _, u := range w.members {
		want(t, "applied", w.roles(t, u), "notes:reader")
	}
	w.enable(t, "off")
	want(t, "not yet taken", w.roles(t, w.members[0]), "notes:reader")
	apply()
	want(t, "taken", w.roles(t, w.members[0]))
}

func TestDefaultRoleLimits(t *testing.T) {
	w := newCollectionWorld(t, 0)
	for i := range store.MaxRoleCollections {
		w.collection(t, fmt.Sprintf("C%d", i))
	}
	if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", "new_members"); !isInvalid(err) {
		t.Fatalf("one collection too many: %v", err)
	}
}

// TestDefaultRoleMeetsOtherChanges: enabling an app for everyone while a person joins, a collection changes, a
// directory provisions someone or a manifest is applied: either comes first, the other waits, and both are done.
func TestDefaultRoleMeetsOtherChanges(t *testing.T) {
	op := store.Scope{Operator: true}
	old := notesApp
	old.Roles = append([]store.RoleDef{{Name: "old", Permissions: []string{"note.read"}}}, notesApp.Roles...)
	second := devflow
	second.Roles = append([]store.RoleDef{{Name: "old", Permissions: devflow.Roles[1].Permissions}}, devflow.Roles...)

	type change struct {
		do    func(*store.Store) error
		check func(t *testing.T)
	}
	cases := map[string]func(*testing.T, collectionWorld) change{
		"a person accepts an invitation": func(t *testing.T, w collectionWorld) change {
			if _, err := w.st.CreateInvitation(ctx, w.sc, w.t.ID, store.NewInvitation{Email: "ivy@acme.test",
				InvitedBy: w.owner, Token: "token"}, nil); err != nil {
				t.Fatal(err)
			}
			ivy := user(t, w.st, "ivy@acme.test")
			return change{func(st *store.Store) error {
				_, _, err := st.AcceptInvitation(ctx, ivy, "ivy@acme.test", true, "token")
				return err
			}, func(t *testing.T) { want(t, "who joined", w.roles(t, ivy), "devflow:viewer", "notes:reader") }}
		},
		"a directory provisions a person": func(t *testing.T, w collectionWorld) change {
			id := ids.New()
			in := store.SCIMUser{TenantID: w.t.ID, UserID: id, UserName: "ann", Active: true, Email: "ann@acme.test",
				Account: &store.UserProfile{ID: id, Email: "ann@acme.test", EmailVerified: true}}
			return change{func(st *store.Store) error { _, err := st.ProvisionSCIMUser(ctx, in); return err },
				func(t *testing.T) { want(t, "provisioned", w.roles(t, id), "devflow:viewer", "notes:reader") }}
		},
		"a directory changes a group": func(t *testing.T, w collectionWorld) change {
			b := w.members[0]
			if err := w.st.ProvisionForTest(ctx, w.t.ID, b); err != nil {
				t.Fatal(err)
			}
			grp, err := w.st.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: w.t.ID, DisplayName: "Engineering"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.st.CreateSCIMGroupMapping(ctx, w.sc, w.t.ID, "Engineering", "devflow", "operator"); err != nil {
				t.Fatal(err)
			}
			grp.Members = []store.SCIMRef{{ID: b}}
			return change{func(st *store.Store) error { _, err := st.ReplaceSCIMGroup(ctx, grp, 0); return err },
				func(t *testing.T) {
					want(t, "in the group", w.roles(t, b), "devflow:operator", "devflow:viewer", "notes:reader")
				}}
		},
		"the collection changes": func(t *testing.T, w collectionWorld) change {
			items := []store.RoleCollectionItem{item("devflow", "viewer"), item("notes", "reader"), item("devflow", "operator")}
			c := w.everyone(t)
			return change{func(st *store.Store) error {
				_, err := st.UpdateRoleCollection(ctx, w.sc, w.t.ID, c.ID, store.RoleCollectionPatch{Items: &items}, 0)
				return err
			}, func(t *testing.T) {
				want(t, "a member", w.roles(t, w.members[0]), "devflow:operator", "devflow:viewer", "notes:reader")
			}}
		},
		"the app's manifest drops a role that collections hold": func(t *testing.T, w collectionWorld) change {
			w.collection(t, "Old", item("notes", "old"))
			return change{func(st *store.Store) error { _, _, err := st.ApplyApp(ctx, op, notesApp); return err },
				func(t *testing.T) { want(t, "a member", w.roles(t, w.members[0]), "devflow:viewer", "notes:reader") }}
		},
		"another app's manifest drops a role that collections hold": func(t *testing.T, w collectionWorld) change {
			w.collection(t, "Old", item("devflow", "old"))
			return change{func(st *store.Store) error { _, _, err := st.ApplyApp(ctx, op, devflow); return err },
				func(t *testing.T) { want(t, "a member", w.roles(t, w.members[0]), "devflow:viewer", "notes:reader") }}
		},
	}
	for name, prepare := range cases {
		for _, order := range []string{"the app is first", "the app is second"} {
			t.Run(name+", "+order, func(t *testing.T) {
				lw := newLockWorld(t)
				w := collectionWorld{st: lw.st, t: lw.t, owner: lw.owner, sc: lw.sc, pool: lw.su,
					members: []uuid.UUID{user(t, lw.st, "b@acme.test")}}
				for _, m := range []store.Manifest{second, old} {
					if _, _, err := w.st.ApplyApp(ctx, op, m); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, w.members[0], "member"); err != nil {
					t.Fatal(err)
				}
				// on already, so that turning it on again does not itself wait for the app's row
				w.enable(t, "")
				if _, err := w.st.EnableAppFor(ctx, w.sc, w.t.ID, "devflow", "new_members"); err != nil {
					t.Fatal(err)
				}
				c := prepare(t, w)
				enable := func(st *store.Store) error {
					_, err := st.EnableAppFor(ctx, w.sc, w.t.ID, "notes", "all_members")
					return err
				}
				first, then := enable, c.do
				if order == "the app is second" {
					first, then = c.do, enable
				}
				if err1, err2 := lw.overlap(t, chainHead, 1, first, then); err1 != nil || err2 != nil {
					t.Fatalf("first: %v; second: %v", err1, err2)
				}
				c.check(t)
			})
		}
	}
}
