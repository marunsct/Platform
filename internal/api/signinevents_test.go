// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/metrics/stats"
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
	for _, a := range op.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any) {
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
	post(http.StatusNoContent, map[string]any{"type": "LOGIN", "user_id": alice.user, "client_id": "matura-cli"})
	expect("the command line", "user.signed_in", counts{"acme": 1, "globex": 1})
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

// TestSignInEventsInOnePost: the listener sends what waits in one post. Each event is recorded or, above the limit on
// failures, refused by itself; an answer that took only the first ones says how many, so that the rest are sent again.
func TestSignInEventsInOnePost(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	alice := ids.New() // maturad does not know her: everything goes to the installation log
	const path = "/internal/v1/sign-in-events"
	recorded := func(action string) (n int) {
		t.Helper()
		asOperator(t, pool, `SELECT count(*) FROM audit_event WHERE action = $1 AND tenant_id IS NULL`, []any{action}, &n)
		return n
	}
	post := func(events []any, taken, refused int) {
		t.Helper()
		code, out := internalCall(t, srv.URL, path, events)
		if code != http.StatusOK || out["taken"] != float64(taken) || out["refused"] != float64(refused) {
			t.Fatalf("%d events: %d %v, want %d taken, %d refused", len(events), code, out, taken, refused)
		}
	}
	login := map[string]any{"type": "LOGIN", "user_id": alice, "client_id": "notes", "ip": "203.0.113.7"}
	logout := map[string]any{"type": "LOGOUT", "user_id": alice, "client_id": "notes"}
	failed := map[string]any{"type": "LOGIN_ERROR", "client_id": "notes", "error": "user_not_found", "ip": "192.0.2.9"}

	events := []any{login}
	for range 30 {
		events = append(events, failed)
	}
	events = append(events, logout)
	code, out := internalCall(t, srv.URL, path, events)
	refused, _ := out["refused"].(float64)
	if code != http.StatusOK || out["taken"] != float64(32) || refused < 1 || refused > 10 {
		t.Fatalf("a post with 30 failures: %d %v", code, out)
	}
	if in, no, done := recorded("user.signed_in"), recorded("user.sign_in_failed"), recorded("user.signed_out"); in != 1 ||
		no != 30-int(refused) || done != 1 {
		t.Errorf("recorded %d sign-ins, %d failures and %d sign-outs, %v refused", in, no, done, refused)
	}

	// what the listener could not deliver: one event of the installation's, and a metric
	before := lostSignInEvents()
	post([]any{map[string]any{"dropped": 12}, login}, 2, 0)
	var count int
	var actor string
	asOperator(t, pool, `SELECT (data->>'count')::int, actor_kind FROM audit_event WHERE action = 'signin.events_lost'
		AND tenant_id IS NULL`, nil, &count, &actor)
	if n := recorded("signin.events_lost"); n != 1 || count != 12 || actor != "system" {
		t.Errorf("%d events of lost sign-in events, count %d, by %q", n, count, actor)
	}
	if got := lostSignInEvents() - before; got != 12 {
		t.Errorf("matura_signin_events_lost_total rose by %d", got)
	}
	if code, out := internalCall(t, srv.URL, path, map[string]any{"dropped": 3}); code != http.StatusNoContent {
		t.Errorf("a count by itself: %d %v", code, out)
	}

	// a text PostgreSQL does not store is not a reason to refuse the event, which the listener would send for ever
	post([]any{map[string]any{"type": "LOGIN", "user_id": alice, "client_id": "a\x00b", "tenant": "\x00",
		"error": "x\x00", "ip": "fe80::1%a\x00"}}, 1, 0)

	// a post is refused whole, before anything of it is recorded
	was := recorded("user.signed_in")
	many := make([]any, 101)
	for i := range many {
		many[i] = login
	}
	for what, body := range map[string]any{
		"an unknown type":      []any{login, map[string]any{"type": "REFRESH_TOKEN"}},
		"an unknown field":     []any{login, map[string]any{"type": "LOGIN", "username": "alice"}},
		"no events":            []any{},
		"too many":             many,
		"an event and a count": []any{login, map[string]any{"type": "LOGIN", "dropped": 1}},
		"a negative count":     []any{login, map[string]any{"dropped": -1}},
		"null":                 []any{login, nil},
	} {
		if code, out := internalCall(t, srv.URL, path, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", what, code, out)
		}
	}
	if n := recorded("user.signed_in"); n != was {
		t.Errorf("refused posts recorded %d sign-ins", n-was)
	}

	// out of time after the first event: the rest are not taken
	defer api.SetSignInPostTime(0)()
	post([]any{login, logout, logout}, 1, 0)
}

func lostSignInEvents() (n int) {
	var b strings.Builder
	stats.Write(&b)
	for _, line := range strings.Split(b.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "matura_signin_events_lost_total "); ok {
			n, _ = strconv.Atoi(v)
		}
	}
	return n
}
