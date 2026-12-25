// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

func namesOf(t *testing.T, page map[string]any, kind string) map[string]any {
	t.Helper()
	names, ok := page["names"].(map[string]any)
	if !ok {
		t.Fatalf("the page has no names: %v", page["names"])
	}
	out, _ := names[kind].(map[string]any)
	return out
}

func TestAuditNamesResolve(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	ana := client{t: t, srv: srv, user: ids.New(), name: "Ana Ito"}
	ben := client{t: t, srv: srv, user: ids.New(), name: "Ben Okoro"}
	ben.must(http.StatusOK, "GET", "/v1/me", nil)
	acme := ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + acme
	ana.must(http.StatusOK, "PUT", base+"/apps/devflow", nil)
	ana.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": ben.user, "tenant_role": "member"})
	ws := ana.must(http.StatusCreated, "POST", base+"/workspaces", map[string]any{"name": "Legal"})["id"].(string)
	ana.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": "devflow", "user_id": ben.user, "role": "operator", "workspace_id": ws})
	col := ana.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Editors",
		"items": []map[string]any{{"app": "devflow", "role": "operator"}}})["id"].(string)

	page := ana.must(http.StatusOK, "GET", base+"/audit?include=names", nil)
	for kind, want := range map[string]map[string]string{
		"users": {ana.user.String(): "Ana Ito", ben.user.String(): "Ben Okoro"}, "apps": {"devflow": "DevFlow"},
		"workspaces": {ws: "Legal"}, "collections": {col: "Editors"},
	} {
		for id, name := range want {
			if got := namesOf(t, page, kind)[id]; got != name {
				t.Errorf("%s %s is called %v, want %s", kind, id, got, name)
			}
		}
	}
	if _, ok := page["names"].(map[string]any)["tenants"]; ok {
		t.Error("an organisation's log names organisations")
	}
	// the installation's log names people and organisations
	page = op.must(http.StatusOK, "GET", "/admin/v1/audit?include=names&limit=1000", nil)
	if got := namesOf(t, page, "users")[ben.user.String()]; got != "Ben Okoro" {
		t.Errorf("the installation's log calls Ben %v", got)
	}
	if got := namesOf(t, page, "tenants")[acme]; got != "Acme" {
		t.Errorf("the installation's log calls Acme %v", got)
	}
	// an operator token reads no accounts, so it gets no people's names
	tok := op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "siem", "scopes": []string{"audit:read"}})
	req, _ := http.NewRequest("GET", srv.URL+"/admin/v1/audit?include=names&limit=1000", nil)
	req.Header.Set("Authorization", "Bearer "+tok["secret"].(string))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var byToken map[string]any
	if err := json.NewDecoder(res.Body).Decode(&byToken); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("with a token: %d %v", res.StatusCode, err)
	}
	if got := namesOf(t, byToken, "users"); len(got) != 0 {
		t.Errorf("a token got people's names: %v", got)
	}
	if got := namesOf(t, byToken, "tenants")[acme]; got != "Acme" {
		t.Errorf("a token calls Acme %v", got)
	}
	ana.must(http.StatusBadRequest, "GET", base+"/audit?include=people", nil)
}

// TestAuditNamesStayInsideTheOrganisation: whatever ids an event holds, only this organisation's own are named, also
// for a reader who belongs to the other organisation too.
func TestAuditNamesStayInsideTheOrganisation(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	ana := client{t: t, srv: srv, user: ids.New(), name: "Ana Ito"}
	mia := client{t: t, srv: srv, user: ids.New(), name: "Mia Chen"}
	mia.must(http.StatusOK, "GET", "/v1/me", nil)
	acme := ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	globex := ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	theirs := "/v1/tenants/" + globex
	ana.asOperator().must(http.StatusCreated, "POST", theirs+"/members", map[string]any{"user_id": mia.user, "tenant_role": "member"})
	ana.must(http.StatusOK, "PUT", theirs+"/apps/devflow", nil)
	ws := ana.must(http.StatusCreated, "POST", theirs+"/workspaces", map[string]any{"name": "Merger"})["id"].(string)
	col := ana.must(http.StatusCreated, "POST", theirs+"/role-collections", map[string]any{"name": "Secret project",
		"items": []map[string]any{{"app": "devflow", "role": "operator"}}})["id"].(string)
	agent := ids.New().String()
	execAsOperator(t, pool, `INSERT INTO app_user (id, kind, status, version) VALUES ($1, 'agent', 'active', 1)`, agent)
	execAsOperator(t, pool, `INSERT INTO agent (id, tenant_id, kind, name, client_id, client_uuid, status, version)
		VALUES ($1, $2, 'agent', 'Spy bot', 'agent-spy', 'c', 'active', 1)`, agent, globex)

	aid := uuid.MustParse(acme)
	acting := store.WithActor(ctx, store.Actor{Kind: "agent", ID: uuid.MustParse(agent), OnBehalfOf: mia.user})
	if err := st.RecordAudit(acting, store.Scope{}, aid, "grant.added", strings.Join([]string{"tenants", globex, "members",
		mia.user.String(), "workspaces", ws, "role-collections", col, "apps", "devflow"}, "/"),
		map[string]any{"user_id": mia.user, "subject_id": mia.user, "owner_id": mia.user, "person_id": mia.user, "for": mia.user,
			"agent_id": agent, "workspace_id": ws, "collection_id": col, "app": "devflow"}); err != nil {
		t.Fatal(err)
	}
	status, _, body := ana.raw("GET", "/v1/tenants/"+acme+"/audit?include=names&action=grant.added", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"names"`) || !strings.Contains(string(body), mia.user.String()) {
		t.Fatalf("list: %d %s", status, body)
	}
	for _, name := range []string{"Mia", emailOf(mia), "Globex", "Merger", "Secret project", "Spy bot", "DevFlow"} {
		if strings.Contains(string(body), name) {
			t.Errorf("Acme's log shows Globex's %s: %s", name, body)
		}
	}

	// it is the scope that keeps them apart: the same events name everything to who may see all of it
	events, err := st.ListAudit(ctx, store.Scope{UserID: ana.user}.InTenant(aid), store.AuditQuery{Tenant: &aid, Action: "grant.added"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := st.AuditNames(ctx, store.Scope{Operator: true}, events, true)
	if err != nil {
		t.Fatal(err)
	}
	want := store.AuditNames{Users: map[string]string{mia.user.String(): "Mia Chen"}, Agents: map[string]string{agent: "Spy bot"},
		Apps: map[string]string{"devflow": "DevFlow"}, Workspaces: map[string]string{ws: "Merger"},
		Collections: map[string]string{col: "Secret project"}, Tenants: map[string]string{globex: "Globex"}}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("in operator scope: %+v, want %+v", all, want)
	}
}

// TestAuditNamesOfPeopleWhoLeft: someone who left is named as the organisation knew them, not by what they changed
// since; an erased person by their pseudonym.
func TestAuditNamesOfPeopleWhoLeft(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	ana := client{t: t, srv: srv, user: ids.New(), name: "Ana Ito"}
	ben := client{t: t, srv: srv, user: ids.New(), name: "Ben Okoro"}
	mia := client{t: t, srv: srv, user: ids.New(), name: "Mia Chen"}
	acme := ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + acme
	for _, c := range []client{ben, mia} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		ana.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": c.user, "tenant_role": "member"})
	}
	called := func(c client) any {
		return namesOf(t, ana.must(http.StatusOK, "GET", base+"/audit?include=names", nil), "users")[c.user.String()]
	}
	ana.must(http.StatusNoContent, "DELETE", base+"/members/"+ben.user.String(), nil)
	if got := called(ben); got != "Ben Okoro" {
		t.Errorf("Ben, who left, is called %v", got)
	}
	ben.name = "Ben Newname"
	ben.must(http.StatusOK, "GET", "/v1/me", nil)
	if got := called(ben); got != nil {
		t.Errorf("the log shows the name Ben took after leaving: %v", got)
	}
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/users/"+mia.user.String(), nil)
	if got := called(mia); got != store.Pseudonym(mia.user) {
		t.Errorf("Mia, erased, is called %v", got)
	}
}

func TestAuditNamesAbsentByDefault(t *testing.T) {
	srv := setup(t)
	ana := client{t: t, srv: srv, user: ids.New()}
	acme := ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	_, _, body := ana.raw("GET", "/v1/tenants/"+acme+"/audit", nil)
	if s := string(body); !strings.HasPrefix(s, `{"items":[{"id":`) || !strings.HasSuffix(strings.TrimSpace(s), `],"next_cursor":null}`) ||
		strings.Contains(s, `"names"`) {
		t.Fatalf("the answer changed: %s", s)
	}
}

// TestAuditNamesAreBounded: a page looks up 300 ids at most.
func TestAuditNamesAreBounded(t *testing.T) {
	srv, st, _ := setupFull(t)
	ana := client{t: t, srv: srv, user: ids.New()}
	acme := uuid.MustParse(ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string))
	sc := store.Scope{UserID: ana.user}.InTenant(acme)
	var events []store.AuditEvent
	for i := range 400 {
		w, err := st.CreateWorkspace(context.Background(), sc, acme, fmt.Sprint("W", i))
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, store.AuditEvent{Action: "workspace.created", Target: "tenants/" + acme.String() + "/workspaces/" + w.ID.String()})
	}
	names, err := st.AuditNames(context.Background(), sc, events, true)
	if err != nil || len(names.Workspaces) != 299 { // and the organisation's own id
		t.Fatalf("%d names, %v", len(names.Workspaces), err)
	}
}

func TestAuditActionFilterTakesSeveral(t *testing.T) {
	srv := setup(t)
	ana := client{t: t, srv: srv, user: ids.New()}
	acme := ana.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + acme
	ana.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": "dan@example.test"})
	for query, want := range map[string][]string{
		"action=workspace.":                     {"workspace.created"},
		"action=workspace.&action=invitation.":  {"invitation.created", "workspace.created"},
		"action=workspace.,invitation.":         {"invitation.created", "workspace.created"},
		"action=workspace%25,invitation_,":      nil, // wildcards of the database are plain characters
		"action=membership.added,invitation.cr": {"invitation.created", "membership.added"},
	} {
		got := actions(auditItems(t, ana.must(http.StatusOK, "GET", base+"/audit?"+query, nil)))
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
	ana.must(http.StatusOK, "GET", base+"/audit?action="+strings.Repeat("a,", 10), nil)
	ana.must(http.StatusBadRequest, "GET", base+"/audit?action="+strings.Repeat("a,", 11), nil)
}
