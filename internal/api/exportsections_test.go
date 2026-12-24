// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestTenantExportSections (review C14, technical specification §14.1): the export holds what Matura keeps about the
// organisation beyond its own records, each section as the API returns it, with no secret, nobody's assistant
// conversation, nothing of an erased person's provisioned record, and nothing of another organisation.
func TestTenantExportSections(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	keys := secrets.NewRing(local)
	st := store.New(pool)
	fake := keycloaktest.New(t)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	dns := &fakeDNS{txt: map[string][]string{}}
	server := api.New(st, api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.EnableTenantKeys(keys, nil)
	server.EnableInternal(internalToken)
	server.SetKeycloak(kc, "https://id.example.test/realms/matura")
	server.SetProtectedResource("https://matura.example.test", "matura-api", "https://id.example.test/realms/matura")
	server.SetResolver(dns)
	server.SetOutbound(allowing(t, "*.test"))
	server.SetSelfSignup(api.SelfSignup{On: true, MaxUses: 100})
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)

	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	secret := op.must(http.StatusCreated, "POST", "/admin/v1/apps/agentcanvas/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: "agentcanvas", pass: secret["secret"].(string)}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/pro", map[string]any{"name": "Pro", "limits": map[string]any{
		"meters": map[string]any{"agentcanvas.runs": map[string]any{"limit": 1000, "period": "month"}}}})

	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	gina := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	gid := gina.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	base := "/v1/tenants/" + aid
	export := func(tid string) (store.TenantBundle, string) {
		t.Helper()
		raw, err := st.BuildTenantBundle(ctx, uuid.MustParse(tid), ids.New())
		if err != nil {
			t.Fatal(err)
		}
		var b store.TenantBundle
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		return b, string(raw)
	}

	// an organisation with none of it: every list is there and empty, what is single is absent
	_, empty := export(gid)
	var sections map[string]any
	if err := json.Unmarshal([]byte(empty), &sections); err != nil {
		t.Fatal(err)
	}
	lists := []string{"role_collection_assignments", "signup_links", "domains", "scim_connections", "scim_users",
		"scim_groups", "scim_group_mappings", "agents", "agent_consents", "access_reviews", "oversight_records",
		"usage_counters", "support_access", "audit_sinks"}
	for _, name := range lists {
		if v, ok := sections[name].([]any); !ok || len(v) != 0 {
			t.Errorf("empty organisation: %s is %v", name, sections[name])
		}
	}
	if sections["sso"] != nil || sections["billing"] != nil || sections["entitlements"] == nil {
		t.Errorf("empty organisation: sso %v, billing %v, entitlements %v", sections["sso"], sections["billing"],
			sections["entitlements"])
	}

	// acme has one of each
	alice.must(http.StatusOK, "PUT", base+"/apps/agentcanvas", nil)
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+aid+"/plan", map[string]any{"plan": "pro",
		"overrides": map[string]any{"max_members": 50}})
	alice.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": bob.user})
	verifyDomain(t, alice, dns, aid, "acme.test")
	alice.must(http.StatusCreated, "POST", base+"/domains", map[string]any{"domain": "acme-labs.test"})
	fake.Lock()
	fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login.acme.test/", "authorizationUrl": "https://login.acme.test/authorize",
		"tokenUrl": "https://login.acme.test/token", "jwksUrl": "https://login.acme.test/jwks"}
	fake.Unlock()
	alice.must(http.StatusCreated, "POST", base+"/sso", map[string]any{"protocol": "oidc",
		"discovery_url": "https://login.acme.test/", "client_id": "matura", "client_secret": "idp-s3cret-value"})
	tok := alice.must(http.StatusCreated, "POST", base+"/scim/tokens", map[string]any{"name": "idp"})
	sc := scimClient{t: t, base: tok["scim_base_url"].(string), token: tok["token"].(string)}
	provision := func(name, given string) string {
		return sc.must(http.StatusCreated, "POST", "/Users", map[string]any{
			"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:User",
				"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"},
			"userName": name + "@acme.test", "externalId": "ext-" + name, "displayName": given + " Quixote",
			"name": map[string]any{"givenName": given, "familyName": "Quixote"}, "title": "Knight of " + given,
			"emails": []any{map[string]any{"value": name + "@acme.test", "type": "work", "primary": true}},
			"active": true,
			"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": map[string]any{"department": "dept-" + name},
		})["id"].(string)
	}
	carolID, daveID := provision("carol", "Carol"), provision("dave", "Dave")
	sc.must(http.StatusCreated, "POST", "/Groups", map[string]any{
		"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:Group"}, "displayName": "Engineering",
		"externalId": "grp-1", "members": []any{map[string]any{"value": carolID}, map[string]any{"value": daveID}}})
	alice.must(http.StatusCreated, "POST", base+"/scim/group-mappings", map[string]any{"group": "Engineering",
		"app": "agentcanvas", "role": "viewer"})
	coll := alice.must(http.StatusCreated, "POST", base+"/role-collections", map[string]any{"name": "Runners",
		"items": []any{map[string]any{"app": "agentcanvas", "role": "runner"}}})["id"].(string)
	alice.must(http.StatusCreated, "POST", base+"/role-collections/"+coll+"/assignments", map[string]any{"user_id": bob.user})
	alice.must(http.StatusCreated, "POST", base+"/role-collections/"+coll+"/assignments", map[string]any{"group": "Engineering"})
	link := alice.must(http.StatusCreated, "POST", base+"/signup-links", map[string]any{"label": "Team"})
	code := codeOf(t, link)
	ag := alice.must(http.StatusCreated, "POST", base+"/agents", map[string]any{"kind": "agent", "name": "Report bot",
		"consent": "required", "grants": []map[string]any{{"app": "agentcanvas", "role": "editor"}}})
	agentID, agentClient := ag["id"].(string), ag["client_id"].(string)
	alice.must(http.StatusCreated, "POST", base+"/agents", map[string]any{"kind": "service", "name": "Batch"})
	bob.must(http.StatusCreated, "POST", "/v1/me/consents", map[string]any{"client_id": agentClient})
	consent := bob.must(http.StatusCreated, "POST", "/v1/me/consents", map[string]any{"client_id": agentClient,
		"permissions": []string{"workflow.read"}}) // replaces the first, which stays withdrawn
	review := alice.must(http.StatusCreated, "POST", base+"/access-reviews", map[string]any{"name": "Quarter",
		"due_at": "2099-01-01T00:00:00Z"})
	rid := review["id"].(string)
	first := review["items"].([]any)[0].(map[string]any)["id"].(string)
	alice.do("PATCH", base+"/access-reviews/"+rid+"/items/"+first, map[string]any{"decision": "keep", "note": "still needed"})
	if code, out := app.post("/v1/apps/agentcanvas/tenants/"+aid+"/oversight", map[string]any{"id": "run-1",
		"kind": "approval", "agent_id": agentID, "person_id": alice.user, "action": "send the report"}); code != http.StatusCreated {
		t.Fatalf("oversight: %d %v", code, out)
	}
	if code, out := app.post("/v1/apps/agentcanvas/tenants/"+aid+"/usage", map[string]any{"events": []any{
		map[string]any{"id": "u1", "meter": "runs", "quantity": 7}}}); code != http.StatusOK {
		t.Fatalf("usage: %d %v", code, out)
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+aid+"/billing", map[string]any{"provider": "stripe",
		"customer_id": "cus_123", "subscription_id": "sub_9"})
	op.must(http.StatusCreated, "POST", "/admin/v1/tenants/"+aid+"/support-access",
		map[string]any{"reason": "ticket 7", "duration_minutes": 10})
	sink := alice.must(http.StatusCreated, "POST", base+"/audit/sinks", map[string]any{"url": "https://siem.acme.test/hook"})
	sinkSecret := sink["secret"].(string)

	// another organisation's records of the same kinds stay out
	gina.must(http.StatusCreated, "POST", "/v1/tenants/"+gid+"/domains", map[string]any{"domain": "globex-only.test"})
	gina.must(http.StatusCreated, "POST", "/v1/tenants/"+gid+"/audit/sinks", map[string]any{"url": "https://siem.globex.test/hook"})

	// somebody's conversation with the assistant is theirs, not the organisation's
	sqlAsOperator(t, pool, `INSERT INTO assistant_conversation (id, tenant_id, user_id, title_sealed, expires_at)
		VALUES ($1, $2, $3, 'conversation-marker', now() + interval '1 day')`, ids.New(), aid, bob.user)

	bundle, raw := export(aid)

	// each section is what the API says
	items := func(c client, path string) any { return c.must(http.StatusOK, "GET", path, nil)["items"] }
	same := func(name string, api, got any) {
		t.Helper()
		if a, b := jsonOf(t, api), jsonOf(t, got); !reflect.DeepEqual(a, b) {
			t.Errorf("%s: API %v\nbundle %v", name, a, b)
		}
	}
	// drop removes the fields the API computes from this installation's addresses and limits
	drop := func(v any, names ...string) any {
		var walk func(any)
		walk = func(x any) {
			switch x := x.(type) {
			case map[string]any:
				for _, n := range names {
					delete(x, n)
				}
				for _, v := range x {
					walk(v)
				}
			case []any:
				for _, v := range x {
					walk(v)
				}
			}
		}
		walk(v)
		return v
	}
	same("domains", drop(items(alice, base+"/domains"), "record_name", "record_value"), bundle.Domains)
	same("sso", drop(alice.must(http.StatusOK, "GET", base+"/sso", nil), "idp_hint", "redirect_uri", "entity_id",
		"metadata_url_sp"), bundle.SSO)
	same("scim connections", items(alice, base+"/scim/tokens"), bundle.SCIMConnections)
	same("scim users", drop(sc.must(http.StatusOK, "GET", "/Users", nil)["Resources"], "location", "$ref"), bundle.SCIMUsers)
	same("scim groups", drop(sc.must(http.StatusOK, "GET", "/Groups", nil)["Resources"], "location", "$ref"), bundle.SCIMGroups)
	same("group mappings", items(alice, base+"/scim/group-mappings"), bundle.SCIMGroupMappings)
	same("signup links", drop(items(alice, base+"/signup-links"), "url", "joins_per_hour"), bundle.SignupLinks)
	same("agents", items(alice, base+"/agents"), bundle.Agents)
	same("access review", alice.must(http.StatusOK, "GET", base+"/access-reviews/"+rid, nil), bundle.AccessReviews[0])
	same("entitlements", alice.must(http.StatusOK, "GET", base+"/entitlements", nil), bundle.Entitlements)
	same("billing", op.must(http.StatusOK, "GET", "/admin/v1/tenants/"+aid+"/billing", nil), bundle.Billing)
	same("support access", items(alice, base+"/support-access"), bundle.SupportAccess)
	same("audit sinks", items(alice, base+"/audit/sinks"), bundle.AuditSinks)

	// consents: the API lists the active ones, the export all of them
	var active []store.Consent
	withdrawn := 0
	for _, c := range bundle.AgentConsents {
		if c.Status == "active" {
			active = append(active, c)
		} else {
			withdrawn++
		}
	}
	same("active consents", items(alice, base+"/agents/"+agentID+"/consents"), active)
	if withdrawn != 1 || len(active) != 1 || active[0].ID.String() != consent["id"] {
		t.Errorf("consents: %+v", bundle.AgentConsents)
	}
	// assignments: those made, as the collection's own list shows them
	var made []any
	for _, a := range items(alice, base+"/role-collections/"+coll+"/assignments").([]any) {
		if a.(map[string]any)["through_group"] != true {
			made = append(made, a)
		}
	}
	got := slices.Clone(bundle.RoleCollectionAssignments)
	byID := func(v []any) []any {
		slices.SortFunc(v, func(a, b any) int {
			return strings.Compare(a.(map[string]any)["id"].(string), b.(map[string]any)["id"].(string))
		})
		return v
	}
	if a, b := byID(made), byID(jsonOf(t, got).([]any)); len(a) != 2 || !reflect.DeepEqual(jsonOf(t, a), jsonOf(t, b)) {
		t.Errorf("assignments: API %v\nbundle %v", a, b)
	}
	if o := bundle.OversightRecords; len(o) != 1 || o[0].App != "agentcanvas" || o[0].ID != "run-1" ||
		o[0].Kind != "approval" || o[0].AgentID.String() != agentID || o[0].PersonID != alice.user ||
		o[0].Action != "send the report" || o[0].OccurredAt.IsZero() || o[0].RecordedAt.IsZero() {
		t.Errorf("oversight: %+v", o)
	}
	runs := int64(0)
	for _, u := range bundle.UsageCounters {
		if u.Meter == "agentcanvas.runs" && u.Period == "month" && !u.PeriodStart.IsZero() {
			runs += u.Quantity
		}
	}
	if runs != 7 {
		t.Errorf("usage counters: %+v", bundle.UsageCounters)
	}
	if len(bundle.Domains) != 2 || bundle.SSO == nil || !bundle.SSO.HasClientSecret || len(bundle.SCIMUsers) != 2 ||
		len(bundle.SCIMGroups) != 1 || len(bundle.SCIMGroupMappings) != 2 || len(bundle.SignupLinks) != 1 ||
		len(bundle.Agents) != 2 || len(bundle.AccessReviews) != 1 || len(bundle.SupportAccess) != 1 ||
		len(bundle.AuditSinks) != 1 || bundle.Billing == nil {
		t.Errorf("counts: %+v", bundle)
	}

	// no secrets, nobody's conversation, nothing of globex
	for name, s := range map[string]string{
		"the identity provider's client secret": "idp-s3cret-value", "the SCIM token": tok["token"].(string),
		"the sign-up code": code, "the agent's secret": ag["client_secret"].(string),
		"the destination's secret": sinkSecret, "the app's secret": secret["secret"].(string),
		"a conversation": "conversation-marker", "its encoding": base64.StdEncoding.EncodeToString([]byte("conversation-marker")),
		"another organisation's domain": "globex-only.test", "another organisation's destination": "siem.globex.test",
	} {
		if strings.Contains(raw, s) {
			t.Errorf("the export holds %s", name)
		}
	}

	// erasure deletes an erased person's provisioned record (store.DeleteUser): the export holds nothing of them
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/users/"+carolID, nil)
	after, raw := export(aid)
	// (what the audit events say is the audit log's redaction, §14.3)
	provisioned, err := json.Marshal([]any{after.SCIMUsers, after.SCIMGroups})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"carol@acme.test", "ext-carol", "dept-carol", "Carol", "Knight of Carol"} {
		if strings.Contains(string(provisioned), s) {
			t.Errorf("the export still holds %q of an erased person: %s", s, provisioned)
		}
	}
	if strings.Contains(raw, "carol@acme.test") {
		t.Error("the export still holds an erased person's address")
	}
	found := false
	for _, u := range after.SCIMUsers {
		found = found || u["id"] == carolID
	}
	if found || !strings.Contains(string(provisioned), "dave@acme.test") {
		t.Errorf("provisioned users after the erasure: %v", after.SCIMUsers)
	}

	// a section too large for the bundle stops the export
	defer func(n int) { store.MaxExportBytes = n }(store.MaxExportBytes)
	store.MaxExportBytes = 2000
	if _, err := st.BuildTenantBundle(ctx, uuid.MustParse(aid), ids.New()); !errors.Is(err, store.ErrExportTooLarge) {
		t.Errorf("over the cap: %v", err)
	}
}
