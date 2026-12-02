// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// patchIfMatch sends a PATCH with If-Match: the version, quoted; it returns the status, the ETag and the body.
func patchIfMatch(c client, path string, version any, body any) (int, string, map[string]any) {
	c.t.Helper()
	req := c.request("PATCH", path, body)
	req.Header.Set("If-Match", `"`+versionText(version)+`"`)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, res.Header.Get("ETag"), out
}

func versionText(v any) string {
	switch v := v.(type) {
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case string:
		return v
	}
	return ""
}

// TestIfMatchOnVersionedResources (docs/review/2026-11-29-backend.md A12 item 2): workspaces, members and app roles
// carry a version; a change sent with an If-Match that is not it is refused with 412, one with it goes through and
// answers the new ETag.
func TestIfMatchOnVersionedResources(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid

	ws := owner.must(http.StatusCreated, "POST", base+"/workspaces", map[string]any{"name": "Research"})
	wsPath := base + "/workspaces/" + ws["id"].(string)
	if code, _, out := patchIfMatch(owner, wsPath, ws["version"].(float64)-1, map[string]any{"name": "R&D"}); code != http.StatusPreconditionFailed ||
		out["type"] != "urn:matura:problem:version-mismatch" {
		t.Fatalf("workspace with an old version: %d %v", code, out)
	}
	code, tag, out := patchIfMatch(owner, wsPath, ws["version"], map[string]any{"name": "R&D"})
	if code != http.StatusOK || out["name"] != "R&D" || tag != `"`+versionText(out["version"])+`"` {
		t.Fatalf("workspace with its version: %d %q %v", code, tag, out)
	}

	member := client{t: t, srv: srv, user: ids.New()}
	member.must(http.StatusOK, "GET", "/v1/me", nil)
	m := owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": member.user})
	mPath := base + "/members/" + member.user.String()
	if code, _, _ := patchIfMatch(owner, mPath, m["version"].(float64)+1, map[string]any{"tenant_role": "admin"}); code != http.StatusPreconditionFailed {
		t.Fatalf("member with another version: %d", code)
	}
	if code, tag, out := patchIfMatch(owner, mPath, m["version"], map[string]any{"tenant_role": "admin"}); code != http.StatusOK ||
		out["tenant_role"] != "admin" || tag == "" {
		t.Fatalf("member with its version: %d %q %v", code, tag, out)
	}
	if out := owner.must(http.StatusOK, "PATCH", mPath, map[string]any{"tenant_role": "member"}); out["tenant_role"] != "member" {
		t.Fatalf("without If-Match the change is made: %v", out)
	}

	var role map[string]any
	for _, r := range op.must(http.StatusOK, "GET", "/v1/apps/devflow/roles", nil)["items"].([]any) {
		if r.(map[string]any)["name"] == "operator" {
			role = r.(map[string]any)
		}
	}
	rolePath := "/admin/v1/apps/devflow/roles/operator"
	if code, _, _ := patchIfMatch(op, rolePath, role["version"].(float64)+5, map[string]any{"description": "Runs"}); code != http.StatusPreconditionFailed {
		t.Fatalf("role with another version: %d", code)
	}
	if code, _, out := patchIfMatch(op, rolePath, role["version"], map[string]any{"description": "Runs"}); code != http.StatusOK ||
		out["description"] != "Runs" {
		t.Fatalf("role with its version: %d %v", code, out)
	}
	if code, _, out := patchIfMatch(owner, wsPath, "not-a-version", map[string]any{"name": "X"}); code != http.StatusBadRequest {
		t.Fatalf("an If-Match that is no version: %d %v", code, out)
	}
}

// TestTenantPatchIsOneChange (A12 item 3): status and the assistant setting are changed on their own, so that a
// request never commits half of what it asked.
func TestTenantPatchIsOneChange(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	tid := op.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	path := "/v1/tenants/" + tid
	op.problem(http.StatusUnprocessableEntity, "invalid", "PATCH", path, map[string]any{"name": "Acme 2", "status": "suspended"})
	op.problem(http.StatusUnprocessableEntity, "invalid", "PATCH", path, map[string]any{"name": "Acme 2", "assistant": "off"})
	if got := op.must(http.StatusOK, "GET", path, nil); got["name"] != "Acme" || got["status"] != "active" {
		t.Fatalf("a refused request changed the organisation: %v", got)
	}
	if got := op.must(http.StatusOK, "PATCH", path, map[string]any{"status": "suspended", "reason": "test"}); got["status"] != "suspended" {
		t.Fatalf("status alone: %v", got)
	}
	if got := op.must(http.StatusOK, "PATCH", path, map[string]any{"name": "Acme 2", "plan": ""}); got["name"] != "Acme 2" {
		t.Fatalf("fields together: %v", got)
	}
}

// TestProblemTypesAreURNs (A12 item 4): every problem's type is urn:matura:problem:<name>.
func TestProblemTypesAreURNs(t *testing.T) {
	srv := setup(t)
	c := client{t: t, srv: srv, user: ids.New()}
	c.problem(http.StatusNotFound, "not-found", "GET", "/v1/tenants/"+ids.New().String(), nil)
	c.problem(http.StatusBadRequest, "bad-request", "GET", "/v1/tenants/"+ids.New().String()+"/exports?limit=x", nil)
	(client{t: t, srv: srv}).problem(http.StatusUnauthorized, "unauthenticated", "GET", "/v1/tenants", nil)
}
