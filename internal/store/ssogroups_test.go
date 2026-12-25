// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
)

// takesGroups connects the organisation to an identity provider that must be used and sends groups.
func (w collectionWorld) takesGroups(t *testing.T, tid uuid.UUID, slug string) string {
	t.Helper()
	w.exec(t, `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
		VALUES ($1, $2, 'c', now(), 1)`, tid, slug+".test")
	w.exec(t, `INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, config, sso_only, version)
		VALUES ($1, $2, 'oidc', 'IdP', '{"groups_claim": "groups"}', true, 1)`, tid, "t-"+slug)
	return "t-" + slug
}

// row reads one row across organisations.
func (w collectionWorld) row(q string, args ...any) scanned { return scanned{w, q, args} }

type scanned struct {
	w    collectionWorld
	q    string
	args []any
}

func (r scanned) Scan(into ...any) error {
	return pgx.BeginFunc(ctx, r.w.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, r.q, r.args...).Scan(into...)
	})
}

func (w collectionWorld) signsIn(t *testing.T, alias string, u uuid.UUID, groups ...string) {
	t.Helper()
	if err := w.st.SetSignInGroups(ctx, alias, u, groups); err != nil {
		t.Fatal(err)
	}
}

func (w collectionWorld) mapGroup(t *testing.T, group, app, role string) store.SCIMGroupMapping {
	t.Helper()
	m, err := w.st.CreateSCIMGroupMapping(ctx, w.sc, w.t.ID, group, app, role)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// signInGroups is the person's rows in every organisation, with the transaction that wrote each.
func (w collectionWorld) signInGroups(t *testing.T, u uuid.UUID) (names []string, written string) {
	t.Helper()
	if err := w.row(`SELECT coalesce(array_agg(group_name ORDER BY group_name), '{}'),
		coalesce(string_agg(xmin::text, ',' ORDER BY group_name), '') FROM sso_group_member WHERE user_id = $1`, u).
		Scan(&names, &written); err != nil {
		t.Fatal(err)
	}
	return names, written
}

// lastChange is the newest sso.groups_changed event's data as text, and how many there are.
func (w collectionWorld) lastChange(t *testing.T) (n int, data string) {
	t.Helper()
	if err := w.row(`SELECT count(*), coalesce((array_agg(data::text ORDER BY seq DESC))[1], '')
		FROM audit_event WHERE tenant_id = $1 AND action = 'sso.groups_changed'`, w.t.ID).Scan(&n, &data); err != nil {
		t.Fatal(err)
	}
	return n, data
}

func (w collectionWorld) chainHead(t *testing.T) (seq int64) {
	t.Helper()
	if err := w.row(`SELECT seq FROM audit_chain WHERE chain = $1`, w.t.ID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

// TestSignInGroupsGiveMappedRole: the groups sent at sign-in give what they are mapped to and take it away again; a
// grant made by hand is not touched.
func TestSignInGroupsGiveMappedRole(t *testing.T) {
	w := newCollectionWorld(t, 2)
	ana, bo := w.members[0], w.members[1]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.mapGroup(t, "engineering", "notes", "editor")

	w.signsIn(t, alias, ana, "Engineering", "Everyone")
	want(t, "mapped", w.roles(t, ana), "notes:editor")
	if g := w.grant(t, ana, "notes", "editor"); g.Sources[0].Kind != "directory" || g.Sources[0].Group != "engineering" {
		t.Fatalf("not made by the group: %+v", g.Sources)
	}
	if n, data := w.lastChange(t); n != 1 || !strings.Contains(data, `"added": ["Engineering", "Everyone"]`) ||
		!strings.Contains(data, ana.String()) {
		t.Fatalf("audit: %d %s", n, data)
	}
	// a mapping made later reaches the people who already have the group
	m := w.mapGroup(t, "everyone", "devflow", "operator")
	want(t, "a new mapping", w.roles(t, ana), "devflow:operator", "notes:editor")
	if err := w.st.DeleteSCIMGroupMapping(ctx, w.sc, w.t.ID, m.ID); err != nil {
		t.Fatal(err)
	}
	want(t, "the mapping removed", w.roles(t, ana), "notes:editor")
	w.signsIn(t, alias, ana)
	want(t, "no groups", w.roles(t, ana))

	if _, err := w.st.CreateGrant(ctx, w.sc, w.t.ID, store.NewGrant{App: "notes", UserID: bo, Role: "editor"}); err != nil {
		t.Fatal(err)
	}
	w.signsIn(t, alias, bo, "engineering")
	want(t, "by hand and by group", w.roles(t, bo), "notes:editor")
	w.signsIn(t, alias, bo)
	want(t, "by hand", w.roles(t, bo), "notes:editor")
}

// TestSignInGroupsUnchangedWritesNothing: the usual sign-in, whatever the order and case of the names.
func TestSignInGroupsUnchangedWritesNothing(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.signsIn(t, alias, ana, "b", "A", "c")
	_, written := w.signInGroups(t, ana)
	head := w.chainHead(t)
	w.signsIn(t, alias, ana, "C", "a", "B", " b ", "")
	if _, again := w.signInGroups(t, ana); again != written || w.chainHead(t) != head {
		t.Fatalf("rows %s then %s, audit %d then %d", written, again, head, w.chainHead(t))
	}
}

// TestSignInGroupsOnlyInTheConnectionsOrganisation: groups count where their identity provider is connected, for
// active members, and a removed member leaves none behind.
func TestSignInGroupsOnlyInTheConnectionsOrganisation(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.mapGroup(t, "engineering", "notes", "editor")
	other := w
	other.t = tenant(t, w.st, w.owner, "globex")
	globex := w.takesGroups(t, other.t.ID, "globex")
	if _, err := w.st.EnableApp(ctx, w.sc, other.t.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	other.mapGroup(t, "engineering", "notes", "editor")
	w.signsIn(t, globex, ana, "engineering") // not a member there
	if names, _ := w.signInGroups(t, ana); len(names) != 0 {
		t.Fatalf("recorded for a stranger: %v", names)
	}
	w.signsIn(t, "t-nobody", ana, "engineering")
	if _, err := w.st.AddMember(ctx, w.sc, other.t.ID, ana, "member"); err != nil {
		t.Fatal(err)
	}
	w.signsIn(t, alias, ana, "engineering")
	want(t, "acme", w.roles(t, ana), "notes:editor")
	want(t, "globex", other.roles(t, ana))

	if err := w.st.RemoveMember(ctx, w.sc, w.t.ID, ana); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.AddMember(ctx, w.sc, w.t.ID, ana, "member"); err != nil {
		t.Fatal(err)
	}
	want(t, "removed and added again, before the next sign-in", w.roles(t, ana))
	// deactivated: nothing is recorded; reactivated: what was there counts again
	w.signsIn(t, alias, ana, "engineering")
	for _, status := range []string{"deactivated", "active"} {
		if _, err := w.st.UpdateMember(ctx, w.sc, w.t.ID, ana, store.MemberPatch{Status: &status}); err != nil {
			t.Fatal(err)
		}
	}
	want(t, "reactivated", w.roles(t, ana), "notes:editor")
}

// TestSignInGroupsNeedRequiredSSO: without the requirement, and without a claim, nothing counts.
func TestSignInGroupsNeedRequiredSSO(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.mapGroup(t, "engineering", "notes", "editor")
	w.signsIn(t, alias, ana, "engineering")
	off := false
	if _, err := w.st.SetSSOSwitches(ctx, w.sc, w.t.ID, store.SSOSwitches{SSOOnly: &off}, 0); err != store.ErrGroupsClaimSet {
		t.Fatalf("the requirement turned off while groups are taken: %v", err)
	}
	w.exec(t, `UPDATE tenant_sso SET sso_only = false`)
	w.signsIn(t, alias, ana, "engineering")
	want(t, "not required", w.roles(t, ana))
	if _, err := w.st.UpdateSSO(ctx, w.sc, w.t.ID, store.SSOUpdate{DisplayName: "IdP",
		Config: map[string]string{"groups_claim": "groups"}}, 0, "sso.updated"); err != store.ErrSSONotRequired {
		t.Fatalf("a claim without the requirement: %v", err)
	}
	w.exec(t, `UPDATE tenant_sso SET sso_only = true, config = '{}'`)
	w.signsIn(t, alias, ana, "engineering")
	want(t, "no claim", w.roles(t, ana))
}

// TestSignInGroupsEndWithAnotherWayIn: someone whose address left the organisation's domains signs in without its
// identity provider, which then no longer vouches for their groups. Its owners' break-glass sign-in keeps them.
func TestSignInGroupsEndWithAnotherWayIn(t *testing.T) {
	w := newCollectionWorld(t, 2)
	ana, bo := w.members[0], w.members[1]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.mapGroup(t, "engineering", "notes", "editor")
	for _, u := range []uuid.UUID{ana, bo, w.owner} {
		w.signsIn(t, alias, u, "engineering")
	}
	if _, err := w.st.SignInPolicy(ctx, ana, "ana@acme.test", store.SignInPassword); err == nil {
		t.Fatal("single sign-on is not required")
	}
	want(t, "a refused sign-in", w.roles(t, ana), "notes:editor")
	if _, err := w.st.SignInPolicy(ctx, w.owner, "owner@acme.test", store.SignInPassword); err != nil {
		t.Fatal(err)
	}
	if names, _ := w.signInGroups(t, w.owner); len(names) != 1 {
		t.Fatalf("break-glass took the owner's groups: %v", names)
	}
	if _, err := w.st.SignInPolicy(ctx, ana, "ana@elsewhere.test", store.SignInPassword); err != nil {
		t.Fatal(err)
	}
	want(t, "signed in with a password", w.roles(t, ana))
	if n, data := w.lastChange(t); n != 4 || !strings.Contains(data, `"removed": ["engineering"]`) {
		t.Fatalf("audit: %d %s", n, data)
	}

	// the same through another organisation's identity provider
	other := tenant(t, w.st, w.owner, "globex")
	globex := w.takesGroups(t, other.ID, "globex")
	res, err := w.st.SSOLogin(ctx, globex, store.UserProfile{ID: bo, Email: "bo@globex.test"})
	if err != nil || !res.Groups {
		t.Fatalf("sign-in: %+v %v", res, err)
	}
	want(t, "signed in elsewhere", w.roles(t, bo))
}

// TestSignInGroupsYieldToSCIM: while the organisation has a live SCIM token its directory says who is in what.
func TestSignInGroupsYieldToSCIM(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.mapGroup(t, "engineering", "notes", "editor")
	w.mapGroup(t, "ops", "devflow", "operator")
	w.signsIn(t, alias, ana, "engineering")
	if err := w.st.ProvisionForTest(ctx, w.t.ID, ana); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: w.t.ID, DisplayName: "Ops",
		Members: []store.SCIMRef{{ID: ana}}}); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `INSERT INTO scim_token (id, tenant_id, name, hash, prefix) VALUES (gen_random_uuid(), $1, 'n', '\x01', 'p')`, w.t.ID)
	want(t, "before the next sign-in", w.roles(t, ana), "devflow:operator", "notes:editor")
	w.signsIn(t, alias, ana, "engineering")
	want(t, "with SCIM", w.roles(t, ana), "devflow:operator")
	if names, _ := w.signInGroups(t, ana); len(names) != 0 {
		t.Fatalf("kept: %v", names)
	}
	w.exec(t, `UPDATE scim_token SET expires_at = now() - interval '1 minute'`)
	w.signsIn(t, alias, ana, "engineering")
	want(t, "the token expired", w.roles(t, ana), "devflow:operator", "notes:editor")
}

// TestSignInGroupsLimits: at most 200 groups a person, and no name that is no name.
func TestSignInGroupsLimits(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.signsIn(t, alias, ana, strings.Repeat("é", 300), "two\nlines", "\x00", "  ", strings.Repeat("é", 255), "ok")
	names, _ := w.signInGroups(t, ana)
	slices.Sort(names) // the database's own order depends on its locale
	if !slices.Equal(names, []string{"ok", strings.Repeat("é", 255)}) {
		t.Fatalf("kept: %v", names)
	}
	var many []string
	for i := range 250 {
		many = append(many, fmt.Sprintf("g%03d", i))
	}
	w.signsIn(t, alias, ana, many...)
	names, _ = w.signInGroups(t, ana)
	n, data := w.lastChange(t)
	if len(names) != 200 || names[199] != "g199" || n != 2 || !strings.Contains(data, `"truncated": true`) ||
		!strings.Contains(data, `"added_count": 200`) || !strings.Contains(data, `"g019"`) || strings.Contains(data, `"g020"`) {
		t.Fatalf("%d names, %d events, %s", len(names), n, data)
	}
}

// TestSignInGroupsCollections: a role collection given to a group reaches people through their sign-in, and the pages
// name the group.
func TestSignInGroupsCollections(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	c := w.collection(t, "Engineering", item("devflow", "operator"), item("notes", "reader"))
	if _, _, err := w.st.AssignRoleCollection(ctx, w.sc, w.t.ID, c.ID, uuid.Nil, "engineering", "manual"); err != nil {
		t.Fatal(err)
	}
	w.signsIn(t, alias, ana, "Engineering")
	want(t, "through the group", w.roles(t, ana), "devflow:operator", "notes:reader")
	access, err := w.st.GetMemberAccess(ctx, w.sc, w.t.ID, ana)
	if err != nil || len(access.Collections) != 1 || !slices.Equal(access.Collections[0].Groups, []string{"engineering"}) {
		t.Fatalf("access: %v %+v", err, access.Collections)
	}
	list, _, err := w.st.ListCollectionAssignments(ctx, w.sc, w.t.ID, c.ID, store.Page{})
	if err != nil || len(list) != 2 || !list[0].ThroughGroup || *list[0].UserID != ana {
		t.Fatalf("assignments: %v %+v", err, list)
	}
	w.mapGroup(t, "engineering", "notes", "reader")
	if err := w.st.DeleteRoleCollection(ctx, w.sc, w.t.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	want(t, "the mapping keeps its role", w.roles(t, ana), "notes:reader")
	w.signsIn(t, alias, ana)
	want(t, "no groups", w.roles(t, ana))
}

// TestSignInGroupsOfAnAppEnabledLater: enabling an app gives its mapped roles to those who have the group.
func TestSignInGroupsOfAnAppEnabledLater(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	alias := w.takesGroups(t, w.t.ID, "acme")
	w.exec(t, `UPDATE tenant_app SET status = 'disabled' WHERE app_id = (SELECT id FROM app WHERE slug = 'notes')`)
	w.mapGroup(t, "engineering", "notes", "editor")
	w.signsIn(t, alias, ana, "engineering")
	want(t, "not enabled", w.roles(t, ana))
	if _, err := w.st.EnableApp(ctx, w.sc, w.t.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	want(t, "enabled", w.roles(t, ana), "notes:editor")
}

// TestRemovingTheClaimTakesTheRolesAway: at once, for everyone, and so does removing the connection.
func TestRemovingTheClaimTakesTheRolesAway(t *testing.T) {
	for _, how := range []string{"claim", "connection"} {
		t.Run(how, func(t *testing.T) {
			w := newCollectionWorld(t, 2)
			alias := w.takesGroups(t, w.t.ID, "acme")
			w.mapGroup(t, "engineering", "notes", "editor")
			w.signsIn(t, alias, w.members[0], "engineering", "x")
			w.signsIn(t, alias, w.members[1], "Engineering")
			got, err := w.st.SignInGroups(ctx, w.sc, w.t.ID)
			if err != nil || got.People != 2 || got.More || len(got.Groups) != 2 || got.Groups[0].People != 2 ||
				!strings.EqualFold(got.Groups[0].Name, "engineering") || got.Groups[1] != (store.SignInGroup{Name: "x", People: 1}) {
				t.Fatalf("what arrived: %v %+v", err, got)
			}
			if how == "claim" {
				_, err = w.st.UpdateSSO(ctx, w.sc, w.t.ID, store.SSOUpdate{DisplayName: "IdP", Config: map[string]string{}}, 0, "sso.updated")
			} else {
				err = w.st.DeleteSSO(ctx, w.sc, w.t.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range w.members {
				want(t, "after", w.roles(t, u))
				if names, _ := w.signInGroups(t, u); len(names) != 0 {
					t.Fatalf("left: %v", names)
				}
			}
		})
	}
}

// TestErasedPersonLeavesNoSignInGroups: an erased account's groups go with it, whether or not SCIM knew the person.
func TestErasedPersonLeavesNoSignInGroups(t *testing.T) {
	w := newCollectionWorld(t, 1)
	ana := w.members[0]
	w.signsIn(t, w.takesGroups(t, w.t.ID, "acme"), ana, "engineering")
	// a leftover of an organisation they are in no longer, which the memberships' end would not reach
	other := tenant(t, w.st, w.owner, "globex")
	w.exec(t, `INSERT INTO sso_group_member VALUES ($1, $2, 'old')`, other.ID, ana)
	if err := w.st.DeleteUser(ctx, store.Scope{Operator: true}, ana); err != nil {
		t.Fatal(err)
	}
	if names, _ := w.signInGroups(t, ana); len(names) != 0 {
		t.Fatalf("left: %v", names)
	}
}
