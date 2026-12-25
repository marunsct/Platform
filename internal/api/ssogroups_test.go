// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
)

// groupsMapper is the config of the mapper Keycloak has for groups under the alias, nil for none.
func groupsMapper(fake *keycloaktest.Server, alias string) (typ string, cfg map[string]any) {
	fake.Lock()
	defer fake.Unlock()
	for _, m := range fake.Mappers[alias] {
		if m["name"] == "matura groups" {
			return fmt.Sprint(m["identityProviderMapper"]), m["config"].(map[string]any)
		}
	}
	return "", nil
}

// TestSSOGroupsClaim: owners name the claim that carries groups, once single sign-on is required, which then cannot be
// turned off; Keycloak gets a mapper that runs at every sign-in; leaving the field out keeps it, an empty one ends it.
func TestSSOGroupsClaim(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	base, body := ssoOrg(t, owner, dns, func(cfg map[string]string) {
		fake.Lock()
		defer fake.Unlock()
		fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = cfg
	})
	with := func(claim any) map[string]any {
		out := map[string]any{"groups_claim": claim}
		for k, v := range body {
			out[k] = v
		}
		return out
	}
	refused := func(method string, in map[string]any, code int, typ string) {
		t.Helper()
		if got, out := owner.do(method, base, in); got != code || out["type"] != "urn:matura:problem:"+typ {
			t.Errorf("%s %v: %d %v, want %d %s", method, in["groups_claim"], got, out, code, typ)
		}
	}
	refused("POST", with("groups"), 409, "sso-not-required")
	owner.must(http.StatusCreated, "POST", base, with(""))
	refused("PUT", with("groups"), 409, "sso-not-required")
	if typ, _ := groupsMapper(fake, "t-acme"); typ != "" {
		t.Fatal("a refused claim reached Keycloak")
	}
	owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": true})
	for _, bad := range []string{strings.Repeat("x", 256), "a\nb", " groups", "grüppen"} {
		refused("PUT", with(bad), 422, "invalid")
	}
	if c := owner.must(http.StatusOK, "GET", base, nil); c["sign_in_groups"] != nil {
		t.Fatalf("groups without a claim: %v", c)
	}
	c := owner.must(http.StatusOK, "PUT", base, with("https://acme.test/claims/groups"))
	if c["config"].(map[string]any)["groups_claim"] != "https://acme.test/claims/groups" {
		t.Fatalf("connection: %v", c)
	}
	check := func(when, claim string) {
		t.Helper()
		typ, cfg := groupsMapper(fake, "t-acme")
		if typ != "oidc-user-attribute-idp-mapper" || cfg["claim"] != claim || cfg["user.attribute"] != "matura_sso_groups" ||
			cfg["syncMode"] != "FORCE" {
			t.Errorf("%s: %s %v", when, typ, cfg)
		}
	}
	check("set", "https://acme.test/claims/groups")
	owner.must(http.StatusOK, "PUT", base, with("groups"))
	owner.must(http.StatusOK, "PUT", base, body)
	check("left out", "groups")
	owner.must(http.StatusOK, "POST", base+":refresh", nil)
	check("read again", "groups")
	refused("PATCH", map[string]any{"sso_only": false}, 409, "groups-claim-set")

	got := owner.must(http.StatusOK, "GET", base, nil)["sign_in_groups"].(map[string]any)
	if got["people"] != float64(0) || len(got["groups"].([]any)) != 0 || got["more"] != false {
		t.Fatalf("before anyone signed in: %v", got)
	}
	owner.must(http.StatusOK, "PUT", base, with(""))
	if typ, _ := groupsMapper(fake, "t-acme"); typ != "" {
		t.Fatal("the mapper stayed")
	}
	owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": false})
}

// TestSSOGroupsClaimSAML: the same for an attribute.
func TestSSOGroupsClaimSAML(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	base, _ := ssoOrg(t, owner, dns, func(cfg map[string]string) {
		fake.Lock()
		defer fake.Unlock()
		fake.Imports["https://idp.acme.test/metadata"] = map[string]string{"singleSignOnServiceUrl": "https://idp.acme.test/sso"}
	})
	body := map[string]any{"protocol": "saml", "metadata_url": "https://idp.acme.test/metadata"}
	owner.must(http.StatusCreated, "POST", base, body)
	owner.must(http.StatusOK, "PATCH", base, map[string]any{"sso_only": true})
	const name = "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups"
	body["groups_claim"] = name
	owner.must(http.StatusOK, "PUT", base, body)
	if typ, cfg := groupsMapper(fake, "t-acme"); typ != "saml-user-attribute-idp-mapper" || cfg["attribute.name"] != name ||
		cfg["user.attribute"] != "matura_sso_groups" || cfg["syncMode"] != "FORCE" {
		t.Fatalf("mapper: %s %v", typ, cfg)
	}
}

// TestSSOLoginSaysGroups and the route Keycloak then calls: only a sign-in with an account and a claim is asked for
// its groups, which give the mapped role.
func TestSSOLoginSaysGroups(t *testing.T) {
	owner, _, member, _, aid, _ := ssoOnlyTenant(t)
	base, url := "/v1/tenants/"+aid, owner.srv.URL
	login := func(user uuid.UUID) map[string]any {
		t.Helper()
		in := map[string]any{"alias": "t-acme", "email": "member@acme.test"}
		if user != uuid.Nil {
			in["user_id"] = user
		}
		code, out := internalCall(t, url, "/internal/v1/sso-login", in)
		if code != http.StatusOK {
			t.Fatalf("sso-login: %d %v", code, out)
		}
		return out
	}
	if out := login(member.user); out["groups"] != nil {
		t.Fatalf("asked for groups without a claim: %v", out)
	}
	owner.must(http.StatusOK, "PUT", base+"/sso", map[string]any{"protocol": "oidc",
		"discovery_url": "https://login.acme.test/", "client_id": "matura", "groups_claim": "groups"})
	if out := login(uuid.Nil); out["groups"] != nil {
		t.Fatalf("asked for groups before there is an account: %v", out)
	}
	if out := login(member.user); out["groups"] != true {
		t.Fatalf("not asked for groups: %v", out)
	}

	send := func(in map[string]any) (int, map[string]any) {
		t.Helper()
		return internalCall(t, url, "/internal/v1/sso-groups", in)
	}
	if code, out := send(map[string]any{"alias": "t-acme", "user_id": member.user,
		"groups": []string{"Engineering", "Everyone"}}); code != http.StatusOK {
		t.Fatalf("groups: %d %v", code, out)
	}
	got := owner.must(http.StatusOK, "GET", base+"/sso", nil)["sign_in_groups"].(map[string]any)
	if fmt.Sprint(got) != "map[groups:[map[name:Engineering people:1] map[name:Everyone people:1]] more:false people:1]" {
		t.Fatalf("what arrived: %v", got)
	}
	many := make([]string, 202)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	for name, in := range map[string]map[string]any{
		"no alias":    {"user_id": member.user, "groups": []string{}},
		"no user":     {"alias": "t-acme", "groups": []string{}},
		"no groups":   {"alias": "t-acme", "user_id": member.user},
		"202 groups":  {"alias": "t-acme", "user_id": member.user, "groups": many},
		"other field": {"alias": "t-acme", "user_id": member.user, "groups": []string{}, "x": 1},
	} {
		if code, out := send(in); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	// the longest list the extension sends: 201 names of 255 characters
	for i := range many {
		many[i] = fmt.Sprintf("%03d", i) + strings.Repeat("\U0001F600", 252)
	}
	if code, out := send(map[string]any{"alias": "t-acme", "user_id": member.user, "groups": many[:201]}); code != http.StatusOK {
		t.Errorf("the longest list: %d %v", code, out)
	}
	res, err := http.Post(url+"/internal/v1/sso-groups", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without the internal token: %d", res.StatusCode)
	}
}
