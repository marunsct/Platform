// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// Role collections and access only through roles (docs/review/2026-11-30-portals-roles-linking.md §2).

var notesApp = store.Manifest{
	Slug: "notes", Name: "Notes",
	Auth: store.ManifestAuth{RedirectURIs: []string{"http://localhost:8001/auth/callback"}, PublicClient: true},
	Roles: []store.RoleDef{
		{Name: "editor", Permissions: []string{"*"}},
		{Name: "reader", Permissions: []string{"note.read"}},
	},
	DefaultRole: "reader", OwnerRole: "editor",
	Tenancy: store.Tenancy{Modes: []string{"shared"}, Managers: []string{"platform"}},
}

// collectionWorld is an organisation with two enabled apps, its owner and members who joined before the apps were
// enabled (so that they hold nothing).
type collectionWorld struct {
	st      *store.Store
	t       store.Tenant
	owner   uuid.UUID
	members []uuid.UUID
	sc      store.Scope
	pool    *pgxpool.Pool
}

func newCollectionWorld(t *testing.T, members int) collectionWorld {
	t.Helper()
	st, pool := setup(t)
	op := store.Scope{Operator: true}
	for _, m := range []store.Manifest{devflow, notesApp} {
		if _, _, err := st.ApplyApp(ctx, op, m); err != nil {
			t.Fatal(err)
		}
	}
	w := collectionWorld{st: st, pool: pool}
	w.owner = user(t, st, "owner@acme.test")
	w.t = tenant(t, st, w.owner, "acme")
	w.sc = store.Scope{UserID: w.owner}
	for i := range members {
		u := user(t, st, "m"+string(rune('a'+i))+"@acme.test")
		if _, err := st.AddMember(ctx, w.sc, w.t.ID, u, "member"); err != nil {
			t.Fatal(err)
		}
		w.members = append(w.members, u)
	}
	for _, app := range []string{"devflow", "notes"} {
		if _, err := st.EnableApp(ctx, w.sc, w.t.ID, app); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// roles is what the person holds, as "app:role" or "app:role@workspace", sorted.
func (w collectionWorld) roles(t *testing.T, u uuid.UUID) []string {
	t.Helper()
	gs, _, err := w.st.ListGrants(ctx, w.sc, w.t.ID, store.GrantFilter{UserID: u}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range gs {
		s := g.AppSlug + ":" + g.Role
		if g.WorkspaceID != nil {
			s += "@ws"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func (w collectionWorld) grant(t *testing.T, u uuid.UUID, app, role string) store.GrantListing {
	t.Helper()
	gs, _, err := w.st.ListGrants(ctx, w.sc, w.t.ID, store.GrantFilter{UserID: u, App: app}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gs {
		if g.Role == role && g.WorkspaceID == nil {
			return g
		}
	}
	t.Fatalf("%s holds no %s:%s", u, app, role)
	return store.GrantListing{}
}

func (w collectionWorld) collection(t *testing.T, name string, items ...store.RoleCollectionItem) store.RoleCollection {
	t.Helper()
	c, err := w.st.CreateRoleCollection(ctx, w.sc, w.t.ID, store.NewRoleCollection{Name: name, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (w collectionWorld) assign(t *testing.T, c store.RoleCollection, u uuid.UUID) store.RoleCollectionAssignment {
	t.Helper()
	a, applying, err := w.st.AssignRoleCollection(ctx, w.sc, w.t.ID, c.ID, u, "", "manual")
	if err != nil || applying {
		t.Fatalf("assign: %v applying=%v", err, applying)
	}
	return a
}

func item(app, role string) store.RoleCollectionItem {
	return store.RoleCollectionItem{App: app, Role: role}
}

func want(t *testing.T, what string, got []string, expected ...string) {
	t.Helper()
	if !slices.Equal(got, expected) {
		t.Fatalf("%s: %v, want %v", what, got, expected)
	}
}

// TestCollectionGrants: giving a collection makes ordinary grants, remembered as the collection's; they cannot be
// revoked by hand; changing and taking back the collection follows; grants by hand and collections meet in both
// orders; two collections stand behind one grant.
func TestCollectionGrants(t *testing.T) {
	w := newCollectionWorld(t, 2)
	b, c := w.members[0], w.members[1]
	want(t, "before", w.roles(t, b))

	analyst := w.collection(t, "Analyst", item("devflow", "viewer"), item("notes", "reader"))
	if len(analyst.Items) != 2 || analyst.Items[0].FullAccess || analyst.State != "ready" {
		t.Fatalf("collection %+v", analyst)
	}
	w.assign(t, analyst, b)
	want(t, "given", w.roles(t, b), "devflow:viewer", "notes:reader")
	g := w.grant(t, b, "devflow", "viewer")
	if len(g.Sources) != 1 || g.Sources[0].Kind != "collection" || g.Sources[0].Collection != "Analyst" {
		t.Fatalf("sources %+v", g.Sources)
	}
	if got, _ := w.st.GetRoleCollection(ctx, w.sc, w.t.ID, analyst.ID); got.People != 1 {
		t.Fatalf("people %d", got.People)
	}

	// by hand: refused, naming the collection
	var ce *store.CollectionGrantError
	if err := w.st.RevokeGrant(ctx, w.sc, w.t.ID, g.ID); !errors.As(err, &ce) || !errors.Is(err, store.ErrConflict) ||
		!strings.Contains(err.Error(), "Analyst") {
		t.Fatalf("revoking a collection's grant by hand: %v", err)
	}

	// a role taken out of the collection goes from its holder
	items := []store.RoleCollectionItem{item("devflow", "viewer")}
	analyst, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, analyst.ID, store.RoleCollectionPatch{Items: &items},
		analyst.Version)
	if err != nil || analyst.State != "ready" {
		t.Fatalf("update: %v %+v", err, analyst)
	}
	want(t, "after removing notes", w.roles(t, b), "devflow:viewer")
	// an old version is refused
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, analyst.ID, store.RoleCollectionPatch{Items: &items},
		analyst.Version-1); !errors.Is(err, store.ErrVersion) {
		t.Fatalf("stale version: %v", err)
	}

	// by hand first, then the collection: no second grant; the hand's grant revoked: the collection's comes
	if _, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "devflow", UserID: c, Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	w.assign(t, analyst, c)
	hand := w.grant(t, c, "devflow", "viewer")
	if hand.Sources[0].Kind != "direct" {
		t.Fatalf("hand grant sources %+v", hand.Sources)
	}
	if err := w.st.RevokeGrant(ctx, w.sc, w.t.ID, hand.ID); err != nil {
		t.Fatal(err)
	}
	made := w.grant(t, c, "devflow", "viewer")
	if made.ID == hand.ID || made.Sources[0].Kind != "collection" {
		t.Fatalf("after revoking the hand's grant: %+v", made)
	}
	// the collection first, then by hand: the grant exists, refused as a duplicate
	if _, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "devflow", UserID: c, Role: "viewer"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate by hand: %v", err)
	}

	// two collections behind one grant
	viewers := w.collection(t, "Viewers", item("devflow", "viewer"))
	va := w.assign(t, viewers, b)
	g2 := w.grant(t, b, "devflow", "viewer")
	if g2.ID != g.ID || len(g2.Sources) != 2 {
		t.Fatalf("two collections: %+v (first grant %s)", g2, g.ID)
	}
	list, _, err := w.st.ListCollectionAssignments(ctx, w.sc, w.t.ID, analyst.ID, store.Page{})
	if err != nil || len(list) != 2 {
		t.Fatalf("assignments: %v %+v", err, list)
	}
	ba := list[0]
	if *ba.UserID != b {
		ba = list[1]
	}
	if applying, err := w.st.UnassignRoleCollection(ctx, w.sc, w.t.ID, analyst.ID, ba.ID); err != nil || applying {
		t.Fatal(err, applying)
	}
	want(t, "one collection left", w.roles(t, b), "devflow:viewer")
	if _, err := w.st.UnassignRoleCollection(ctx, w.sc, w.t.ID, viewers.ID, va.ID); err != nil {
		t.Fatal(err)
	}
	want(t, "none left", w.roles(t, b))

	// a member's access shows the collection and its roles' sources; the owner holds owner roles without grants
	acc, err := w.st.GetMemberAccess(ctx, w.sc, w.t.ID, c)
	if err != nil || len(acc.Collections) != 1 || acc.Collections[0].Name != "Analyst" || len(acc.Apps) != 1 ||
		acc.Apps[0].Roles[0].Sources[0].Kind != "collection" {
		t.Fatalf("member access: %v %+v", err, acc)
	}
	acc, err = w.st.GetMemberAccess(ctx, w.sc, w.t.ID, w.owner)
	if err != nil || len(acc.Apps) != 2 || acc.Apps[0].Roles[0].Sources[0].Kind != "owner" ||
		acc.Apps[0].Roles[0].GrantID != nil {
		t.Fatalf("owner access: %v %+v", err, acc)
	}

	// deleting the collection takes its roles from everyone
	if err := w.st.DeleteRoleCollection(ctx, w.sc, w.t.ID, analyst.ID); err != nil {
		t.Fatal(err)
	}
	want(t, "after delete", w.roles(t, c))
	if _, err := w.st.GetRoleCollection(ctx, w.sc, w.t.ID, analyst.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted collection: %v", err)
	}
}

// TestCollectionRules: names, limits, roles of apps not enabled, workspaces, a person who leaves.
func TestCollectionRules(t *testing.T) {
	w := newCollectionWorld(t, 1)
	b := w.members[0]
	w.collection(t, "Ops")
	for _, tc := range []struct {
		name string
		in   store.NewRoleCollection
		want func(error) bool
	}{
		{"duplicate name", store.NewRoleCollection{Name: " ops "}, func(err error) bool { return errors.Is(err, store.ErrConflict) }},
		{"empty name", store.NewRoleCollection{Name: "  "}, isInvalid},
		{"unknown role", store.NewRoleCollection{Name: "x", Items: []store.RoleCollectionItem{item("devflow", "nope")}}, isInvalid},
		{"unknown app", store.NewRoleCollection{Name: "x", Items: []store.RoleCollectionItem{item("nope", "viewer")}}, isInvalid},
		{"twice", store.NewRoleCollection{Name: "x", Items: []store.RoleCollectionItem{item("devflow", "viewer"),
			item("devflow", "viewer")}}, isInvalid},
		{"too many", store.NewRoleCollection{Name: "x", Items: slices.Repeat([]store.RoleCollectionItem{item("devflow", "viewer")}, 51)}, isInvalid},
	} {
		if _, err := w.st.CreateRoleCollection(ctx, w.sc, w.t.ID, tc.in); !tc.want(err) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	// a role in one workspace
	ws, err := w.st.CreateWorkspace(ctx, w.sc, w.t.ID, "Team A")
	if err != nil {
		t.Fatal(err)
	}
	scoped := w.collection(t, "Team A operators", store.RoleCollectionItem{App: "devflow", Role: "operator", WorkspaceID: &ws.ID})
	w.assign(t, scoped, b)
	want(t, "workspace role", w.roles(t, b), "devflow:operator@ws")
	// full access is marked
	full := w.collection(t, "Admins", item("notes", "editor"))
	if !full.Items[0].FullAccess {
		t.Fatalf("owner role not marked: %+v", full.Items)
	}
	// a member who is not active cannot be given one
	if _, _, err := w.st.AssignRoleCollection(ctx, w.sc, w.t.ID, full.ID, uuid.New(), "", "manual"); !isInvalid(err) {
		t.Fatalf("assigning to a stranger: %v", err)
	}

	// the person leaves: grants and assignments go
	if err := w.st.RemoveMember(ctx, w.sc, w.t.ID, b); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.st.GetRoleCollection(ctx, w.sc, w.t.ID, scoped.ID); got.People != 0 {
		t.Fatalf("people after leaving: %d", got.People)
	}
	list, _, err := w.st.ListCollectionAssignments(ctx, w.sc, w.t.ID, scoped.ID, store.Page{})
	if err != nil || len(list) != 0 {
		t.Fatalf("assignments after leaving: %v %+v", err, list)
	}
}

// TestCollectionThroughGroups: a collection given to a directory group reaches its members, follows the group's
// membership, and hands a grant to a group mapping that also wants it instead of revoking it.
func TestCollectionThroughGroups(t *testing.T) {
	w := newCollectionWorld(t, 2)
	b, c := w.members[0], w.members[1]
	if err := w.st.ProvisionForTest(ctx, w.t.ID, b, c); err != nil {
		t.Fatal(err)
	}
	grp, err := w.st.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: w.t.ID, DisplayName: "Engineering",
		Members: []store.SCIMRef{{ID: b}}})
	if err != nil {
		t.Fatal(err)
	}
	eng := w.collection(t, "Engineering", item("devflow", "operator"), item("notes", "reader"))
	a, applying, err := w.st.AssignRoleCollection(ctx, w.sc, w.t.ID, eng.ID, uuid.Nil, "engineering", "manual")
	if err != nil || applying || a.Subject != "group" {
		t.Fatalf("assign to group: %v %v %+v", err, applying, a)
	}
	want(t, "group member", w.roles(t, b), "devflow:operator", "notes:reader")
	want(t, "not in the group", w.roles(t, c))
	list, _, err := w.st.ListCollectionAssignments(ctx, w.sc, w.t.ID, eng.ID, store.Page{})
	if err != nil || len(list) != 2 || !list[0].ThroughGroup || *list[0].UserID != b || list[0].Source != "directory" {
		t.Fatalf("assignments with people through the group: %v %+v", err, list)
	}

	// joining the group gives, leaving takes; a mapping that wants the same role keeps it
	if _, err := w.st.CreateSCIMGroupMapping(ctx, w.sc, w.t.ID, "Engineering", "notes", "reader"); err != nil {
		t.Fatal(err)
	}
	grp.Members = []store.SCIMRef{{ID: b}, {ID: c}}
	if grp, err = w.st.ReplaceSCIMGroup(ctx, grp, 0); err != nil {
		t.Fatal(err)
	}
	want(t, "joined the group", w.roles(t, c), "devflow:operator", "notes:reader")
	if _, err := w.st.UnassignRoleCollection(ctx, w.sc, w.t.ID, eng.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	want(t, "the mapping keeps its role", w.roles(t, c), "notes:reader")
	if g := w.grant(t, c, "notes", "reader"); g.Sources[0].Kind != "directory" || g.Sources[0].Group != "Engineering" {
		t.Fatalf("handed to the group: %+v", g.Sources)
	}
}

// TestCollectionBackground: a change that reaches more people than one request handles is marked applying and the
// worker's call finishes it; a large delete runs in batches.
func TestCollectionBackground(t *testing.T) {
	defer func(n int) { store.CollectionInRequest = n }(store.CollectionInRequest)
	store.CollectionInRequest = 2
	w := newCollectionWorld(t, 3)
	team := w.collection(t, "Team")
	for _, u := range w.members {
		w.assign(t, team, u)
	}
	items := []store.RoleCollectionItem{item("devflow", "viewer")}
	team, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, team.ID, store.RoleCollectionPatch{Items: &items}, 0)
	if err != nil || team.State != "applying" {
		t.Fatalf("large change: %v %+v", err, team)
	}
	want(t, "not yet", w.roles(t, w.members[0]))
	n, err := w.st.ApplyRoleCollections(ctx)
	if err != nil || n != 1 {
		t.Fatalf("apply: %d %v", n, err)
	}
	for _, u := range w.members {
		want(t, "applied", w.roles(t, u), "devflow:viewer")
	}
	if got, _ := w.st.GetRoleCollection(ctx, w.sc, w.t.ID, team.ID); got.State != "ready" {
		t.Fatalf("state %s", got.State)
	}
	if n, err := w.st.ApplyRoleCollections(ctx); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	if err := w.st.DeleteRoleCollection(ctx, w.sc, w.t.ID, team.ID); err != nil {
		t.Fatal(err)
	}
	for _, u := range w.members {
		want(t, "deleted in batches", w.roles(t, u))
	}
}

// TestCollectionBackgroundByWork: a change that gives or takes many roles goes to the background although it reaches
// few people, and so does a small one on top of it.
func TestCollectionBackgroundByWork(t *testing.T) {
	defer func(n int) { store.CollectionWorkInRequest = n }(store.CollectionWorkInRequest)
	store.CollectionWorkInRequest = 5
	w := newCollectionWorld(t, 3)
	team := w.collection(t, "Team")
	for _, u := range w.members {
		w.assign(t, team, u)
	}
	change := func(state string, items ...store.RoleCollectionItem) {
		t.Helper()
		got, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, team.ID, store.RoleCollectionPatch{Items: &items}, 0)
		if err != nil || got.State != state {
			t.Fatalf("want %s: %v %+v", state, err, got)
		}
	}
	change("ready", item("devflow", "viewer")) // 3 people, 1 role
	want(t, "at once", w.roles(t, w.members[0]), "devflow:viewer")
	change("applying", item("devflow", "operator"), item("notes", "reader")) // 1 role less, 2 more
	want(t, "not yet", w.roles(t, w.members[0]), "devflow:viewer")
	change("applying", item("devflow", "operator")) // 1 role less, on top of what is left
	if n, err := w.st.ApplyRoleCollections(ctx); err != nil || n != 1 {
		t.Fatalf("apply: %d %v", n, err)
	}
	for _, u := range w.members {
		want(t, "applied", w.roles(t, u), "devflow:operator")
	}
	if got, _ := w.st.GetRoleCollection(ctx, w.sc, w.t.ID, team.ID); got.State != "ready" {
		t.Fatalf("state %s", got.State)
	}
}

// TestJoinGivesCollections: what a join path runs (work package B2): the named collections and those for everyone who
// joins become the person's, with the join's source.
func TestJoinGivesCollections(t *testing.T) {
	w := newCollectionWorld(t, 0)
	everyone := w.collection(t, "Everyone", item("notes", "reader"))
	onJoin := true
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, everyone.ID, store.RoleCollectionPatch{OnJoin: &onJoin}, 0); err != nil {
		t.Fatal(err)
	}
	named := w.collection(t, "Named", item("devflow", "operator"))
	w.collection(t, "Other", item("devflow", "admin"))
	u := user(t, w.st, "joiner@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, u, "member"); err != nil {
		t.Fatal(err)
	}
	if err := w.st.JoinForTest(ctx, w.t.ID, u, store.Join{Source: "invitation", Collections: []uuid.UUID{named.ID}}); err != nil {
		t.Fatal(err)
	}
	want(t, "joined", w.roles(t, u), "devflow:operator", "notes:reader")
	acc, err := w.st.GetMemberAccess(ctx, w.sc, w.t.ID, u)
	if err != nil || len(acc.Collections) != 2 {
		t.Fatalf("access %v %+v", err, acc)
	}
	list, _, _ := w.st.ListCollectionAssignments(ctx, w.sc, w.t.ID, named.ID, store.Page{})
	if len(list) != 1 || list[0].Source != "invitation" {
		t.Fatalf("assignment %+v", list)
	}
	// what invitations and sign-up links may name
	full := w.collection(t, "Full", item("notes", "editor"))
	if got, err := w.st.CheckJoinForTest(ctx, w.t.ID, []uuid.UUID{named.ID, full.ID}, []string{" named "}, false); err != nil ||
		len(got) != 1 || got[0] != named.ID {
		t.Fatalf("an invitation's collections: %v %v", got, err)
	}
	for _, tc := range []struct {
		ids    []uuid.UUID
		names  []string
		signup bool
	}{
		{[]uuid.UUID{full.ID}, nil, true},             // a sign-up link cannot give full access
		{[]uuid.UUID{uuid.New()}, nil, false},         // not the tenant's
		{[]uuid.UUID{named.ID, named.ID}, nil, false}, // twice
		{nil, []string{"nope"}, false},                // unknown name
	} {
		if _, err := w.st.CheckJoinForTest(ctx, w.t.ID, tc.ids, tc.names, tc.signup); !isInvalid(err) {
			t.Errorf("%+v: %v", tc, err)
		}
	}

	// after the change a join gives no default roles unless asked
	v := user(t, w.st, "plain@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, v, "member"); err != nil {
		t.Fatal(err)
	}
	for _, g := range mustGrants(t, w, v) {
		if err := w.st.RevokeGrant(ctx, w.sc, w.t.ID, g.ID); err != nil && !errors.Is(err, store.ErrConflict) {
			t.Fatal(err)
		}
	}
	if err := w.st.JoinForTest(ctx, w.t.ID, v, store.Join{Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	want(t, "plain join", w.roles(t, v), "notes:reader") // everyone who joins
	if err := w.st.JoinForTest(ctx, w.t.ID, v, store.Join{Source: "signup_link", Defaults: true,
		Named: map[string]bool{"notes": true}}); err != nil {
		t.Fatal(err)
	}
	want(t, "a link with grant_defaults", w.roles(t, v), "devflow:viewer", "notes:reader")
}

func mustGrants(t *testing.T, w collectionWorld, u uuid.UUID) []store.GrantListing {
	t.Helper()
	gs, _, err := w.st.ListGrants(ctx, w.sc, w.t.ID, store.GrantFilter{UserID: u}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	return gs
}

// TestAccessChange is the one-time change of an organisation made under the earlier access model (admins hold every
// app's owner role implicitly, every new member gets each app's default role): nobody loses access, pending
// invitations keep their promise, an organisation with a directory gets a collection for newcomers, owners are told,
// and from then on only owners hold roles without a grant. A second run changes nothing.
func TestAccessChange(t *testing.T) {
	st, pool := setup(t)
	op := store.Scope{Operator: true}
	for _, m := range []store.Manifest{devflow, notesApp} {
		if _, _, err := st.ApplyApp(ctx, op, m); err != nil {
			t.Fatal(err)
		}
	}
	owner := user(t, st, "owner@acme.test")
	acme := tenant(t, st, owner, "acme")
	testdb.BeforeAccessChange(t, pool, acme.ID)
	sc := store.Scope{UserID: owner}
	if _, err := st.EnableApp(ctx, sc, acme.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	// the earlier rules: a member gets the default role, an admin holds the owner role without a grant
	member := user(t, st, "member@acme.test")
	admin := user(t, st, "admin@acme.test")
	for u, role := range map[uuid.UUID]string{member: "member", admin: "admin"} {
		if _, err := st.AddMember(ctx, sc, acme.ID, u, role); err != nil {
			t.Fatal(err)
		}
	}
	// enabled after they joined: the admin holds its owner role, the member nothing in it
	if _, err := st.EnableApp(ctx, sc, acme.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	launcher := func(u uuid.UUID, role string) []string {
		t.Helper()
		items, err := st.Launcher(ctx, sc, acme.ID, u, role)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			for _, r := range it.Roles {
				out = append(out, it.App+":"+r)
			}
		}
		slices.Sort(out)
		return out
	}
	want(t, "admin before", launcher(admin, "admin"), "devflow:admin", "devflow:viewer", "notes:editor")
	want(t, "member before", launcher(member, "member"), "devflow:viewer")
	inv, err := st.CreateInvitation(ctx, sc, acme.ID, store.NewInvitation{Email: "new@acme.test", TenantRole: "member",
		AppRoles: []store.InvitedRole{{App: "devflow", Role: "operator"}}, InvitedBy: owner, Token: "t1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	adminInv, err := st.CreateInvitation(ctx, sc, acme.ID, store.NewInvitation{Email: "boss@acme.test",
		TenantRole: "admin", InvitedBy: owner, Token: "t2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// a second organisation, with a directory
	other := tenant(t, st, owner, "globex")
	testdb.BeforeAccessChange(t, pool, other.ID)
	if _, err := st.EnableApp(ctx, sc, other.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSCIMToken(ctx, sc, other.ID, "idp", []byte("hash-of-a-test-token"), "scim_abc", nil); err != nil {
		t.Fatal(err)
	}

	mails := 0
	mail := func(c store.AccessChange) store.Email {
		mails++
		return store.Email{Subject: "changed " + c.TenantName, Body: "review"}
	}
	n, err := st.ChangeAccessModel(ctx, mail, 10)
	if err != nil || n != 2 {
		t.Fatalf("change: %d %v", n, err)
	}

	// nobody lost access: the admin's roles are grants now, the member keeps the default role
	want(t, "admin after", launcher(admin, "admin"), "devflow:admin", "devflow:viewer", "notes:editor")
	want(t, "member after", launcher(member, "member"), "devflow:viewer")
	var got []string
	for _, g := range mustGrantsOf(t, st, sc, acme.ID, admin) {
		got = append(got, g.AppSlug+":"+g.Role+"="+g.EarlierRule)
	}
	slices.Sort(got)
	want(t, "admin's grants", got, "devflow:admin=admin", "devflow:viewer=default", "notes:editor=admin")
	// the review asks for each kind by itself
	for rule, expected := range map[string][]string{"admin": {"devflow:admin", "notes:editor"}, "default": {"devflow:viewer", "devflow:viewer"}} {
		gs, _, err := st.ListGrants(ctx, sc, acme.ID, store.GrantFilter{EarlierRule: rule}, store.Page{})
		if err != nil {
			t.Fatal(err)
		}
		got = nil
		for _, g := range gs {
			got = append(got, g.AppSlug+":"+g.Role)
		}
		want(t, "grants of the rule "+rule, got, expected...)
	}
	// the owner still holds roles without grants; a newly promoted admin does not
	want(t, "owner", launcher(owner, "owner"), "devflow:admin", "notes:editor")
	want(t, "promoted admin", launcher(member, "admin"), "devflow:viewer")

	// pending invitations name what they would have given
	invs, _, _, err := st.ListInvitations(ctx, sc, acme.ID, store.InvitationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range invs {
		var got []string
		for _, r := range i.AppRoles {
			got = append(got, r.App+":"+r.Role)
		}
		slices.Sort(got)
		switch i.ID {
		case inv.ID:
			want(t, "member's invitation", got, "devflow:operator", "notes:reader")
		case adminInv.ID:
			want(t, "admin's invitation", got, "devflow:admin", "devflow:viewer", "notes:editor", "notes:reader")
		}
	}

	// the organisation with a directory has a collection for newcomers; the other none
	cs, err := st.ListRoleCollections(ctx, sc, other.ID)
	if err != nil || len(cs) != 1 || !cs[0].OnJoin || !strings.HasPrefix(cs[0].Name, "New members (as before") ||
		len(cs[0].Items) != 1 || cs[0].Items[0].Role != "reader" {
		t.Fatalf("newcomers' collection: %v %+v", err, cs)
	}
	if cs, _ := st.ListRoleCollections(ctx, sc, acme.ID); len(cs) != 0 {
		t.Fatalf("acme collections: %+v", cs)
	}

	// what the owners see, and are told
	acc, err := st.GetTenantAccess(ctx, sc, acme.ID)
	if err != nil || acc.ChangedAt == nil || acc.AdminsGranted != 2 || acc.ToReview != 4 {
		// to review: the member's and the admin's default devflow viewer, and the admin's two owner roles
		t.Fatalf("tenant access: %v %+v", err, acc)
	}
	if mails != 2 {
		t.Fatalf("mails composed: %d", mails)
	}
	due, err := st.DueEmails(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, e := range due {
		if strings.HasPrefix(e.Subject, "changed ") && e.To == "owner@acme.test" {
			sent++
		}
	}
	if sent != 2 {
		t.Fatalf("mails to the owner: %d of %+v", sent, due)
	}
	events, err := st.ListAudit(ctx, sc.InTenant(acme.ID), store.AuditQuery{Tenant: &acme.ID, Action: "tenant.access.changed"})
	if err != nil || len(events) != 1 {
		t.Fatalf("audit: %v %d", err, len(events))
	}
	var data store.AccessChange
	if err := json.Unmarshal(events[0].Data, &data); err != nil || data.AdminsGranted != 2 || data.Admins != 1 ||
		data.InvitationsCompleted != 2 || data.ToReview != 2 {
		t.Fatalf("audit data: %v %s", err, events[0].Data)
	}

	// the review: revoking the member's default grant; a collection's grant is refused with the reason
	mg := mustGrantsOf(t, st, sc, acme.ID, member)
	if len(mg) != 1 || mg[0].EarlierRule != "default" {
		t.Fatalf("member's grants: %+v", mg)
	}
	res, err := st.RevokeGrants(ctx, sc, acme.ID, []uuid.UUID{mg[0].ID, uuid.New()})
	if err != nil || len(res.Revoked) != 1 || len(res.Refused) != 1 || res.Refused[0].Reason != "not-found" {
		t.Fatalf("revoke: %v %+v", err, res)
	}
	if acc, _ := st.GetTenantAccess(ctx, sc, acme.ID); acc.ToReview != 3 {
		t.Fatalf("to review after revoking: %+v", acc)
	}

	// a second run changes nothing
	if n, err := st.ChangeAccessModel(ctx, mail, 10); err != nil || n != 0 || mails != 2 {
		t.Fatalf("second run: %d %v mails=%d", n, err, mails)
	}
	if pending, err := st.AccessChangesPending(ctx); err != nil || pending != 0 {
		t.Fatalf("pending: %d %v", pending, err)
	}
}

// TestNewOrganisationFollowsNewRules: access through roles only holds from the moment an organisation exists, with no
// worker round: only owners have implicit access, a join gives no default role, and there is no change to run, record
// or mail.
func TestNewOrganisationFollowsNewRules(t *testing.T) {
	st, _ := setup(t)
	op := store.Scope{Operator: true}
	if _, _, err := st.ApplyApp(ctx, op, devflow); err != nil {
		t.Fatal(err)
	}
	owner := user(t, st, "owner@acme.test")
	sc := store.Scope{UserID: owner}
	own := tenant(t, st, owner, "acme")
	// every way a tenant is made: someone's own, an operator's for others (also a user import), and awaiting its owner
	forOthers, err := st.CreateTenant(ctx, op, store.NewTenant{Slug: "globex", Name: "Globex", Kind: "personal"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	awaiting, err := st.CreateTenantAwaitingOwner(ctx, op, store.NewTenant{Slug: "initech", Name: "Initech"},
		store.NewInvitation{Email: "first@initech.test", Token: "first"},
		func(store.Tenant, store.Invitation) store.Email { return store.Email{Subject: "invited", Body: "b"} })
	if err != nil {
		t.Fatal(err)
	}
	for _, tn := range []store.Tenant{own, forOthers, awaiting} {
		acc, err := st.GetTenantAccess(ctx, op, tn.ID)
		if err != nil || acc.ChangedAt == nil || acc.AdminsGranted != 0 || acc.ToReview != 0 {
			t.Fatalf("%s: access %v %+v", tn.Slug, err, acc)
		}
	}

	if _, err := st.EnableApp(ctx, sc, own.ID, "devflow"); err != nil {
		t.Fatal(err)
	}
	admin := user(t, st, "admin@acme.test")
	if _, err := st.AddMember(ctx, sc, own.ID, admin, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateInvitation(ctx, sc, own.ID, store.NewInvitation{Email: "new@acme.test", TenantRole: "admin",
		InvitedBy: owner, Token: "t1"}, nil); err != nil {
		t.Fatal(err)
	}
	invited := user(t, st, "new@acme.test")
	if _, _, err := st.AcceptInvitation(ctx, invited, "new@acme.test", true, "t1"); err != nil {
		t.Fatal(err)
	}
	for who, u := range map[string]uuid.UUID{"added admin": admin, "invited admin": invited} {
		if gs := mustGrantsOf(t, st, sc, own.ID, u); len(gs) != 0 {
			t.Fatalf("%s: grants %+v", who, gs)
		}
		items, err := st.Launcher(ctx, sc, own.ID, u, "admin")
		if err != nil || len(items) != 0 {
			t.Fatalf("%s: launcher %v %+v", who, err, items)
		}
	}
	items, err := st.Launcher(ctx, sc, own.ID, owner, "owner")
	if err != nil || len(items) != 1 || !slices.Equal(items[0].Roles, []string{"admin"}) {
		t.Fatalf("owner's launcher: %v %+v", err, items)
	}

	// the worker finds nothing to do: no mail, no audit record
	if n, err := st.AccessChangesPending(ctx); err != nil || n != 0 {
		t.Fatalf("pending: %d %v", n, err)
	}
	mail := func(c store.AccessChange) store.Email {
		t.Errorf("a mail about the change of %s", c.TenantName)
		return store.Email{Subject: "changed", Body: "b"}
	}
	if n, err := st.ChangeAccessModel(ctx, mail, 10); err != nil || n != 0 {
		t.Fatalf("change: %d %v", n, err)
	}
	for _, tn := range []store.Tenant{own, forOthers, awaiting} {
		events, err := st.ListAudit(ctx, op.InTenant(tn.ID), store.AuditQuery{Tenant: &tn.ID,
			Action: "tenant.access.changed"})
		if err != nil || len(events) != 0 {
			t.Fatalf("%s: audit %v %+v", tn.Slug, err, events)
		}
	}
}

func mustGrantsOf(t *testing.T, st *store.Store, sc store.Scope, tid, u uuid.UUID) []store.GrantListing {
	t.Helper()
	gs, _, err := st.ListGrants(ctx, sc, tid, store.GrantFilter{UserID: u}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	return gs
}

// TestAssignCollectionMany: several people in one transaction, everyone or no one; those who hold it already are left
// as they are; with all, every active member; for many the worker makes the grants.
func TestAssignCollectionMany(t *testing.T) {
	defer func(n int) { store.CollectionInRequest = n }(store.CollectionInRequest)
	store.CollectionInRequest = 3
	w := newCollectionWorld(t, 5)
	team := w.collection(t, "Team", item("devflow", "viewer"))
	many := func(all bool, users ...uuid.UUID) (store.CollectionAssigned, bool, error) {
		return w.st.AssignCollectionMany(ctx, w.sc, w.t.ID, team.ID, users, all)
	}
	stranger := user(t, w.st, "stranger@else.test")
	if _, _, err := many(false, w.members[0], stranger); err == nil {
		t.Fatal("someone who is no member was given a collection")
	}
	want(t, "nobody after a refusal", w.roles(t, w.members[0]))
	w.assign(t, team, w.members[0])
	got, applying, err := many(false, w.members[0], w.members[1], w.members[2], w.members[2])
	if err != nil || applying || got != (store.CollectionAssigned{Assigned: 2, Already: 1}) {
		t.Fatalf("three people: %+v %v %v", got, applying, err)
	}
	for _, u := range w.members[:3] {
		want(t, "given", w.roles(t, u), "devflow:viewer")
	}
	want(t, "not given", w.roles(t, w.members[3]))
	var events int
	if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action = 'role_collection.assigned'`).Scan(&events)
	}); err != nil || events != 2 {
		t.Fatalf("%d audit events, %v", events, err)
	}
	// deactivated: not among all members
	off := "deactivated"
	if _, err := w.st.UpdateMember(ctx, w.sc, w.t.ID, w.members[4], store.MemberPatch{Status: &off}); err != nil {
		t.Fatal(err)
	}
	store.CollectionInRequest = 1
	got, applying, err = many(true)
	if err != nil || !applying || got != (store.CollectionAssigned{Assigned: 2, Already: 3}) { // the owner and members[3]
		t.Fatalf("all: %+v %v %v", got, applying, err)
	}
	want(t, "not yet", w.roles(t, w.members[3]))
	if n, err := w.st.ApplyRoleCollections(ctx); err != nil || n != 1 {
		t.Fatalf("apply: %d %v", n, err)
	}
	want(t, "applied", w.roles(t, w.members[3]), "devflow:viewer")
	if got, applying, err = many(true); err != nil || applying || got != (store.CollectionAssigned{Already: 5}) {
		t.Fatalf("again: %+v %v %v", got, applying, err)
	}
}
