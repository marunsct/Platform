// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

func tokenIn(t *testing.T, acceptURL string) string {
	t.Helper()
	_, token, ok := strings.Cut(acceptURL, "token=")
	if !ok {
		t.Fatalf("no token in %q", acceptURL)
	}
	return token
}

// mailedTokens returns the invitation tokens queued for an address, oldest first.
func mailedTokens(t *testing.T, pool *pgxpool.Pool, to string) []string {
	t.Helper()
	var out []string
	err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(context.Background(), `SELECT body_text FROM email_outbox WHERE to_address = $1 ORDER BY id`, to)
		if err != nil {
			return err
		}
		bodies, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, b := range bodies {
			_, after, _ := strings.Cut(b, "token=")
			token, _, _ := strings.Cut(after, "\n")
			out = append(out, token)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestOperatorCreatesTenantForOwner: an operator creates a tenant for an address; it has no member until the invitation
// is accepted, the operator never joins it, and once it has an owner no operator invites another (doc 23 A3).
func TestOperatorCreatesTenantForOwner(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true, name: "Olive"}
	first := client{t: t, srv: srv, user: ids.New()}
	second := client{t: t, srv: srv, user: ids.New()}
	body := map[string]any{"slug": "acme", "name": "Acme", "owner_email": emailOf(first)}

	first.must(http.StatusForbidden, "POST", "/v1/tenants", body)
	op.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme", "owner_email": emailOf(first), "owner_id": op.user})
	op.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme", "owner_email": "not an address"})
	op.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants",
		map[string]any{"slug": "acme", "name": "Acme", "owner_email": ""})

	made := op.must(http.StatusCreated, "POST", "/v1/tenants", body)
	tid := made["id"].(string)
	if made["awaiting_owner"] != true || made["status"] != "active" {
		t.Fatalf("created: %v", made)
	}
	if mine := op.must(http.StatusOK, "GET", "/v1/me/tenants", nil)["items"]; len(mine.([]any)) != 0 {
		t.Fatalf("the operator joined: %v", mine)
	}
	row := op.must(http.StatusOK, "GET", "/admin/v1/tenants", nil)["items"].([]any)[0].(map[string]any)
	if row["member_count"] != float64(0) || row["awaiting_owner"] != true {
		t.Fatalf("listed: %v", row)
	}
	mailed := mailedTokens(t, pool, emailOf(first))
	if len(mailed) != 1 {
		t.Fatalf("invitations mailed: %d", len(mailed))
	}
	// the operator can hand the organisation over without a mail server: the link is in the answer that made it, once
	if link, _ := made["accept_url"].(string); link == "" || tokenIn(t, link) != mailed[0] {
		t.Fatalf("created without the owner's link: %v", made)
	}
	if rec := op.must(http.StatusOK, "GET", "/v1/tenants/"+tid, nil); rec["accept_url"] != nil {
		t.Fatalf("the link is readable later: %v", rec)
	}
	path := "/admin/v1/tenants/" + tid + "/owner-invitation"
	inv := op.must(http.StatusOK, "GET", path, nil)
	if inv["email"] != emailOf(first) || inv["tenant_role"] != "owner" || inv["state"] != "pending" || inv["accept_url"] != nil {
		t.Fatalf("owner invitation: %v", inv)
	}
	first.must(http.StatusForbidden, "GET", path, nil)
	first.must(http.StatusForbidden, "POST", path, map[string]any{"email": emailOf(first)})
	// the tenant's own invitations stay out of operator scope
	op.problem(http.StatusForbidden, "support-access-required", "GET", "/v1/tenants/"+tid+"/invitations", nil)

	// sent again, and then to another address: each time the earlier link stops working
	again := op.must(http.StatusOK, "POST", path, nil)
	if again["email"] != emailOf(first) {
		t.Fatalf("resent: %v", again)
	}
	first.problem(http.StatusGone, "invitation-gone", "POST", "/v1/invitations:accept", map[string]any{"token": mailed[0]})
	moved := op.must(http.StatusOK, "POST", path, map[string]any{"email": emailOf(second)})
	first.problem(http.StatusGone, "invitation-gone", "POST", "/v1/invitations:accept",
		map[string]any{"token": tokenIn(t, again["accept_url"].(string))})
	if got := mailedTokens(t, pool, emailOf(second)); len(got) != 1 || got[0] != tokenIn(t, moved["accept_url"].(string)) {
		t.Fatalf("mail to the new address: %v", got)
	}
	if inv := op.must(http.StatusOK, "GET", path, nil); inv["email"] != emailOf(second) {
		t.Fatalf("owner invitation: %v", inv)
	}

	// the operator cannot accept someone else's invitation
	op.problem(http.StatusForbidden, "wrong-invitee", "POST", "/v1/invitations:accept",
		map[string]any{"token": tokenIn(t, moved["accept_url"].(string))})
	got := second.must(http.StatusOK, "POST", "/v1/invitations:accept",
		map[string]any{"token": tokenIn(t, moved["accept_url"].(string))})
	if got["membership"].(map[string]any)["tenant_role"] != "owner" {
		t.Fatalf("accepted: %v", got)
	}
	if rec := op.must(http.StatusOK, "GET", "/v1/tenants/"+tid, nil); rec["awaiting_owner"] != nil {
		t.Fatalf("still waiting: %v", rec)
	}
	members := second.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/members", nil)["items"].([]any)
	if len(members) != 1 {
		t.Fatalf("members: %v", members)
	}

	// a tenant with an owner gets none from an operator, also when the owner is later deactivated
	op.must(http.StatusNotFound, "GET", path, nil)
	op.problem(http.StatusConflict, "conflict", "POST", path, map[string]any{"email": emailOf(op)})
	normal := first.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})
	if normal["accept_url"] != nil {
		t.Fatalf("a link without an owner invitation: %v", normal)
	}
	npath := "/admin/v1/tenants/" + normal["id"].(string) + "/owner-invitation"
	op.must(http.StatusNotFound, "GET", npath, nil)
	op.problem(http.StatusConflict, "conflict", "POST", npath, map[string]any{"email": emailOf(op)})
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `UPDATE membership SET status = 'removed' WHERE tenant_id = $1`, tid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	op.problem(http.StatusConflict, "conflict", "POST", path, map[string]any{"email": emailOf(op)})
}

// TestFirstOwnerOnce: while a tenant waits for its owner, an owner who arrives another way ends the wait and the open
// invitation; a member who accepts the owner invitation becomes the owner; and a plan's member limit does not keep the
// first owner out.
func TestFirstOwnerOnce(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	invited, other, early := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()},
		client{t: t, srv: srv, user: ids.New()}
	for _, c := range []client{invited, other, early} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
	}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/none", map[string]any{"limits": map[string]any{"max_members": 0}})
	create := func(slug, plan string) (string, string) {
		made := op.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": slug, "name": slug, "plan": plan, "owner_email": emailOf(invited)})
		tokens := mailedTokens(t, pool, emailOf(invited))
		return made["id"].(string), tokens[len(tokens)-1]
	}

	// a user import gives it an owner (D8 of doc 22 allows that: it has none)
	tid, token := create("imported", "")
	id := uuid.MustParse(tid)
	if refused, err := st.ImportOwners(ctx, store.Scope{UserID: op.user, Operator: true}, id,
		[]uuid.UUID{other.user}); err != nil || len(refused) != 0 {
		t.Fatalf("import: %v %v", refused, err)
	}
	invited.problem(http.StatusGone, "invitation-gone", "POST", "/v1/invitations:accept", map[string]any{"token": token})
	op.must(http.StatusNotFound, "GET", "/admin/v1/tenants/"+tid+"/owner-invitation", nil)

	// the invited person is already a plain member when they accept
	tid, token = create("joined", "")
	id = uuid.MustParse(tid)
	if _, err := st.AddMember(ctx, store.Scope{Operator: true}, id, invited.user, "member"); err != nil {
		t.Fatal(err)
	}
	got := invited.must(http.StatusOK, "POST", "/v1/invitations:accept", map[string]any{"token": token})
	if got["membership"].(map[string]any)["tenant_role"] != "owner" {
		t.Fatalf("a member accepting the owner invitation: %v", got)
	}

	_, token = create("limited", "none")
	invited.must(http.StatusOK, "POST", "/v1/invitations:accept", map[string]any{"token": token})

	// no invitation while it is not active
	tid, _ = create("stopped", "")
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+tid+":suspend", map[string]any{"reason": "x"})
	op.problem(http.StatusConflict, "conflict", "POST", "/admin/v1/tenants/"+tid+"/owner-invitation", nil)
}

// TestTenantSignup: with MATURA_TENANT_SIGNUP=operators only operators create tenants, and /v1/me says which it is.
func TestTenantSignup(t *testing.T) {
	body := map[string]any{"slug": "acme", "name": "Acme"}
	open := setup(t)
	person := client{t: t, srv: open, user: ids.New()}
	if got := person.must(http.StatusOK, "GET", "/v1/me", nil); got["tenant_signup"] != "open" {
		t.Fatalf("me: %v", got)
	}
	person.must(http.StatusCreated, "POST", "/v1/tenants", body)

	closed, _, _, _ := setupPool(t, func(s *api.Server) { s.SetTenantSignup("operators") })
	person = client{t: t, srv: closed, user: ids.New()}
	op := client{t: t, srv: closed, user: ids.New(), op: true}
	if got := person.must(http.StatusOK, "GET", "/v1/me", nil); got["tenant_signup"] != "operators" {
		t.Fatalf("me: %v", got)
	}
	person.problem(http.StatusForbidden, "tenant-signup-closed", "POST", "/v1/tenants", body)
	if got := person.must(http.StatusOK, "GET", "/v1/me/tenants", nil)["items"]; len(got.([]any)) != 0 {
		t.Fatalf("created all the same: %v", got)
	}
	op.must(http.StatusCreated, "POST", "/v1/tenants", body)
	op.must(http.StatusCreated, "POST", "/v1/tenants",
		map[string]any{"slug": "globex", "name": "Globex", "owner_email": emailOf(person)})
}
