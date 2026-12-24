// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

// TestIPAllowlistIsTheOwners (TS9): the allow-list binds the owners too, so only they (and operators) change it: an
// admin cannot shut them out by narrowing it to their own address. Admins still change the rest of the policy. The
// test's requests come through a trusted proxy, each person from an address of their own.
func TestIPAllowlistIsTheOwners(t *testing.T) {
	srv, _, _, pool := setupPool(t, func(s *api.Server) {
		s.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")})
	})
	const annAt, malloryAt = "203.0.113.10", "198.51.100.7"
	ann := client{t: t, srv: srv, user: ids.New(), from: annAt}
	mallory := client{t: t, srv: srv, user: ids.New(), from: malloryAt}
	op := client{t: t, srv: srv, user: ids.New(), op: true, from: "192.0.2.1"}
	mallory.must(http.StatusOK, "GET", "/v1/me", nil)
	tid := ann.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	policy := base + "/security-policy"
	ann.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": mallory.user, "tenant_role": "admin"})
	list := func(entries ...string) map[string]any {
		return map[string]any{"require_mfa": false, "ip_allowlist": entries}
	}
	annReads := func(when string) {
		t.Helper()
		if code, out := ann.do("GET", base+"/members", nil); code != http.StatusOK {
			t.Errorf("%s the owner is shut out: %d %v", when, code, out)
		}
	}

	if code, out := mallory.do("PUT", policy, list(malloryAt)); code != http.StatusForbidden {
		t.Errorf("an admin set the allow-list to their own address: %d %v", code, out)
	}
	annReads("after an admin's allow-list")
	// the rest of the policy is the admins' too
	mallory.must(http.StatusOK, "PUT", policy, map[string]any{"require_mfa": true})

	ann.must(http.StatusOK, "PUT", policy, list(annAt, malloryAt))
	for what, body := range map[string]map[string]any{
		"emptied":  list(),
		"narrowed": list(malloryAt),
		"widened":  list(annAt, malloryAt, "192.0.2.0/24"),
		"left out": {"require_mfa": true}, // a policy is replaced whole: no list is an empty one
	} {
		if code, out := mallory.do("PUT", policy, body); code != http.StatusForbidden {
			t.Errorf("an admin %s the allow-list: %d %v", what, code, out)
		}
	}
	// sending the list back as it is, in any order, with something else changed
	got := mallory.must(http.StatusOK, "PUT", policy, map[string]any{"require_mfa": false,
		"ip_allowlist": []string{malloryAt + "/32", annAt}})
	if got["require_mfa"] != false {
		t.Fatalf("policy: %v", got)
	}
	annReads("after an admin's change of the rest")

	// the list as the admin read it, changed by the owner meanwhile
	code := whileTenantLocked(t, pool, tid, func(exec func(string, ...any)) {
		exec(`UPDATE security_policy SET ip_allowlist = '{203.0.113.10/32}' WHERE tenant_id = $1`, tid)
	}, func() int {
		code, _ := mallory.do("PUT", policy, list(annAt, malloryAt))
		return code
	})
	if code != http.StatusForbidden {
		t.Errorf("an admin put themself back on the list: %d", code)
	}

	// operators lift it, and owners change it
	op.must(http.StatusOK, "PUT", policy, list())
	ann.must(http.StatusOK, "PUT", policy, list(annAt))
	ann.must(http.StatusOK, "PUT", policy, list())
}
