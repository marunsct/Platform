// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestRotateWebhookSecret (D7): an operator gives an endpoint a new signing secret, shown once; until the overlap
// ends the old one signs too, so a receiver holding either accepts; an overlap of 0 replaces it at once.
func TestRotateWebhookSecret(t *testing.T) {
	srv, _, _, pool := setupPool(t, func(s *api.Server) { s.SetOutbound(allowing(t, "127.0.0.1")) })
	store.AllowHTTPWebhooks = true
	t.Cleanup(func() { store.AllowHTTPWebhooks = false })
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	rc := &receiver{}
	hookSrv := httptest.NewServer(rc)
	t.Cleanup(hookSrv.Close)
	hook := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/webhooks", map[string]any{"url": hookSrv.URL})
	first := hook["secret"].(string)
	base := "/admin/v1/apps/devflow/webhooks/" + hook["id"].(string)
	ping := func(secret string) bool {
		t.Helper()
		rc.mu.Lock()
		rc.secret = []byte(secret)
		rc.mu.Unlock()
		return op.must(http.StatusOK, "POST", base+"/test", nil)["ok"] == true
	}

	// refused: not an operator, a bad overlap, an endpoint that does not exist, no body
	alice := client{t: t, srv: srv, user: ids.New()}
	alice.must(http.StatusForbidden, "POST", base+":rotate-secret", map[string]any{})
	op.must(http.StatusUnprocessableEntity, "POST", base+":rotate-secret", map[string]any{"overlap_seconds": -1})
	op.must(http.StatusUnprocessableEntity, "POST", base+":rotate-secret", map[string]any{"overlap_seconds": 604801})
	op.must(http.StatusNotFound, "POST", "/admin/v1/apps/devflow/webhooks/"+ids.New().String()+":rotate-secret",
		map[string]any{})
	op.must(http.StatusNotFound, "POST", "/admin/v1/apps/other/webhooks/"+hook["id"].(string)+":rotate-secret",
		map[string]any{})
	op.must(http.StatusBadRequest, "POST", base+":rotate-secret", nil)

	// the default overlap: a day, both secrets sign
	req, _ := http.NewRequest("POST", srv.URL+base+":rotate-secret", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("X-Matura-Dev-User", op.user.String())
	req.Header.Set("X-Matura-Dev-Operator", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var rotated map[string]any
	_ = json.NewDecoder(res.Body).Decode(&rotated)
	res.Body.Close()
	second, _ := rotated["secret"].(string)
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" || second == "" ||
		second == first {
		t.Fatalf("rotate: %d %q %v", res.StatusCode, res.Header.Get("Cache-Control"), rotated)
	}
	until, _ := time.Parse(time.RFC3339, rotated["previous_secret_expires_at"].(string))
	if d := time.Until(until); d < 23*time.Hour || d > 24*time.Hour {
		t.Errorf("the old secret signs until %v", until)
	}
	if !ping(first) || !ping(second) {
		t.Fatal("during the overlap a receiver holding either secret should accept")
	}
	listed := op.must(http.StatusOK, "GET", "/admin/v1/apps/devflow/webhooks", nil)["items"].([]any)[0].(map[string]any)
	if listed["secret"] != nil || listed["previous_secret_expires_at"] == nil {
		t.Errorf("listed: %v", listed)
	}

	// overlap 0: only the newest signs
	third := op.must(http.StatusOK, "POST", base+":rotate-secret", map[string]any{"overlap_seconds": 0})
	if third["previous_secret_expires_at"] != nil {
		t.Errorf("overlap 0 kept the old secret until %v", third["previous_secret_expires_at"])
	}
	if ping(second) || !ping(third["secret"].(string)) {
		t.Error("after a rotation without overlap only the new secret should sign")
	}
	var n int
	asOperator(t, pool, `SELECT count(*) FROM audit_event WHERE tenant_id IS NULL AND action = 'app.webhook.secret_rotated'
		AND position($1 IN data::text) = 0 AND position($2 IN data::text) = 0`, []any{second, third["secret"]}, &n)
	if n != 2 {
		t.Errorf("%d rotations recorded without their secrets, want 2", n)
	}
}
