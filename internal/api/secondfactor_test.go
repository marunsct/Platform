// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestSecondFactorAtTokenIssue: an organisation that requires a second factor gets no token from a Keycloak session
// that had none, whichever way the person got there (joining, switching, a policy turned on), unless the session came
// through that organisation's own identity provider (technical specification §6, §16.2).
func TestSecondFactorAtTokenIssue(t *testing.T) {
	srv, st, _ := setupFull(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := map[string]string{}
	for _, slug := range []string{"open", "strict", "other"} {
		out := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})
		tid[slug] = out["id"].(string)
		alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid[slug]+"/apps/devflow", nil)
		alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid[slug]+"/members",
			map[string]any{"user_id": bob.user})
		if _, err := st.CreateSSO(context.Background(), store.Scope{Operator: true}, store.SSOConnection{
			TenantID: uuid.MustParse(tid[slug]), Alias: "t-" + slug, Protocol: "oidc", DisplayName: slug,
			Config: map[string]string{}}); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(tenant string, level any, idp string) (int, map[string]any) {
		body := map[string]any{"user_id": bob.user, "email": bob.user.String()[24:] + "@example.test",
			"client_id": "devflow", "tenant": tenant}
		if level != nil {
			body["acr_level"] = level
		}
		if idp != "" {
			body["idp_alias"] = idp
		}
		return tokenContext(t, srv.URL, internalToken, body)
	}
	refused := func(what string, code int, out map[string]any) {
		t.Helper()
		if code != http.StatusForbidden || out["error"] != "access_denied" || out["error_description"] != "mfa_required" {
			t.Errorf("%s: %d %v, want mfa_required", what, code, out)
		}
	}
	issued := func(what, tenant string, code int, out map[string]any) {
		t.Helper()
		if code != http.StatusOK || out["tenant"] != tenant {
			t.Errorf("%s: %d %v, want a token for %s", what, code, out, tenant)
		}
	}
	code, out := ask("strict", 1, "")
	issued("before the policy", "strict", code, out)
	// the policy is turned on during the session
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid["strict"]+"/security-policy", map[string]any{"require_mfa": true})
	for _, level := range []int{-1, 0, 1} {
		code, out = ask("strict", level, "")
		refused("level below 2", code, out)
		code, out = ask(tid["strict"], level, "")
		refused("by id", code, out)
	}
	for _, level := range []int{2, 3} {
		code, out = ask("strict", level, "")
		issued("a second factor", "strict", code, out)
	}
	// strict is now the one used last: a request that names none is refused too, not moved elsewhere
	code, out = ask("", 1, "")
	refused("the default organisation", code, out)
	code, out = ask("@last", 1, "")
	refused("@last", code, out)
	code, out = ask("strict", 1, "t-strict")
	issued("through its own identity provider", "strict", code, out)
	for _, idp := range []string{"t-other", "google", "t-nobody"} {
		code, out = ask("strict", 1, idp)
		refused("through "+idp, code, out)
	}
	code, out = ask("open", 1, "")
	issued("an organisation without the rule", "open", code, out)
	// a realm without step-up sends no level: it cannot be asked of it (its sign-in policy still applies)
	code, out = ask("strict", nil, "")
	issued("no level", "strict", code, out)
	// an app that is not enabled says so rather than send the person to step up for nothing
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid["strict"]+"/apps/devflow", nil)
	if code, out = ask("strict", 1, ""); out["error_description"] != "app_not_enabled" {
		t.Errorf("not enabled: %d %v", code, out)
	}
}
