// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestInstallationAuditShowsOperatorActions: what an operator does to a tenant with operator powers is in the
// installation's chain, so it can be reviewed without reading any tenant's log; what the tenant's own people do is
// not, and neither is anything the tenant keeps.
func TestInstallationAuditShowsOperatorActions(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	own := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "alices", "name": "Alice's"})["id"].(string)
	created := op.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme",
		"owner_email": "boss@acme.test"})["id"].(string)
	admin := "/admin/v1/tenants/" + created
	op.must(http.StatusOK, "POST", admin+"/owner-invitation", map[string]any{})
	op.must(http.StatusOK, "PATCH", "/v1/tenants/"+created, map[string]any{"name": "Acme Ltd"})
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/team", map[string]any{"name": "Team", "limits": map[string]any{}})
	op.must(http.StatusOK, "PUT", admin+"/plan", map[string]any{"plan": "team"})
	op.must(http.StatusOK, "POST", admin+":suspend", map[string]any{"reason": "unpaid"})
	op.must(http.StatusOK, "POST", admin+":resume", nil)
	op.must(http.StatusAccepted, "DELETE", admin+"?reason=asked", nil)
	op.must(http.StatusOK, "POST", admin+":restore", nil)
	rid := op.must(http.StatusCreated, "POST", admin+"/support-access", map[string]any{"reason": "ticket 7",
		"duration_minutes": 30})["id"].(string)
	op.must(http.StatusOK, "POST", admin+"/support-access/"+rid+":end", nil)
	op.must(http.StatusOK, "PUT", "/v1/tenants/"+created+"/security-policy", map[string]any{
		"allowed_email_domains": []string{"secret-domain.test"}, "ip_allowlist": []string{}})

	// the owner's own changes stay in the owner's log
	alice.must(http.StatusOK, "PATCH", "/v1/tenants/"+own, map[string]any{"name": "Hers"})
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+own+"/security-policy", map[string]any{"require_mfa": true})
	alice.must(http.StatusAccepted, "DELETE", "/v1/tenants/"+own, nil)
	alice.must(http.StatusOK, "POST", "/v1/tenants/"+own+":restore", nil)

	items := op.must(http.StatusOK, "GET", "/admin/v1/audit?tenant=installation&action=operator.&limit=1000", nil)["items"].([]any)
	var acts []string
	for i := len(items) - 1; i >= 0; i-- {
		e := items[i].(map[string]any)
		data, _ := json.Marshal(e["data"])
		act := e["action"].(string)
		if act == "operator.tenant.status.changed" {
			act += " " + e["data"].(map[string]any)["action"].(string)
		}
		acts = append(acts, act)
		actor := e["actor"].(map[string]any)
		if e["tenant_id"] != nil || actor["kind"] != "operator" || actor["id"] != op.user.String() ||
			e["target"] != "tenants/"+created {
			t.Errorf("%s: tenant %v actor %v target %v", act, e["tenant_id"], actor, e["target"])
		}
		for _, private := range []string{"boss@acme.test", "secret-domain.test"} {
			if strings.Contains(string(data), private) {
				t.Errorf("%s says %s: %s", act, private, data)
			}
		}
	}
	want := []string{"operator.tenant.created", "operator.owner_invitation.sent", "operator.tenant.renamed",
		"operator.tenant.plan.changed", "operator.tenant.status.changed suspend",
		"operator.tenant.status.changed resume", "operator.tenant.status.changed delete",
		"operator.tenant.status.changed restore", "operator.support_access.requested",
		"operator.support_access.ended", "operator.security_policy.updated"}
	if !slices.Equal(acts, want) {
		t.Fatalf("operator actions:\n %v\nwant\n %v", acts, want)
	}
	if v := op.must(http.StatusOK, "GET", "/admin/v1/audit:verify", nil); v["ok"] != true {
		t.Fatalf("installation chain: %v", v)
	}
}
