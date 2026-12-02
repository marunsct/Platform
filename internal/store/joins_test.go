// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// Joins after the change to access only through roles (docs/review/2026-11-30-portals-roles-linking.md §2.2, §2.3,
// work package B2): every way of joining gives the collections "everyone who joins" and those it names, and no app's
// default role, unless a sign-up link was made to give them.

// sources lists the sources of the person's assignments of the collection.
func assignmentSources(t *testing.T, w collectionWorld, c store.RoleCollection, u uuid.UUID) []string {
	t.Helper()
	list, _, err := w.st.ListCollectionAssignments(ctx, w.sc, w.t.ID, c.ID, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range list {
		if a.UserID != nil && *a.UserID == u {
			out = append(out, a.Source)
		}
	}
	return out
}

func (w collectionWorld) signupLink(t *testing.T, label string, defaults bool, collections ...uuid.UUID) (string, error) {
	t.Helper()
	code := "code-" + label
	_, err := w.st.CreateSignupLink(ctx, w.sc, w.t.ID, store.NewSignupLink{ID: ids.New(), Label: label,
		Collections: collections, GrantDefaults: defaults, CreatedBy: w.owner, Code: code, SealedCode: []byte("sealed")})
	return code, err
}

func (w collectionWorld) joinByLink(t *testing.T, code, email string) uuid.UUID {
	t.Helper()
	u := user(t, w.st, email)
	got, err := w.st.JoinBySignupLink(ctx, store.Joiner{ID: u, Email: email, EmailVerified: true}, code, false)
	if err != nil || !got.Joined {
		t.Fatalf("join by %s: %v %+v", code, err, got)
	}
	return u
}

// TestEveryJoinPath: adding a member, an invitation (by id and by name), a sign-up link, SCIM provisioning and a
// first sign-in through single sign-on.
func TestEveryJoinPath(t *testing.T) {
	w := newCollectionWorld(t, 0)
	testdb.BeforeAccessChange(t, w.pool, w.t.ID)

	// before the organisation's change every join keeps the earlier rule, but a link made without grant_defaults never
	// gave the default roles and still does not
	plain, err := w.signupLink(t, "plain", false)
	if err != nil {
		t.Fatal(err)
	}
	want(t, "a link without grant_defaults, before the change", w.roles(t, w.joinByLink(t, plain, "p@acme.test")))
	withDefaults, err := w.signupLink(t, "defaults", true)
	if err != nil {
		t.Fatal(err)
	}
	want(t, "a link with grant_defaults, before the change", w.roles(t, w.joinByLink(t, withDefaults, "d@acme.test")),
		"devflow:viewer", "notes:reader")
	early := user(t, w.st, "early@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, early, "member"); err != nil {
		t.Fatal(err)
	}
	want(t, "added before the change", w.roles(t, early), "devflow:viewer", "notes:reader")

	if _, err := w.st.ChangeAccessModel(ctx, nil, 10); err != nil {
		t.Fatal(err)
	}
	everyone := w.collection(t, "Everyone", item("notes", "reader"))
	onJoin := true
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, everyone.ID, store.RoleCollectionPatch{OnJoin: &onJoin},
		0); err != nil {
		t.Fatal(err)
	}
	analysts := w.collection(t, "Analysts", item("devflow", "operator"))
	full := w.collection(t, "Full", item("notes", "editor"))

	// added by hand: everyone who joins, no default role
	added := user(t, w.st, "added@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, added, "member"); err != nil {
		t.Fatal(err)
	}
	want(t, "added", w.roles(t, added), "notes:reader")
	want(t, "added: source", assignmentSources(t, w, everyone, added), "manual")

	// an invitation names collections by id, or by name (the CSV column); a full collection is fine for it
	invite := func(email string, in store.NewInvitation) store.Invitation {
		t.Helper()
		in.Email, in.InvitedBy, in.Token = email, w.owner, "token-"+email
		inv, err := w.st.CreateInvitation(ctx, w.sc, w.t.ID, in, nil)
		if err != nil {
			t.Fatalf("invite %s: %v", email, err)
		}
		return inv
	}
	inv := invite("ivy@acme.test", store.NewInvitation{Collections: []uuid.UUID{analysts.ID, full.ID}})
	if len(inv.Collections) != 2 {
		t.Fatalf("invitation's collections: %v", inv.Collections)
	}
	byName := invite("nat@acme.test", store.NewInvitation{CollectionNames: []string{" ANALYSTS "}})
	if len(byName.Collections) != 1 || byName.Collections[0] != analysts.ID {
		t.Fatalf("collections by name: %v", byName.Collections)
	}
	for _, bad := range []store.NewInvitation{
		{CollectionNames: []string{"nope"}},
		{Collections: []uuid.UUID{uuid.New()}},
		{Collections: []uuid.UUID{analysts.ID, analysts.ID}},
	} {
		bad.Email, bad.Token = "bad@acme.test", "bad"
		if _, err := w.st.CreateInvitation(ctx, w.sc, w.t.ID, bad, nil); !isInvalid(err) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	ivy := user(t, w.st, "ivy@acme.test")
	accepted, _, err := w.st.AcceptInvitation(ctx, ivy, "ivy@acme.test", true, "token-ivy@acme.test")
	if err != nil || accepted.State != "accepted" {
		t.Fatalf("accept: %v %+v", err, accepted)
	}
	want(t, "invited", w.roles(t, ivy), "devflow:operator", "notes:editor", "notes:reader")
	want(t, "invited: source", assignmentSources(t, w, analysts, ivy), "invitation")
	// a member already (added after the invitation was sent) gets what it names, not "everyone who joins" again
	nat := user(t, w.st, "nat@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, nat, "member"); err != nil {
		t.Fatal(err)
	}
	if acc, err := w.st.GetMemberAccess(ctx, w.sc, w.t.ID, nat); err != nil || len(acc.Collections) != 1 ||
		acc.Collections[0].AssignmentID == nil {
		t.Fatalf("nat's access: %v %+v", err, acc)
	} else if _, err := w.st.UnassignRoleCollection(ctx, w.sc, w.t.ID, everyone.ID, *acc.Collections[0].AssignmentID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.st.AcceptInvitation(ctx, nat, "nat@acme.test", true, "token-nat@acme.test"); err != nil {
		t.Fatal(err)
	}
	want(t, "a member accepts", w.roles(t, nat), "devflow:operator")

	// a sign-up link: its collections, never a full one, and no default role unless made with grant_defaults
	if _, err := w.signupLink(t, "full", false, full.ID); !isInvalid(err) {
		t.Fatalf("a link with a full collection: %v", err)
	}
	code, err := w.signupLink(t, "analysts", false, analysts.ID)
	if err != nil {
		t.Fatal(err)
	}
	links, _, err := w.st.ListSignupLinks(ctx, w.sc, w.t.ID, store.Page{})
	if err != nil || len(links) == 0 || len(links[0].Collections) != 1 || links[0].Collections[0] != analysts.ID {
		t.Fatalf("the link's collections: %v %+v", err, links)
	}
	// the collection a usable link names cannot be made full meanwhile (B1), nor deleted
	items := []store.RoleCollectionItem{item("devflow", "operator"), item("notes", "editor")}
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, analysts.ID, store.RoleCollectionPatch{Items: &items},
		0); !isInvalid(err) {
		t.Fatalf("making a linked collection full: %v", err)
	}
	if err := w.st.DeleteRoleCollection(ctx, w.sc, w.t.ID, analysts.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("deleting a linked collection: %v", err)
	}
	lou := w.joinByLink(t, code, "lou@acme.test")
	want(t, "joined by link", w.roles(t, lou), "devflow:operator", "notes:reader")
	want(t, "joined by link: source", assignmentSources(t, w, analysts, lou), "signup_link")
	want(t, "a link with grant_defaults, after", w.roles(t, w.joinByLink(t, withDefaults, "d2@acme.test")),
		"devflow:viewer", "notes:reader")

	// SCIM provisioning and single sign-on: everyone who joins, from the directory
	sam := user(t, w.st, "sam@acme.test")
	if _, err := w.st.ProvisionSCIMUser(ctx, store.SCIMUser{TenantID: w.t.ID, UserID: sam, UserName: "sam@acme.test",
		Active: true, Email: "sam@acme.test"}); err != nil {
		t.Fatal(err)
	}
	want(t, "provisioned", w.roles(t, sam), "notes:reader")
	want(t, "provisioned: source", assignmentSources(t, w, everyone, sam), "directory")
	if err := w.st.SSOForTest(ctx, w.t.ID, "t-acme", "acme.test"); err != nil {
		t.Fatal(err)
	}
	sso := ids.New()
	res, err := w.st.SSOLogin(ctx, "t-acme", store.UserProfile{ID: sso, Email: "sso@acme.test", DisplayName: "S"})
	if err != nil || !res.Joined {
		t.Fatalf("sso join: %v %+v", err, res)
	}
	want(t, "signed in through the identity provider", w.roles(t, sso), "notes:reader")
	want(t, "sso: source", assignmentSources(t, w, everyone, sso), "directory")
	if res, err := w.st.SSOLogin(ctx, "t-acme", store.UserProfile{ID: sso, Email: "sso@acme.test"}); err != nil || res.Joined {
		t.Fatalf("a second sign-in: %v %+v", err, res)
	}

	// without a collection for everyone who joins, a plain join gives nothing at all
	off := false
	if _, err := w.st.UpdateRoleCollection(ctx, w.sc, w.t.ID, everyone.ID, store.RoleCollectionPatch{OnJoin: &off},
		0); err != nil {
		t.Fatal(err)
	}
	nobody := user(t, w.st, "nobody@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, nobody, "member"); err != nil {
		t.Fatal(err)
	}
	want(t, "a plain join", w.roles(t, nobody))
	want(t, "plain link", w.roles(t, w.joinByLink(t, plain, "p2@acme.test")))
}

// TestImportGivesCollections: a user import names collections (GiveRoleCollections), once, by name.
func TestImportGivesCollections(t *testing.T) {
	w := newCollectionWorld(t, 1)
	m := w.members[0]
	analysts := w.collection(t, "Analysts", item("devflow", "operator"))
	if err := w.st.GiveRoleCollections(ctx, store.Scope{Operator: true}, w.t.ID, m, []string{"nope"}); !isInvalid(err) {
		t.Fatalf("unknown name: %v", err)
	}
	for range 2 { // a rerun changes nothing
		if err := w.st.GiveRoleCollections(ctx, store.Scope{Operator: true}, w.t.ID, m, []string{"analysts"}); err != nil {
			t.Fatal(err)
		}
	}
	want(t, "imported", w.roles(t, m), "devflow:operator")
	want(t, "imported: source", assignmentSources(t, w, analysts, m), "manual")
	if err := w.st.GiveRoleCollections(ctx, store.Scope{Operator: true}, w.t.ID, user(t, w.st, "x@acme.test"),
		[]string{"analysts"}); !isInvalid(err) {
		t.Fatalf("not a member: %v", err)
	}
}

// TestWorkspaceReactivationGivesCollections: no grant is made in an archived workspace; making it active again gives
// the roles collections name in it.
func TestWorkspaceReactivationGivesCollections(t *testing.T) {
	w := newCollectionWorld(t, 1)
	m := w.members[0]
	ws, err := w.st.CreateWorkspace(ctx, w.sc, w.t.ID, "Research")
	if err != nil {
		t.Fatal(err)
	}
	research := w.collection(t, "Research", store.RoleCollectionItem{App: "devflow", Role: "operator", WorkspaceID: &ws.ID},
		item("notes", "reader"))
	archived, active := "archived", "active"
	if _, err := w.st.UpdateWorkspace(ctx, w.sc, w.t.ID, ws.ID, store.WorkspacePatch{Status: &archived}); err != nil {
		t.Fatal(err)
	}
	w.assign(t, research, m)
	want(t, "archived", w.roles(t, m), "notes:reader")
	if _, err := w.st.UpdateWorkspace(ctx, w.sc, w.t.ID, ws.ID, store.WorkspacePatch{Status: &active}); err != nil {
		t.Fatal(err)
	}
	want(t, "active again", w.roles(t, m), "devflow:operator@ws", "notes:reader")
}

// TestKeepTenantAccess: "Keep all" on the review sets reviewed_at and empties to_review; refused before the change;
// again changes nothing.
func TestKeepTenantAccess(t *testing.T) {
	w := newCollectionWorld(t, 0)
	testdb.BeforeAccessChange(t, w.pool, w.t.ID)
	early := user(t, w.st, "early@acme.test")
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, early, "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.KeepTenantAccess(ctx, w.sc, w.t.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("before the change: %v", err)
	}
	if _, err := w.st.ChangeAccessModel(ctx, nil, 10); err != nil {
		t.Fatal(err)
	}
	before, err := w.st.GetTenantAccess(ctx, w.sc, w.t.ID)
	if err != nil || before.ToReview != 2 || before.ReviewedAt != nil {
		t.Fatalf("to review: %v %+v", err, before)
	}
	kept, err := w.st.KeepTenantAccess(ctx, w.sc, w.t.ID)
	if err != nil || kept.ToReview != 0 || kept.ReviewedAt == nil || kept.ChangedAt == nil {
		t.Fatalf("kept: %v %+v", err, kept)
	}
	again, err := w.st.KeepTenantAccess(ctx, w.sc, w.t.ID)
	if err != nil || !again.ReviewedAt.Equal(*kept.ReviewedAt) {
		t.Fatalf("again: %v %+v", err, again)
	}
	if gs := mustGrants(t, w, early); len(gs) != 2 || gs[0].EarlierRule != "default" {
		t.Fatalf("the grants stay, as they were listed: %+v", gs)
	}
}
