// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestSSOSetupValues (E4): owners and admins read what an identity provider needs before a connection exists; the
// values are the ones the connection then has. Members get 403, people of other organisations 404.
func TestSSOSetupValues(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	alice, gina := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	gina.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})
	path := "/v1/tenants/" + tid + "/sso/setup"
	got := alice.must(http.StatusOK, "GET", path, nil)
	if d, ok := got["domains"].([]any); !ok || len(d) != 0 {
		t.Fatalf("domains without one: %v", got["domains"])
	}
	verifyDomain(t, alice, dns, tid, "acme.test")
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/domains", map[string]any{"domain": "waiting.test"})
	before := alice.must(http.StatusOK, "GET", path, nil)
	if !reflect.DeepEqual(before["domains"], []any{"acme.test"}) {
		t.Fatalf("domains: %v", before["domains"])
	}
	if before["sp_metadata_url"] != nil {
		t.Fatalf("metadata that Keycloak does not serve yet: %v", before)
	}
	if s, _ := before["scim_base_url"].(string); !strings.HasSuffix(s, "/scim/v2/tenants/"+tid) {
		t.Fatalf("scim_base_url: %v", before["scim_base_url"])
	}

	people := map[string]client{}
	for _, role := range []string{"admin", "member"} {
		id := fake.AddAccount(role+"@acme.test", role, "X")
		people[role] = client{t: t, srv: srv, user: uuidOf(t, id)}
		people[role].must(http.StatusOK, "GET", "/v1/me", nil)
		alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
			map[string]any{"user_id": id, "tenant_role": role})
	}
	people["admin"].must(http.StatusOK, "GET", path, nil)
	people["member"].must(http.StatusForbidden, "GET", path, nil)
	gina.must(http.StatusNotFound, "GET", path, nil)

	fake.Lock()
	fake.Imports["https://idp.acme.test/metadata"] = map[string]string{"idpEntityId": "https://idp.acme.test",
		"singleSignOnServiceUrl": "https://idp.acme.test/sso"}
	fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://login.acme.test", "tokenUrl": "https://login.acme.test/token"}
	fake.Unlock()
	saml := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/sso",
		map[string]any{"protocol": "saml", "metadata_url": "https://idp.acme.test/metadata"})
	after := alice.must(http.StatusOK, "GET", path, nil)
	for setup, connection := range map[string]string{"redirect_uri": "redirect_uri", "entity_id": "entity_id", "idp_hint": "idp_hint"} {
		if before[setup] == "" || before[setup] != saml[connection] || after[setup] != saml[connection] {
			t.Errorf("%s: %v before, %v after, %v in the connection", setup, before[setup], after[setup], saml[connection])
		}
	}
	if after["sp_metadata_url"] == nil || after["sp_metadata_url"] != saml["metadata_url"] {
		t.Errorf("sp_metadata_url: %v, the connection has %v", after["sp_metadata_url"], saml["metadata_url"])
	}
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/sso", nil)
	oidc := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/sso", map[string]any{"protocol": "oidc",
		"discovery_url": "https://login.acme.test", "client_id": "matura", "client_secret": "s3cret-value"})
	after = alice.must(http.StatusOK, "GET", path, nil)
	if oidc["redirect_uri"] != before["redirect_uri"] || after["sp_metadata_url"] != nil {
		t.Errorf("oidc: %v, set-up %v", oidc, after)
	}
}
