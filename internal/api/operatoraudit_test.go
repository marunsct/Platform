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
		"require_mfa": false, "allowed_email_domains": []string{"secret-domain.test"}, "ip_allowlist": []string{}})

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

// TestRefusalsCannotFloodTheAuditLog: however often a caller is refused, and however long the paths they send, the
// audit log gains a handful of rows that name the route, and the answer is the same refusal.
func TestRefusalsCannotFloodTheAuditLog(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	mallory := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	mallory.must(http.StatusOK, "GET", "/v1/me", nil)
	alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/members",
		map[string]any{"user_id": mallory.user, "tenant_role": "member"})

	type stored struct{ rows, target, data int }
	chain := func(tenant any) (s stored) {
		asOperator(t, pool, `SELECT count(*), coalesce(max(octet_length(target)), 0),
			coalesce(max(octet_length(data::text)), 0) FROM audit_event
			WHERE action = 'authz.denied' AND tenant_id IS NOT DISTINCT FROM $1::uuid`, []any{tenant},
			&s.rows, &s.target, &s.data)
		return s
	}
	const times, burst = 300, 5
	long := strings.Repeat("x", 4000)
	denied := series(t, `matura_denied_requests_total{reason="operator-only"}`)
	for range times {
		code, out := mallory.do("GET", "/admin/v1/"+long, nil)
		if code != http.StatusForbidden || out["type"] != "urn:matura:problem:operator-only" {
			t.Fatalf("%d %v", code, out)
		}
	}
	// every refusal is counted, those the log's limit left out too
	if got := series(t, `matura_denied_requests_total{reason="operator-only"}`) - denied; got != times {
		t.Fatalf("%v refusals counted, want %d", got, times)
	}
	// the burst, and what a minute's allowance adds while the loop runs
	if got := chain(nil); got.rows < 1 || got.rows > burst+1 || got.target > 512 || got.data > 512 {
		t.Fatalf("installation chain after %d refusals: %+v", times, got)
	}
	var target, path string
	asOperator(t, pool, `SELECT target, data->>'path' FROM audit_event WHERE action = 'authz.denied'
		AND tenant_id IS NULL LIMIT 1`, nil, &target, &path)
	if target != "/admin/v1/*" || len(path) != 256 || !strings.HasPrefix(path, "/admin/v1/xxx") {
		t.Fatalf("target %q, path of %d bytes", target, len(path))
	}

	for range times {
		mallory.must(http.StatusForbidden, "PUT", "/v1/tenants/"+aid+"/apps/"+long, nil)
	}
	if got := chain(aid); got.rows < 1 || got.rows > burst+1 || got.target > 512 || got.data > 512 {
		t.Fatalf("tenant chain after %d refusals: %+v", times, got)
	}
	asOperator(t, pool, `SELECT target FROM audit_event WHERE action = 'authz.denied' AND tenant_id = $1 LIMIT 1`,
		[]any{aid}, &target)
	if target != "/v1/tenants/{tid}/apps/{app}" {
		t.Fatalf("target %q", target)
	}
	// one caller's allowance does not silence another's refusals
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "GET", "/v1/me", nil)
	alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/members",
		map[string]any{"user_id": bob.user, "tenant_role": "member"})
	before := chain(aid).rows
	bob.must(http.StatusForbidden, "GET", "/v1/tenants/"+aid+"/audit", nil)
	if got := chain(aid).rows; got != before+1 {
		t.Fatalf("another caller's refusal: %d rows, had %d", got, before)
	}
	if v := op.must(http.StatusOK, "GET", "/admin/v1/audit:verify", nil); v["ok"] != true {
		t.Fatalf("installation chain: %v", v)
	}
}

// TestUnmatchedRequestsAreProblems: a path or method the API does not have is answered like its other errors.
func TestUnmatchedRequestsAreProblems(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	secret := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/secrets", map[string]any{"label": "b"})["secret"].(string)
	for _, c := range []struct {
		method, path string
		app          bool
		status       int
		allow        string
	}{
		{"GET", "/v1/nothing", false, 404, ""},
		{"GET", "/admin/v1/nothing", false, 404, ""},
		{"DELETE", "/v1/me/tenants", false, 405, "GET, HEAD"},
		{"GET", "/v1/apps/devflow/nothing", true, 404, ""},
		{"DELETE", "/v1/apps/devflow/snapshot", true, 405, "GET, HEAD"},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, nil)
		if c.app {
			req.SetBasicAuth("devflow", secret)
		} else {
			req.Header.Set("X-Matura-Dev-User", op.user.String())
			req.Header.Set("X-Matura-Dev-Operator", "true")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		err = json.NewDecoder(res.Body).Decode(&doc)
		res.Body.Close()
		if res.StatusCode != c.status || err != nil || res.Header.Get("Content-Type") != "application/problem+json" ||
			doc["status"] != float64(c.status) || res.Header.Get("Allow") != c.allow {
			t.Errorf("%s %s: %d %q Allow %q %v (%v)", c.method, c.path, res.StatusCode,
				res.Header.Get("Content-Type"), res.Header.Get("Allow"), doc, err)
		}
	}
}
