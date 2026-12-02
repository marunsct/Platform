// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
)

// devToken is an agent's own token (act nil) or one delegated to it for sub, issued for the tenant tid.
type devToken struct {
	t        *testing.T
	srv      string
	sub      uuid.UUID
	act, tid string
}

func (d devToken) do(method, path string, body any) (int, map[string]any) {
	d.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, d.srv+path, r)
	req.Header.Set("X-Matura-Dev-User", d.sub.String())
	if d.act != "" {
		req.Header.Set("X-Matura-Dev-Act", d.act)
		req.Header.Set("X-Matura-Dev-Email", d.sub.String()[24:]+"@example.test")
	} else {
		req.Header.Set("X-Matura-Dev-Kind", "agent")
	}
	if d.tid != "" {
		req.Header.Set("X-Matura-Dev-Tenant", d.tid)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// TestAgentTokensAreBoundToTheirTenant (§20.3): agents' own tokens and delegated tokens work only in the tenant they
// were issued for, and never on a person's own account, tenant creation or invitation acceptance.
func TestAgentTokensAreBoundToTheirTenant(t *testing.T) {
	srv, _ := setupAgents(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", agentCanvasManifest)
	bob := client{t: t, srv: srv, user: ids.New()} // owns acme and globex
	acme := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	globex := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	bob.must(http.StatusOK, "PUT", "/v1/tenants/"+acme+"/apps/agentcanvas", nil)
	agentID := bob.must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/agents",
		map[string]any{"kind": "agent", "name": "Bot"})["id"].(string)
	other := ids.New().String()

	tokens := map[string]devToken{
		"delegated": {t: t, srv: srv.URL, sub: bob.user, act: agentID, tid: acme},
		"agent":     {t: t, srv: srv.URL, sub: uuid.MustParse(agentID), tid: acme},
	}
	routes := []struct {
		method, path string
		body         any
	}{
		{"DELETE", "/v1/me", nil},
		{"GET", "/v1/me/export", nil},
		{"GET", "/v1/me/sessions", nil},
		{"DELETE", "/v1/me/sessions", nil},
		{"DELETE", "/v1/me/sessions/" + other, nil},
		{"GET", "/v1/me/mfa", nil},
		{"POST", "/v1/me/tokens:revoke", nil},
		{"GET", "/v1/me/consent-request?client_id=x", nil},
		{"GET", "/v1/me/consents", nil},
		{"POST", "/v1/me/consents", map[string]any{"client_id": "x"}},
		{"DELETE", "/v1/me/consents/" + other, nil},
		{"POST", "/v1/tenants", map[string]any{"slug": "mine", "name": "Mine"}},
		{"POST", "/v1/invitations:accept", map[string]any{"token": "x"}},
		// another tenant, one the person owns
		{"GET", "/v1/tenants/" + globex, nil},
		{"PATCH", "/v1/tenants/" + globex, map[string]any{"name": "x"}},
		{"DELETE", "/v1/tenants/" + globex, nil},
		{"POST", "/v1/tenants/" + globex + ":restore", nil},
		{"GET", "/v1/tenants/" + globex + "/members", nil},
		{"GET", "/v1/tenants/" + globex + "/workspaces", nil},
		{"GET", "/v1/tenants/" + globex + "/grants", nil},
		{"GET", "/v1/tenants/" + globex + "/apps", nil},
		{"GET", "/v1/tenants/" + globex + "/entitlements", nil},
		{"GET", "/v1/tenants/" + globex + "/placements", nil},
		{"DELETE", "/v1/tenants/" + globex + "/members/" + bob.user.String(), nil},
		// one nobody here belongs to answers the same
		{"GET", "/v1/tenants/" + other, nil},
	}
	for name, tok := range tokens {
		for _, rt := range routes {
			if code, out := tok.do(rt.method, rt.path, rt.body); code != http.StatusForbidden {
				t.Errorf("%s token: %s %s: %d, want 403 (%v)", name, rt.method, rt.path, code, out)
			}
		}
		if code, out := tok.do("GET", "/v1/tenants/"+acme+"/workspaces", nil); code != http.StatusOK {
			t.Errorf("%s token in its own tenant: %d %v", name, code, out)
		}
		for _, path := range []string{"/v1/tenants", "/v1/me/tenants"} {
			code, out := tok.do("GET", path, nil)
			items, _ := out["items"].([]any)
			if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["id"] != acme {
				t.Errorf("%s token: GET %s: %d %v, want only its own tenant", name, path, code, out)
			}
		}
		// a token that names no tenant is good in none
		tok.tid = ""
		if code, _ := tok.do("GET", "/v1/tenants/"+acme+"/workspaces", nil); code != http.StatusForbidden {
			t.Errorf("%s token without tid: %d, want 403", name, code)
		}
	}
	// leaving is the person's own decision, even in the token's tenant
	bob.must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/invitations", map[string]any{"email": "x@example.test"})
	if code, _ := tokens["delegated"].do("DELETE", "/v1/tenants/"+acme+"/members/"+bob.user.String(), nil); code != http.StatusForbidden {
		t.Errorf("delegated self-removal: %d, want 403", code)
	}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	if n := len(bob.must(http.StatusOK, "GET", "/v1/tenants", nil)["items"].([]any)); n != 2 {
		t.Fatalf("bob's tenants: %d, want 2", n)
	}
}
