// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/lifecycle"
	"github.com/marunsct/Platform/internal/store"
)

// TestDeletedOrganisationLeavesNoAgentClient: after an organisation is deleted and purged, Keycloak has no client of
// its agents, and the other organisation's agent, with the same name and owner, still gets tokens.
func TestDeletedOrganisationLeavesNoAgentClient(t *testing.T) {
	srv, fake, pool := setupAgentsPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	agents := map[string]map[string]any{}
	tenants := map[string]string{}
	for _, slug := range []string{"gone", "kept"} {
		tenants[slug] = alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
		agents[slug] = alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tenants[slug]+"/agents",
			map[string]any{"kind": "agent", "name": "Bot"})
	}
	token := func(slug string) int {
		code, _ := tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": agents[slug]["id"],
			"client_id": agents[slug]["client_id"], "audience": "matura-api"})
		return code
	}
	if g, k := token("gone"), token("kept"); g != http.StatusOK || k != http.StatusOK {
		t.Fatalf("before: %d %d", g, k)
	}
	op.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+tenants["gone"]+"?grace_days=0", nil)
	kc, err := keycloak.New(keycloak.Config{BaseURL: fake.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	purger := &lifecycle.Purger{Store: store.New(pool), AgentClients: kc}
	for range 2 {
		if _, _, err := purger.Round(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if c := fake.ClientByClientID(agents["gone"]["client_id"].(string)); c != nil {
		t.Errorf("the deleted organisation's agent still has a client: %v", c)
	}
	if fake.ClientByClientID(agents["kept"]["client_id"].(string)) == nil {
		t.Error("the other organisation's agent lost its client")
	}
	if g, k := token("gone"), token("kept"); g != http.StatusForbidden || k != http.StatusOK {
		t.Errorf("after: a token for the deleted organisation's agent %d, for the other's %d", g, k)
	}
}
