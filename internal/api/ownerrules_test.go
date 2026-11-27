// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
	"github.com/marunsct/Platform/internal/store"
)

// acmeWith is a company tenant with its first owner, a second owner, an admin and a plain member.
type acmeWith struct {
	tid, base                string
	ann, bob, mallory, carol client
	st                       *store.Store
	pool                     *pgxpool.Pool
}

func ownersTenant(t *testing.T) acmeWith {
	t.Helper()
	srv, st, _, pool := setupPool(t)
	a := acmeWith{st: st, pool: pool,
		ann: client{t: t, srv: srv, user: ids.New()}, bob: client{t: t, srv: srv, user: ids.New()},
		mallory: client{t: t, srv: srv, user: ids.New()}, carol: client{t: t, srv: srv, user: ids.New()}}
	for _, c := range []client{a.bob, a.mallory, a.carol} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	a.tid = a.ann.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	a.base = "/v1/tenants/" + a.tid
	for c, role := range map[client]string{a.bob: "owner", a.mallory: "admin", a.carol: "member"} {
		a.ann.asOperator().must(http.StatusCreated, "POST", a.base+"/members", map[string]any{"user_id": c.user, "tenant_role": role})
	}
	return a
}

// roleOf is the member's organisation role, or "" when they are not a member.
func (a acmeWith) roleOf(c client) string {
	for _, m := range a.ann.must(http.StatusOK, "GET", a.base+"/members", nil)["items"].([]any) {
		if m := m.(map[string]any); m["user_id"] == c.user.String() {
			return m["tenant_role"].(string)
		}
	}
	return ""
}

// review starts an access review as c and returns its id and the tenant role items by user.
func (a acmeWith) review(c client, onPending string) (string, map[string]string) {
	rev := c.must(http.StatusCreated, "POST", a.base+"/access-reviews", map[string]any{"name": "Q4",
		"due_at": time.Now().Add(48 * time.Hour), "on_pending": onPending})
	items := map[string]string{}
	for _, it := range rev["items"].([]any) {
		if it := it.(map[string]any); it["kind"] == "tenant_role" {
			items[it["user_id"].(string)] = it["id"].(string)
		}
	}
	return rev["id"].(string), items
}

func outcomesOf(review map[string]any) map[string]string {
	out := map[string]string{}
	for _, it := range review["items"].([]any) {
		if it := it.(map[string]any); it["kind"] == "tenant_role" {
			out[it["user_id"].(string)], _ = it["outcome"].(string)
		}
	}
	return out
}

// TestAccessReviewOwners: only owners take the owner role from someone, by an access review too. An admin decides
// nothing about it, and completing a review, by hand or at its deadline, lowers an owner only when someone who still
// is an owner decided to.
func TestAccessReviewOwners(t *testing.T) {
	a := ownersTenant(t)
	decide := func(c client, rid, item, decision string) int {
		code, _ := c.do("PATCH", a.base+"/access-reviews/"+rid+"/items/"+item, map[string]any{"decision": decision})
		return code
	}
	complete := func(c client, rid string) map[string]any {
		return c.must(http.StatusOK, "POST", a.base+"/access-reviews/"+rid+":complete", nil)
	}
	bothOwners := func(after string) {
		t.Helper()
		if x, y := a.roleOf(a.ann), a.roleOf(a.bob); x != "owner" || y != "owner" {
			t.Fatalf("%s: the owners are %q and %q", after, x, y)
		}
	}

	rid, items := a.review(a.mallory, "keep")
	for _, d := range []string{"revoke", "keep", "pending"} {
		if code := decide(a.mallory, rid, items[a.ann.user.String()], d); code != http.StatusForbidden {
			t.Errorf("an admin decided %q on an owner: %d", d, code)
		}
	}
	if code := decide(a.ann, rid, items[a.mallory.user.String()], "keep"); code != http.StatusOK {
		t.Fatalf("an owner decides about an admin: %d", code)
	}
	complete(a.mallory, rid)
	bothOwners("an admin's review")

	// undecided owners are never lowered by default, by an admin or an owner completing it
	rid, items = a.review(a.mallory, "revoke")
	if got := outcomesOf(complete(a.mallory, rid)); got[a.ann.user.String()] != "owner_kept" || got[a.bob.user.String()] != "owner_kept" {
		t.Errorf("outcomes of an unfinished review: %v", got)
	}
	bothOwners("completing with undecided owners")
	// the admin's own role was undecided: it is lowered as before; give it back
	a.ann.must(http.StatusOK, "PATCH", a.base+"/members/"+a.mallory.user.String(), map[string]any{"tenant_role": "admin"})

	// nor by the deadline
	rid, _ = a.review(a.mallory, "revoke")
	err := pgx.BeginFunc(context.Background(), a.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `UPDATE access_review SET due_at = now() - interval '1 minute' WHERE id = $1`, rid)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&lifecycle.Purger{Store: a.st}).Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := a.ann.must(http.StatusOK, "GET", a.base+"/access-reviews/"+rid, nil); got["status"] != "completed" {
		t.Fatalf("after the deadline: %v", got)
	}
	bothOwners("the deadline")
	a.ann.must(http.StatusOK, "PATCH", a.base+"/members/"+a.mallory.user.String(), map[string]any{"tenant_role": "admin"})

	// a decision made by someone who is no longer an owner does not count
	rid, items = a.review(a.mallory, "keep")
	if code := decide(a.bob, rid, items[a.ann.user.String()], "revoke"); code != http.StatusOK {
		t.Fatalf("an owner decides about an owner: %d", code)
	}
	a.ann.must(http.StatusOK, "PATCH", a.base+"/members/"+a.bob.user.String(), map[string]any{"tenant_role": "admin"})
	if got := outcomesOf(complete(a.mallory, rid)); got[a.ann.user.String()] != "owner_kept" || a.roleOf(a.ann) != "owner" {
		t.Errorf("a former owner's decision lowered an owner: %v, ann is %q", got, a.roleOf(a.ann))
	}
	a.ann.must(http.StatusOK, "PATCH", a.base+"/members/"+a.bob.user.String(), map[string]any{"tenant_role": "owner"})

	// what an owner decided is applied, whoever completes the review
	rid, items = a.review(a.mallory, "keep")
	if code := decide(a.ann, rid, items[a.bob.user.String()], "revoke"); code != http.StatusOK {
		t.Fatalf("an owner decides about an owner: %d", code)
	}
	if got := outcomesOf(complete(a.mallory, rid)); got[a.bob.user.String()] != "revoked" || a.roleOf(a.bob) != "member" {
		t.Errorf("an owner's decision: %v, bob is %q", got, a.roleOf(a.bob))
	}
}

// TestOwnerChangedMeanwhile: the rule that only owners change an owner is decided on the membership as it is when it
// is changed, not as it was when the request arrived.
func TestOwnerChangedMeanwhile(t *testing.T) {
	for _, method := range []string{"PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			a := ownersTenant(t)
			code := whileTenantLocked(t, a.pool, a.tid, func(exec func(string, ...any)) {
				exec(`UPDATE membership SET tenant_role = 'owner' WHERE tenant_id = $1 AND user_id = $2`, a.tid, a.carol.user)
			}, func() int {
				var body any
				if method == "PATCH" {
					body = map[string]any{"tenant_role": "billing"}
				}
				code, _ := a.mallory.do(method, a.base+"/members/"+a.carol.user.String(), body)
				return code
			})
			if code != http.StatusForbidden {
				t.Errorf("an admin's %s of someone made owner meanwhile: %d", method, code)
			}
			if got := a.roleOf(a.carol); got != "owner" {
				t.Errorf("the new owner is %q", got)
			}
		})
	}
}

// TestAdminsLeaveOwnersSignedIn: an admin cannot stop an owner's tokens, which would shut the owner out of the
// organisation for as long as the admin keeps asking.
func TestAdminsLeaveOwnersSignedIn(t *testing.T) {
	a := ownersTenant(t)
	old := time.Now().Add(-time.Minute)
	revoke := func(by, of client) int {
		code, _ := by.do("POST", a.base+"/members/"+of.user.String()+":revoke-tokens", nil)
		return code
	}
	if code := revoke(a.mallory, a.bob); code != http.StatusForbidden {
		t.Errorf("an admin revoked an owner's tokens: %d", code)
	}
	if code := tokenCall(t, a.bob, old, a.tid, "GET", a.base); code != http.StatusOK {
		t.Errorf("the owner's token: %d", code)
	}
	if code := revoke(a.mallory, a.carol); code != http.StatusNoContent {
		t.Errorf("an admin revokes a member's tokens: %d", code)
	}
	if code := revoke(a.ann, a.bob); code != http.StatusNoContent {
		t.Errorf("an owner revokes an owner's tokens: %d", code)
	}
}

// TestOwnerInvitationsAreTheOwners: an invitation that makes someone an owner is changed by owners only: an admin
// cannot withdraw it, replace it with one for a lesser role, or send an expired one again.
func TestOwnerInvitationsAreTheOwners(t *testing.T) {
	a := ownersTenant(t)
	inv := a.ann.must(http.StatusCreated, "POST", a.base+"/invitations",
		map[string]any{"email": "dana@example.test", "tenant_role": "owner"})
	one := a.base + "/invitations/" + inv["id"].(string)
	a.mallory.must(http.StatusForbidden, "DELETE", one, nil)
	a.mallory.must(http.StatusForbidden, "POST", one+":resend", nil)
	a.mallory.must(http.StatusForbidden, "POST", a.base+"/invitations",
		map[string]any{"email": "Dana@example.test", "tenant_role": "member"})
	res, body := rawPost(t, a.mallory, a.base+"/invitations:bulk", "text/csv", "email\ndana@example.test\neve@example.test\n")
	if res != http.StatusOK || body["invited"] != float64(1) || body["failed"] != float64(1) {
		t.Errorf("bulk: %d %v", res, body)
	}
	for _, it := range a.ann.must(http.StatusOK, "GET", a.base+"/invitations", nil)["items"].([]any) {
		if it := it.(map[string]any); it["email"] == "dana@example.test" &&
			(it["state"] != "pending" || it["tenant_role"] != "owner" || it["id"] != inv["id"]) {
			t.Errorf("the owner invitation: %v", it)
		}
	}
	a.ann.must(http.StatusOK, "POST", one+":resend", nil)
	a.bob.must(http.StatusNoContent, "DELETE", one, nil)
}

// rawPost sends a body that is not JSON.
func rawPost(t *testing.T, c client, path, contentType, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", c.srv.URL+path, strings.NewReader(body))
	req.Header.Set("X-Matura-Dev-User", c.user.String())
	req.Header.Set("X-Matura-Dev-Email", emailOf(c))
	req.Header.Set("Content-Type", contentType)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// whileTenantLocked sends a request while another transaction holds the tenant, as a change of its members does,
// waits until the request waits for it, makes change in that transaction, commits and returns the request's status.
func whileTenantLocked(t *testing.T, pool *pgxpool.Pool, tid string, change func(exec func(string, ...any)),
	request func() int) int {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`SELECT set_config('matura.scope', 'operator', true)`)
	exec(`SELECT 1 FROM tenant WHERE id = $1 FOR UPDATE`, tid)
	done := make(chan int, 1)
	go func() { done <- request() }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		select {
		case code := <-done:
			t.Errorf("the request did not wait for the tenant")
			return code
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the request never waited for the tenant")
		}
	}
	change(exec)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return <-done
}
