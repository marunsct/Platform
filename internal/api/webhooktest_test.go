// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestWebhookTestCallFollowsTheOutboundPolicy (technical specification §9.5): the test call reaches public addresses
// and those the operator allowed. An operator token is told the class of a failure and nothing about the network; an
// operator who signed in reads the error.
func TestWebhookTestCallFollowsTheOutboundPolicy(t *testing.T) {
	srv, _, _, _ := setupPool(t, func(s *api.Server) { s.SetOutbound(allowing(t, "127.0.0.1")) })
	store.AllowHTTPWebhooks = true
	t.Cleanup(func() { store.AllowHTTPWebhooks = false })
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	token := op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens",
		map[string]any{"name": "ci", "scopes": []string{"apps:write"}})["secret"].(string)

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	t.Cleanup(broken.Close)
	fine := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(fine.Close)
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	for _, c := range []struct {
		url, class, text string
		status           float64
	}{
		{fine.URL, "", "", 200},
		{broken.URL, "status", "receiver answered 500", 500},
		{"http://169.254.169.254/latest/meta-data", "refused", "MATURA_OUTBOUND_ALLOW", 0},
		{"http://10.1.2.3:5432/", "refused", "MATURA_OUTBOUND_ALLOW", 0},
		{untrusted.URL, "tls", "certificate", 0},
		{closed.URL, "unreachable", "connection refused", 0},
	} {
		path := "/admin/v1/apps/devflow/webhooks/" + op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/webhooks",
			map[string]any{"url": c.url})["id"].(string) + "/test"
		seen := op.must(http.StatusOK, "POST", path, nil)
		text, _ := seen["error"].(string)
		if seen["ok"] != (c.class == "") || seen["status"] != c.status || !strings.Contains(text, c.text) {
			t.Errorf("%s, to an operator: %v", c.url, seen)
		}
		code, out := withToken(t, srv, token, "POST", path, nil)
		class, _ := out["error"].(string)
		if code != http.StatusOK || out["ok"] != (c.class == "") || out["status"] != c.status || class != c.class {
			t.Errorf("%s, to a token: %d %v, want the class %q", c.url, code, out, c.class)
		}
	}
}
