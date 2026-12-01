// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/ratelimit"
)

// withToken calls srv with an operator token (or any bearer value).
func withToken(t *testing.T, srv *httptest.Server, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, srv.URL+path, r)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// TestOperatorTokens (E5): an operator makes a scoped token from their own sign-in, shown once and kept nowhere; it
// reaches the routes of its scopes and no others, never makes tokens, and stops when revoked or expired; what it does
// is recorded under the token.
func TestOperatorTokens(t *testing.T) {
	srv, _, _, pool := setupPool(t, func(s *api.Server) {
		s.SetRateLimits(api.RateLimits{AuthFailures: ratelimit.Limit{Rate: 0.01, Burst: 5}})
	})
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)

	// only an operator, and only from a person's own sign-in
	alice.must(http.StatusForbidden, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "ci",
		"scopes": []string{"readiness:read"}})
	req, _ := http.NewRequest("POST", srv.URL+"/admin/v1/operator-tokens",
		strings.NewReader(`{"name":"ci","scopes":["readiness:read"]}`))
	req.Header.Set("X-Matura-Dev-User", ids.New().String())
	req.Header.Set("X-Matura-Dev-Operator", "true")
	req.Header.Set("X-Matura-Dev-Second-Factor", "false")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("an operator without a second factor: %v %v", res.StatusCode, err)
	}
	for _, bad := range []map[string]any{
		{"name": "", "scopes": []string{"readiness:read"}},
		{"name": "ci", "scopes": []string{}},
		{"name": "ci", "scopes": []string{"everything"}},
		{"name": "ci", "scopes": []string{"audit:read"}, "expires_at": time.Now().Add(91 * 24 * time.Hour)},
		{"name": "ci", "scopes": []string{"audit:read"}, "expires_at": time.Now().Add(-time.Minute)},
	} {
		op.must(http.StatusUnprocessableEntity, "POST", "/admin/v1/operator-tokens", bad)
	}

	// made with an Idempotency-Key: the response is not kept
	body, _ := json.Marshal(map[string]any{"name": "release pipeline", "scopes": []string{"readiness:read", "tenants:read"}})
	req, _ = http.NewRequest("POST", srv.URL+"/admin/v1/operator-tokens", bytes.NewReader(body))
	req.Header.Set("X-Matura-Dev-User", op.user.String())
	req.Header.Set("X-Matura-Dev-Operator", "true")
	req.Header.Set("Idempotency-Key", "make-token-1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var made map[string]any
	_ = json.NewDecoder(res.Body).Decode(&made)
	res.Body.Close()
	token, _ := made["secret"].(string)
	if res.StatusCode != http.StatusCreated || res.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(token, "mop_") || len(token) != 47 {
		t.Fatalf("made: %d %q %v", res.StatusCode, res.Header.Get("Cache-Control"), made)
	}
	if exp, _ := time.Parse(time.RFC3339, made["expires_at"].(string)); time.Until(exp) < 89*24*time.Hour ||
		time.Until(exp) > 90*24*time.Hour {
		t.Errorf("expires %v, want in 90 days", exp)
	}
	var stored int
	asOperator(t, pool, `SELECT count(*) FROM idempotency_key WHERE position(convert_to($1, 'UTF8') IN
		coalesce(response, ''::bytea)) > 0`, []any{token}, &stored)
	var inLog int
	asOperator(t, pool, `SELECT count(*) FROM audit_event WHERE data::text LIKE '%' || $1 || '%'`, []any{token}, &inLog)
	if stored != 0 || inLog != 0 {
		t.Errorf("the token is kept: %d idempotency rows, %d audit events", stored, inLog)
	}
	list := op.must(http.StatusOK, "GET", "/admin/v1/operator-tokens", nil)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["secret"] != nil ||
		list[0].(map[string]any)["created_by"] != op.user.String() {
		t.Fatalf("list: %v", list)
	}
	tokID := made["id"].(string)

	// its scopes' routes, and no others
	if code, out := withToken(t, srv, token, "GET", "/admin/v1/readiness", nil); code != http.StatusOK {
		t.Errorf("readiness:read: %d %v", code, out)
	}
	if code, out := withToken(t, srv, token, "GET", "/v1/tenants/"+tid, nil); code != http.StatusOK || out["id"] != tid {
		t.Errorf("tenants:read on the tenant: %d %v", code, out)
	}
	if code, out := withToken(t, srv, token, "GET", "/admin/v1/tenants", nil); code != http.StatusOK {
		t.Errorf("tenants:read on the list: %d %v", code, out)
	}
	for _, r := range []struct {
		method, path string
		body         any
		scope        any
	}{
		{"PATCH", "/v1/tenants/" + tid, map[string]any{"name": "Taken"}, "tenants:write"},
		{"POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test", "passed": true}, "evidence:write"},
		{"GET", "/admin/v1/audit", nil, "audit:read"},
		{"GET", "/admin/v1/operator-tokens", nil, nil},
		{"POST", "/admin/v1/operator-tokens", map[string]any{"name": "more", "scopes": []string{"audit:read"}}, nil},
		{"GET", "/admin/v1/users", nil, nil},
		{"GET", "/v1/me", nil, nil},
		{"GET", "/v1/tenants/" + tid + "/members", nil, nil},
		{"POST", "/v1/tenants", map[string]any{"slug": "mine", "name": "Mine"}, nil},
	} {
		code, out := withToken(t, srv, token, r.method, r.path, r.body)
		if code != http.StatusForbidden || !strings.HasSuffix(out["type"].(string), ":operator-token-scope") ||
			out["scope"] != r.scope {
			t.Errorf("%s %s: %d %v, want 403 operator-token-scope naming %v", r.method, r.path, code, out, r.scope)
		}
	}
	if code, _ := withToken(t, srv, token, "GET", "/v1/tenants/"+tid+"/audit", nil); code != http.StatusForbidden {
		t.Errorf("the tenant's own log: %d", code)
	}

	// what it does is recorded under it, and its first use once
	writer := op.must(http.StatusCreated, "POST", "/admin/v1/operator-tokens", map[string]any{"name": "backups",
		"scopes": []string{"evidence:write", "tenants:write"}})
	wtoken := writer["secret"].(string)
	code, ev := withToken(t, srv, wtoken, "POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test",
		"passed": true})
	if code != http.StatusCreated || ev["recorded_by"] != writer["id"] {
		t.Fatalf("evidence: %d %v", code, ev)
	}
	if code, out := withToken(t, srv, wtoken, "POST", "/admin/v1/tenants/"+tid+":suspend",
		map[string]any{"reason": "unpaid"}); code != http.StatusOK {
		t.Fatalf("suspend: %d %v", code, out)
	}
	var kind, actor string
	asOperator(t, pool, `SELECT actor_kind, actor_id::text FROM audit_event WHERE tenant_id IS NULL
		AND action = 'operator.tenant.status.changed' ORDER BY id DESC LIMIT 1`, nil, &kind, &actor)
	if kind != "operator-token" || actor != writer["id"] {
		t.Errorf("the operator's record of the suspension: %s %s", kind, actor)
	}
	var first int
	asOperator(t, pool, `SELECT count(*) FROM audit_event WHERE action = 'operator_token.used_first'
		AND target = 'installation/operator-tokens/' || $1`, []any{writer["id"]}, &first)
	if first != 1 {
		t.Errorf("first use recorded %d times", first)
	}

	// revoked and expired tokens stop at once
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/operator-tokens/"+tokID, nil)
	op.must(http.StatusNotFound, "DELETE", "/admin/v1/operator-tokens/"+tokID, nil)
	if code, _ := withToken(t, srv, token, "GET", "/admin/v1/readiness", nil); code != http.StatusUnauthorized {
		t.Errorf("revoked: %d", code)
	}
	var n int
	asOperator(t, pool, `WITH u AS (UPDATE operator_token SET created_at = now() - interval '2 days',
		expires_at = now() - interval '1 second' WHERE id = $1 RETURNING 1) SELECT count(*) FROM u`,
		[]any{writer["id"]}, &n)
	if code, _ := withToken(t, srv, wtoken, "POST", "/admin/v1/evidence", map[string]any{"kind": "restore-test",
		"passed": true}); code != http.StatusUnauthorized || n != 1 {
		t.Errorf("expired: %d", code)
	}
	var actions []string
	for _, e := range op.must(http.StatusOK, "GET", "/admin/v1/audit?tenant=installation&action=operator_token.",
		nil)["items"].([]any) {
		actions = append(actions, e.(map[string]any)["action"].(string))
	}
	if got := strings.Join(actions, " "); got != "operator_token.revoked operator_token.used_first "+
		"operator_token.created operator_token.used_first operator_token.created" {
		t.Errorf("recorded: %s", got)
	}

	// a wrong token is refused, and guessing is limited by address
	limited := false
	for i := 0; i < 10 && !limited; i++ {
		code, _ := withToken(t, srv, "mop_"+strings.Repeat("x", 43), "GET", "/admin/v1/readiness", nil)
		switch code {
		case http.StatusUnauthorized:
		case http.StatusTooManyRequests:
			limited = true
		default:
			t.Fatalf("a wrong token: %d", code)
		}
	}
	if !limited {
		t.Error("wrong tokens are not limited")
	}
}
