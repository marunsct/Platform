// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestPutSaysItsSwitches: a PUT of retention or of the security policy that leaves out legal_hold or require_mfa, or
// sends null, is 422 naming the field, and what is stored stays; said explicitly, both are turned off.
func TestPutSaysItsSwitches(t *testing.T) {
	srv := setup(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	base := "/v1/tenants/" + owner.must(http.StatusCreated, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	for _, c := range []struct {
		path, field string
		on, partial map[string]any
		off         map[string]any
	}{
		{"/retention", "legal_hold", map[string]any{"retention_days": 90, "legal_hold": true, "legal_hold_reason": "case 14"},
			map[string]any{"retention_days": 365}, map[string]any{"retention_days": 365, "legal_hold": false}},
		{"/security-policy", "require_mfa", map[string]any{"require_mfa": true, "session_max_age": 3600},
			map[string]any{"session_max_age": 7200}, map[string]any{"require_mfa": false}},
	} {
		before := owner.must(http.StatusOK, "PUT", base+c.path, c.on)
		withNull := map[string]any{c.field: nil}
		for k, v := range c.partial {
			withNull[k] = v
		}
		for _, body := range []map[string]any{c.partial, withNull} {
			code, out := owner.do("PUT", base+c.path, body)
			if detail, _ := out["detail"].(string); code != http.StatusUnprocessableEntity ||
				out["type"] != "urn:matura:problem:invalid" || !strings.Contains(detail, c.field) {
				t.Errorf("PUT %s %v: %d %v", c.path, body, code, out)
			}
		}
		if now := owner.must(http.StatusOK, "GET", base+c.path, nil); now[c.field] != true || now["version"] != before["version"] {
			t.Errorf("%s changed: %v", c.path, now)
		}
		if out := owner.must(http.StatusOK, "PUT", base+c.path, c.off); out[c.field] != false {
			t.Errorf("%s turned off: %v", c.path, out)
		}
	}
}
