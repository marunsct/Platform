// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAgentPatchRetriesKeycloak: a change saved while Keycloak was failing reaches the agent's client when the same
// PATCH is repeated, although the saved agent has it by then. A PATCH of what only maturad holds does not call Keycloak.
func TestAgentPatchRetriesKeycloak(t *testing.T) {
	srv, fake := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	ag := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/agents", map[string]any{"kind": "agent", "name": "Bot"})
	one := "/v1/tenants/" + aid + "/agents/" + ag["id"].(string)
	down := func(v bool) {
		fake.Lock()
		defer fake.Unlock()
		fake.Down = v
	}
	held := func(key string) any {
		c := fake.ClientByClientID(ag["client_id"].(string))
		fake.Lock()
		defer fake.Unlock()
		return c[key]
	}
	for _, change := range []struct {
		key, field string
		sent, want any
	}{
		{"enabled", "status", "deactivated", false},
		{"name", "name", "Report bot", "Report bot"},
		{"description", "description", "Sends reports", "Sends reports"},
	} {
		body := map[string]any{change.field: change.sent}
		before := held(change.key)
		down(true)
		if code, out := alice.do("PATCH", one, body); code < 500 {
			t.Fatalf("%s while Keycloak fails: %d %v", change.field, code, out)
		}
		if got := alice.must(http.StatusOK, "GET", one, nil); got[change.field] != change.sent {
			t.Fatalf("%s was not saved: %v", change.field, got)
		}
		if held(change.key) != before {
			t.Fatalf("%s: the client changed while Keycloak failed", change.key)
		}
		down(false)
		alice.must(http.StatusOK, "PATCH", one, body)
		if got := held(change.key); got != change.want {
			t.Errorf("after repeating the PATCH of %s the client's %s is %v, want %v", change.field, change.key, got, change.want)
		}
	}
	down(true)
	alice.must(http.StatusOK, "PATCH", one, map[string]any{"consent": "required"})
}
