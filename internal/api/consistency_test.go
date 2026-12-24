// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	// a single read answers the version that the change takes: after a 412 the client reads the resource again
	op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/roles", map[string]any{"name": "viewer", "permissions": []string{"run.start"}})
	for _, c := range []struct {
		by    client
		path  string
		patch map[string]any
	}{
		{owner, wsPath, map[string]any{"name": "Lab"}},
		{owner, mPath, map[string]any{"tenant_role": "admin"}},
		{op, "/admin/v1/apps/devflow/roles/viewer", map[string]any{"description": "Reads"}},
	} {
		res, err := http.DefaultClient.Do(c.by.request("GET", c.path, nil))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		_ = json.NewDecoder(res.Body).Decode(&got)
		res.Body.Close()
		tag := res.Header.Get("ETag")
		if res.StatusCode != http.StatusOK || tag == "" || tag != `"`+versionText(got["version"])+`"` {
			t.Errorf("GET %s: %d %q %v", c.path, res.StatusCode, tag, got)
			continue
		}
		if code, now, out := patchIfMatch(c.by, c.path, strings.Trim(tag, `"`), c.patch); code != http.StatusOK || now == tag {
			t.Errorf("PATCH %s with the ETag read: %d %q %v", c.path, code, now, out)
		}
		if code, _, _ := patchIfMatch(c.by, c.path, strings.Trim(tag, `"`), c.patch); code != http.StatusPreconditionFailed {
			t.Errorf("PATCH %s with the ETag of before: %d", c.path, code)
		}
	}
	member.must(http.StatusOK, "GET", mPath, nil) // any member reads what the lists show them
	member.must(http.StatusOK, "GET", wsPath, nil)
	member.must(http.StatusForbidden, "GET", "/admin/v1/apps/devflow/roles/viewer", nil)
	for _, path := range []string{base + "/members/", base + "/workspaces/"} {
		owner.must(http.StatusNotFound, "GET", path+ids.New().String(), nil)
	}
	op.must(http.StatusNotFound, "GET", "/admin/v1/apps/devflow/roles/nope", nil)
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

// TestIfMatchHasAnETagToTake: every operation of the document that takes If-Match has a GET that answers the ETag, and
// says so of its own answer.
func TestIfMatchHasAnETagToTake(t *testing.T) {
	doc := loadOpenAPI(t)
	paths := doc["paths"].(map[string]any)
	// operations on the tenant record under another path
	readAt := func(path string) string {
		if rest, ok := strings.CutPrefix(path, "/admin/v1/tenants/{tid}"); ok && (rest == "" || rest[0] == ':') {
			return "/v1/tenants/{tid}"
		}
		return path
	}
	tagged := func(op any, status string) bool {
		res, _ := op.(map[string]any)["responses"].(map[string]any)[status].(map[string]any)
		headers, _ := res["headers"].(map[string]any)
		return headers["ETag"] != nil
	}
	seen := 0
	for path, item := range paths {
		for method, op := range item.(map[string]any) {
			o, ok := op.(map[string]any)
			if !ok {
				continue
			}
			params, _ := o["parameters"].([]any)
			if !slices.ContainsFunc(params, func(p any) bool {
				return p.(map[string]any)["$ref"] == "#/components/parameters/IfMatch"
			}) {
				continue
			}
			seen++
			get := paths[readAt(path)].(map[string]any)["get"]
			if get == nil || !tagged(get, "200") {
				t.Errorf("%s %s takes If-Match, and GET %s answers no ETag", method, path, readAt(path))
			}
			for _, status := range []string{"200", "202"} {
				if _, answers := o["responses"].(map[string]any)[status]; answers && method != "delete" && !tagged(op, status) {
					t.Errorf("%s %s declares no ETag on its %s", method, path, status)
				}
			}
		}
	}
	if seen < 15 {
		t.Fatalf("only %d operations take If-Match", seen)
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
