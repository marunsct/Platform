// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// The isolation check over HTTP (ADR 0012 §8): who may queue one and read the evidence, and that an organisation
// never sees a run that belongs to the app.
func TestIsolationRunsAndEvidenceOverHTTP(t *testing.T) {
	srv, _, _, _ := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/dnotes", dataNotesManifest)
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/dnotes", nil)
	tokenOf := func(scopes ...string) string {
		return op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens",
			map[string]any{"name": "ci", "scopes": scopes})["secret"].(string)
	}
	reader, writer, narrow := tokenOf("data:read"), tokenOf("data:write", "data-logins:write"), tokenOf("readiness:read")

	// before a login exists there is nothing to check
	ev := op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/isolation", nil)
	svc := ev["services"].([]any)[0].(map[string]any)
	if ev["declared"] != true || svc["service"] != "main" || svc["has_login"] != false || svc["latest"] != nil ||
		svc["running"] != nil || svc["database_enforced"] != false || svc["protection"] != "app" ||
		len(svc["exceptions"].([]any)) != 0 {
		t.Fatalf("evidence: %v", ev)
	}
	op.must(http.StatusConflict, "POST", "/admin/v1/apps/dnotes/data/main/isolation-runs", nil)
	op.must(http.StatusNotFound, "GET", "/admin/v1/apps/nothing/isolation", nil)
	op.must(http.StatusNotFound, "POST", "/admin/v1/apps/nothing/data/main/isolation-runs", nil)

	if code, _ := withToken(t, srv, writer, "PUT", "/admin/v1/apps/dnotes/data/main/logins/check", checkLogin); code != http.StatusOK {
		t.Fatalf("login: %d", code)
	}
	// who may queue and who may read
	alice.must(http.StatusForbidden, "POST", "/admin/v1/apps/dnotes/data/main/isolation-runs", nil)
	alice.must(http.StatusForbidden, "GET", "/admin/v1/apps/dnotes/isolation", nil)
	for _, tok := range []string{narrow, reader} {
		if code, _ := withToken(t, srv, tok, "POST", "/admin/v1/apps/dnotes/data/main/isolation-runs", nil); code != http.StatusForbidden {
			t.Errorf("queued without data:write: %d", code)
		}
	}
	if code, _ := withToken(t, srv, narrow, "GET", "/admin/v1/apps/dnotes/isolation", nil); code != http.StatusForbidden {
		t.Errorf("read without data:read: %d", code)
	}
	if code, out := withToken(t, srv, reader, "GET", "/admin/v1/apps/dnotes/isolation", nil); code != http.StatusOK || out["declared"] != true {
		t.Errorf("read with data:read: %d %v", code, out)
	}
	code, run := withToken(t, srv, writer, "POST", "/admin/v1/apps/dnotes/data/main/isolation-runs", nil)
	if code != http.StatusAccepted || run["kind"] != "isolation" || run["state"] != "queued" || run["tenant_id"] != nil ||
		run["binding_id"] != nil || run["app"] != "dnotes" || run["service"] != "main" {
		t.Fatalf("queued: %d %v", code, run)
	}
	// a second ask returns the one that waits
	again := op.must(http.StatusAccepted, "POST", "/admin/v1/apps/dnotes/data/main/isolation-runs", nil)
	if again["id"] != run["id"] {
		t.Fatalf("a second run was queued: %v %v", run["id"], again["id"])
	}
	svc = op.must(http.StatusOK, "GET", "/admin/v1/apps/dnotes/isolation", nil)["services"].([]any)[0].(map[string]any)
	if svc["has_login"] != true || svc["running"] == nil || svc["running"].(map[string]any)["id"] != run["id"] || svc["latest"] != nil {
		t.Fatalf("evidence with a run waiting: %v", svc)
	}
	// the list and the run itself
	list := op.must(http.StatusOK, "GET", "/admin/v1/data-runs?kind=isolation&app=dnotes", nil)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["id"] != run["id"] {
		t.Fatalf("list: %v", list)
	}
	op.must(http.StatusOK, "GET", "/admin/v1/data-runs/"+run["id"].(string), nil)
	// an organisation sees nothing of it, whatever its id
	alice.must(http.StatusNotFound, "GET", "/v1/tenants/"+tid+"/apps/dnotes/data/runs/"+run["id"].(string), nil)
}
