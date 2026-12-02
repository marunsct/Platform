// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

// TestOperatorSecondFactorToldToKeycloak: the sign-in policy's answer and the condition's route say whether the
// installation's operators need a second factor, so that Keycloak stops asking when it is off (access features §1.4).
func TestOperatorSecondFactorToldToKeycloak(t *testing.T) {
	for _, tc := range []struct {
		required bool
		want     string
	}{{true, "required"}, {false, "off"}} {
		srv, _, _, _ := setupPool(t, func(s *api.Server) { s.RequireOperatorSecondFactor(tc.required) })
		user := client{t: t, srv: srv, user: ids.New()}
		user.must(http.StatusOK, "GET", "/v1/me", nil) // the account exists
		code, out := internalCall(t, srv.URL, "/internal/v1/sign-in-policy",
			map[string]any{"user_id": user.user, "method": "password"})
		if code != http.StatusOK || out["operator_second_factor"] != tc.want || out["mfa_required"] != false {
			t.Fatalf("required=%v: sign-in policy %d %v", tc.required, code, out)
		}
		code, out = internalCall(t, srv.URL, "/internal/v1/operator-second-factor", map[string]any{})
		if code != http.StatusOK || out["operator_second_factor"] != tc.want {
			t.Fatalf("required=%v: operator-second-factor %d %v", tc.required, code, out)
		}
		op := client{t: t, srv: srv, user: ids.New(), op: true}
		if got := op.must(http.StatusOK, "GET", "/admin/v1/stats", nil); got["operator_second_factor"] != tc.want ||
			got["social"].(map[string]any)["google"] != "off" {
			t.Fatalf("required=%v: stats %v", tc.required, got)
		}
	}
	srv := setup(t)
	if code, _ := internalCall(t, srv.URL, "/internal/v1/operator-second-factor", map[string]any{"x": 1}); code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", code)
	}
	// built now (social.go, TestSocialLoginRules): a question without a provider is refused as malformed
	if code, _ := internalCall(t, srv.URL, "/internal/v1/social-login", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("social-login without a provider: %d", code)
	}
}

// TestTurningTheSecondFactorRuleOffIsTheOwners: an admin may turn require_mfa on but not off (decision D1).
func TestTurningTheSecondFactorRuleOffIsTheOwners(t *testing.T) {
	srv := setup(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	admin := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	admin.must(http.StatusOK, "GET", "/v1/me", nil)
	owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
		map[string]any{"user_id": admin.user, "tenant_role": "admin"})
	policy := func(on bool) map[string]any {
		return map[string]any{"require_mfa": on, "allowed_email_domains": []string{}, "ip_allowlist": []string{}}
	}
	admin.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/security-policy", policy(true))
	admin.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/security-policy", policy(true)) // leaving it on
	if code, out := admin.do("PUT", "/v1/tenants/"+tid+"/security-policy", policy(false)); code != http.StatusForbidden {
		t.Fatalf("admin turned require_mfa off: %d %v", code, out)
	}
	if got := owner.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/security-policy", nil); got["require_mfa"] != true {
		t.Fatalf("after the refusal: %v", got)
	}
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/security-policy", policy(false))
	admin.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/security-policy", policy(false)) // off stays off
}
