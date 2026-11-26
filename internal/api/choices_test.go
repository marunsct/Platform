// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// internalPost calls an /internal/v1 route as Keycloak's extension does.
func internalPost(t *testing.T, base, path string, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", base+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+internalToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// choiceLines renders each entry as "slug selectable reason last_used", in the order given.
func choiceLines(out map[string]any) []string {
	var lines []string
	for _, it := range out["items"].([]any) {
		m := it.(map[string]any)
		line := m["slug"].(string)
		if m["selectable"] != true {
			line += " no"
		}
		if r, ok := m["reason"].(string); ok {
			line += " " + r
		}
		if m["last_used"] == true {
			line += " last"
		}
		lines = append(lines, line)
	}
	return lines
}

func wantChoices(t *testing.T, what string, out map[string]any, want ...string) {
	t.Helper()
	if got := strings.Join(choiceLines(out), ", "); got != strings.Join(want, ", ") {
		t.Errorf("%s:\n got %s\nwant %s", what, got, strings.Join(want, ", "))
	}
}

// TestTenantChoices: one list says which organisations a person can open in an app and which is preselected, for
// GET /v1/me/tenants and Keycloak's chooser; it names no organisation the person is not an active member of
// (technical specification §6).
func TestTenantChoices(t *testing.T) {
	srv, st, _ := setupFull(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	sam := client{t: t, srv: srv, user: ids.New()}
	sam.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := map[string]string{}
	for _, slug := range []string{"acme", "beta", "closed", "gone", "noapp", "stranger", "left"} {
		out := alice.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": slug, "name": strings.ToUpper(slug[:1]) + slug[1:] + " Ltd"})
		tid[slug] = out["id"].(string)
		if slug != "noapp" {
			alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid[slug]+"/apps/devflow", nil)
		}
		if slug != "stranger" {
			alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid[slug]+"/members",
				map[string]any{"user_id": sam.user})
		}
	}
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid["left"]+"/members/"+sam.user.String(), nil)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid["beta"]+"/security-policy", map[string]any{"require_mfa": true})
	token := func(tenant string) (int, map[string]any) {
		return tokenContext(t, srv.URL, internalToken, map[string]any{"user_id": sam.user,
			"email": sam.user.String()[24:] + "@example.test", "client_id": "devflow", "tenant": tenant})
	}
	if code, out := token("closed"); code != http.StatusOK {
		t.Fatalf("closed, before it is suspended: %d %v", code, out)
	}
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+tid["closed"]+":suspend", map[string]any{"reason": "unpaid"})
	alice.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+tid["gone"], nil)

	// the one used last is marked but, being suspended, listed with the rest
	out := sam.must(http.StatusOK, "GET", "/v1/me/tenants?app=devflow", nil)
	wantChoices(t, "last used suspended", out, "acme", "beta", "closed no suspended last",
		"gone no pending_deletion", "noapp no app_not_enabled")
	if code, o := token("beta"); code != http.StatusOK && o["error_description"] != "mfa_required" {
		t.Fatalf("beta: %d %v", code, o)
	}
	if code, o := token("acme"); code != http.StatusOK {
		t.Fatalf("acme: %d %v", code, o)
	}
	out = sam.must(http.StatusOK, "GET", "/v1/me/tenants?app=devflow", nil)
	wantChoices(t, "by app", out, "acme last", "beta", "closed no suspended", "gone no pending_deletion",
		"noapp no app_not_enabled")
	first := out["items"].([]any)[0].(map[string]any)
	second := out["items"].([]any)[1].(map[string]any)
	if first["tenant_role"] != "member" || first["app_enabled"] != true || first["requires_mfa"] != false ||
		second["requires_mfa"] != true || first["status_reason"] != nil {
		t.Errorf("fields: %v %v", first, second)
	}
	for _, it := range out["items"].([]any) {
		if it.(map[string]any)["status_reason"] != nil {
			t.Errorf("a member sees the operator's reason: %v", it)
		}
	}
	// without an app nothing is said about apps, and an organisation without this one can be chosen
	out = sam.must(http.StatusOK, "GET", "/v1/me/tenants", nil)
	wantChoices(t, "no app", out, "acme last", "beta", "noapp", "closed no suspended", "gone no pending_deletion")
	if _, has := out["items"].([]any)[0].(map[string]any)["app_enabled"]; has {
		t.Error("app_enabled without an app")
	}
	wantChoices(t, "q by name", sam.must(http.StatusOK, "GET", "/v1/me/tenants?app=devflow&q=BETA+l", nil), "beta")
	wantChoices(t, "q by slug", sam.must(http.StatusOK, "GET", "/v1/me/tenants?q=noa", nil), "noapp")
	for _, q := range []string{"stranger", "left", "%25", "_"} {
		wantChoices(t, "q "+q, sam.must(http.StatusOK, "GET", "/v1/me/tenants?q="+q, nil))
	}
	sam.must(http.StatusNotFound, "GET", "/v1/me/tenants?app=nope", nil)
	sam.must(http.StatusBadRequest, "GET", "/v1/me/tenants?q=%00", nil)

	// Keycloak's view
	choices := func(user uuid.UUID, clientID, alias string) map[string]any {
		t.Helper()
		code, o := internalPost(t, srv.URL, "/internal/v1/tenant-choices",
			map[string]any{"user_id": user, "client_id": clientID, "idp_alias": alias})
		if code != http.StatusOK {
			t.Fatalf("tenant-choices: %d %v", code, o)
		}
		return o
	}
	o := choices(sam.user, "devflow", "")
	wantChoices(t, "internal", o, "acme last", "beta", "closed no suspended", "gone no pending_deletion",
		"noapp no app_not_enabled")
	if o["mode"] != "several" || o["preselected"] != tid["acme"] {
		t.Errorf("mode %v preselected %v", o["mode"], o["preselected"])
	}
	// signed in through an organisation's own identity provider: that one is preselected, if it can be chosen
	for slug, alias := range map[string]string{"beta": "t-beta", "closed": "t-closed", "stranger": "t-stranger"} {
		if _, err := st.CreateSSO(context.Background(), store.Scope{Operator: true}, store.SSOConnection{
			TenantID: uuid.MustParse(tid[slug]), Alias: alias, Protocol: "oidc", DisplayName: slug,
			Config: map[string]string{}}); err != nil {
			t.Fatal(err)
		}
	}
	for alias, want := range map[string]string{"t-beta": "beta", "t-closed": "acme", "t-stranger": "acme",
		"google": "acme"} {
		if got := choices(sam.user, "devflow", alias)["preselected"]; got != tid[want] {
			t.Errorf("%s preselects %v, want %s", alias, got, want)
		}
	}
	// not an app (the portal's client), or no such client: nothing to choose, nothing listed
	for _, clientID := range []string{"matura-console", "nope"} {
		if o := choices(sam.user, clientID, ""); o["mode"] != "fixed" || len(o["items"].([]any)) != 0 || o["preselected"] != nil {
			t.Errorf("%s: %v", clientID, o)
		}
	}
	if o := choices(ids.New(), "devflow", ""); o["mode"] != "none" || len(o["items"].([]any)) != 0 || o["preselected"] != nil {
		t.Errorf("stranger: %v", o)
	}
	// accepting an invitation makes the organisation joined the one used last
	inv := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tid["stranger"]+"/invitations",
		map[string]any{"email": sam.user.String()[24:] + "@example.test"})
	sam.must(http.StatusOK, "POST", "/v1/invitations:accept",
		map[string]any{"token": tokenOf(t, inv["accept_url"].(string))})
	wantChoices(t, "after accepting", sam.must(http.StatusOK, "GET", "/v1/me/tenants", nil), "stranger last", "acme",
		"beta", "noapp", "closed no suspended", "gone no pending_deletion")
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid["stranger"]+"/members/"+sam.user.String(), nil)
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid["beta"]+"/members/"+sam.user.String(), nil)
	if o := choices(sam.user, "devflow", ""); o["mode"] != "one" || o["preselected"] != tid["acme"] {
		t.Errorf("one: %v", o)
	}
	op.must(http.StatusOK, "PATCH", "/admin/v1/users/"+sam.user.String(), map[string]any{"status": "deactivated"})
	if o := choices(sam.user, "devflow", ""); o["mode"] != "none" || len(o["items"].([]any)) != 0 {
		t.Errorf("deactivated: %v", o)
	}
	if code, _ := internalPost(t, srv.URL, "/internal/v1/tenant-choices", map[string]any{"client_id": "devflow"}); code != http.StatusBadRequest {
		t.Errorf("no user: %d", code)
	}
}
