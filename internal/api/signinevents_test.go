// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
)

// TestSignInEvents (B6): a sign-in Keycloak reports is recorded in the log of the organisation it was for, else of each
// organisation of the person's that has the client's app, else (and for unknown accounts) in the installation log;
// failures are limited per account and, for unknown accounts, per address.
func TestSignInEvents(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	var clientID string
	for _, a := range alice.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any) {
		if a.(map[string]any)["slug"] == "devflow" {
			clientID = a.(map[string]any)["client_id"].(string)
		}
	}
	if clientID == "" {
		t.Fatal("no client id for the app")
	}
	newTenant := func(c client, slug string) string {
		return c.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": slug, "name": slug})["id"].(string)
	}
	acme, globex, initech := newTenant(alice, "acme"), newTenant(alice, "globex"), newTenant(bob, "initech")
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+acme+"/apps/devflow", nil)
	bob.must(http.StatusOK, "PUT", "/v1/tenants/"+initech+"/apps/devflow", nil)

	post := func(want int, body map[string]any) {
		t.Helper()
		if code, out := internalCall(t, srv.URL, "/internal/v1/sign-in-events", body); code != want {
			t.Fatalf("%v: %d %v, want %d", body, code, out, want)
		}
	}
	// where each kind of event went: the number of events of action in each log since the last look
	type counts map[string]int
	seen := map[string]int{}
	look := func(action string) counts {
		t.Helper()
		out := counts{}
		for name, chain := range map[string]string{"acme": acme, "globex": globex, "initech": initech,
			"installation": uuid.Nil.String()} {
			var n int
			asOperator(t, pool, `SELECT count(*) FROM audit_event WHERE action = $1
				AND coalesce(tenant_id, '00000000-0000-0000-0000-000000000000') = $2`, []any{action, chain}, &n)
			if d := n - seen[action+name]; d > 0 {
				out[name] = d
			}
			seen[action+name] = n
		}
		return out
	}
	expect := func(what, action string, want counts) {
		t.Helper()
		got := look(action)
		if len(got) != len(want) {
			t.Errorf("%s: %v, want %v", what, got, want)
			return
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %v, want %v", what, got, want)
			}
		}
	}

	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": alice.user, "client_id": clientID,
		"ip": "203.0.113.7", "time": "2026-12-01T10:00:00Z"})
	expect("a sign-in to the app", "user.signed_in", counts{"acme": 1})
	var actor, ip, email string
	asOperator(t, pool, `SELECT actor_id::text, ip, coalesce(actor_email, '') FROM audit_event
		WHERE action = 'user.signed_in' AND tenant_id = $1`, []any{acme}, &actor, &ip, &email)
	if actor != alice.user.String() || ip != "203.0.113.7" || email == "" {
		t.Errorf("recorded as %s from %s (%q)", actor, ip, email)
	}
	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": alice.user, "client_id": clientID,
		"tenant": "globex"})
	expect("a sign-in for the organisation named", "user.signed_in", counts{"globex": 1})
	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": alice.user, "client_id": clientID,
		"tenant": initech})
	expect("an organisation she is not in", "user.signed_in", counts{"acme": 1})
	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": alice.user, "client_id": "matura-console"})
	expect("the portal", "user.signed_in", counts{"acme": 1, "globex": 1})
	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": alice.user, "client_id": "some-other-client"})
	expect("a client of no organisation of hers", "user.signed_in", counts{"installation": 1})
	post(http.StatusNoContent, map[string]any{"type": "LOGOUT", "user_id": bob.user, "client_id": clientID})
	expect("a sign-out", "user.signed_out", counts{"initech": 1})
	post(http.StatusNoContent, map[string]any{"type": "LOGOUT", "user_id": alice.user})
	expect("a sign-out of the whole session", "user.signed_out", counts{"acme": 1, "globex": 1})
	post(http.StatusNoContent, map[string]any{"type": "CODE_TO_TOKEN_ERROR", "user_id": bob.user, "client_id": clientID,
		"tenant": "acme", "error": "access_denied"})
	expect("a token refused after the sign-in", "user.sign_in_failed", counts{"initech": 1})
	var stage string
	asOperator(t, pool, `SELECT data->>'stage' FROM audit_event WHERE action = 'user.sign_in_failed'
		AND tenant_id = $1`, []any{initech}, &stage)
	if stage != "token" {
		t.Errorf("stage %q", stage)
	}

	// failures: per account, and for unknown accounts per address and in all
	limited := 0
	for range 30 {
		code, _ := internalCall(t, srv.URL, "/internal/v1/sign-in-events", map[string]any{"type": "LOGIN_ERROR",
			"user_id": alice.user, "client_id": clientID, "error": "invalid_user_credentials", "ip": "198.51.100.1"})
		if code == http.StatusTooManyRequests {
			limited++
		}
	}
	if got := look("user.sign_in_failed"); limited == 0 || got["acme"] != 30-limited || got["acme"] > 20 {
		t.Errorf("failures of one account: %d refused, %v recorded", limited, got)
	}
	post(http.StatusNoContent, map[string]any{"type": "LOGIN_ERROR", "user_id": bob.user, "client_id": clientID,
		"error": "invalid_user_credentials"})
	expect("another account's failure", "user.sign_in_failed", counts{"initech": 1})
	limited = 0
	for range 25 {
		code, _ := internalCall(t, srv.URL, "/internal/v1/sign-in-events", map[string]any{"type": "LOGIN_ERROR",
			"client_id": clientID, "error": "user_not_found", "ip": "192.0.2.9"})
		if code == http.StatusTooManyRequests {
			limited++
		}
	}
	if got := look("user.sign_in_failed"); limited == 0 || got["installation"] != 25-limited || len(got) != 1 {
		t.Errorf("failures of unknown accounts: %d refused, %v recorded", limited, got)
	}
	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": ids.New(), "client_id": clientID})
	expect("an account maturad does not know", "user.signed_in", counts{"installation": 1})

	// refused: another type, an unknown field, no internal token
	post(http.StatusBadRequest, map[string]any{"type": "REFRESH_TOKEN", "user_id": alice.user})
	post(http.StatusBadRequest, map[string]any{"type": "LOGIN", "username": "alice"})
	req, _ := http.NewRequest("POST", srv.URL+"/internal/v1/sign-in-events", nil)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without the internal token: %v %v", res.StatusCode, err)
	}
	// readable in the organisation's own log
	items := alice.must(http.StatusOK, "GET", "/v1/tenants/"+acme+"/audit?action=user.sign", nil)["items"].([]any)
	if len(items) < 3 {
		t.Errorf("the organisation's log has %d sign-in events", len(items))
	}
}
