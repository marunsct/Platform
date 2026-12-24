// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/mail"
)

func asOperatorSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func inviteCSV(c client, base, prefix string, n int) (invited int, errs []string) {
	c.t.Helper()
	csv := "email\n"
	for i := range n {
		csv += fmt.Sprintf("%s%d@staff.test\n", prefix, i)
	}
	code, out := rawPost(c.t, c, base+":bulk", "text/csv", csv)
	if code != http.StatusOK {
		c.t.Fatalf("bulk: %d %v", code, out)
	}
	for _, r := range out["results"].([]any) {
		if msg, failed := r.(map[string]any)["error"].(string); failed {
			errs = append(errs, msg)
		}
	}
	return int(out["invited"].(float64)), errs
}

// TestInvitationLimits: an organisation may send so many invitations a day, more once it has verified a domain or its
// plan says so; past that every answer says what the admin can do, and the rows of an upload before it are sent.
func TestInvitationLimits(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid + "/invitations"

	first := owner.must(http.StatusCreated, "POST", base, map[string]any{"email": "first@staff.test"})
	invited, errs := inviteCSV(owner, base, "a", 55)
	if invited != 49 || len(errs) != 6 {
		t.Fatalf("invited %d with %d errors, want 49 and 6", invited, len(errs))
	}
	for _, want := range []string{"50 invitations", "verify", "200", "sign-up link", "operators", "00:00 UTC"} {
		if !strings.Contains(errs[0], want) {
			t.Errorf("the row's error does not mention %q: %s", want, errs[0])
		}
	}
	out := owner.problem(http.StatusPaymentRequired, "plan-limit", "POST", base, map[string]any{"email": "b@staff.test"})
	if out["limit"] != "invitations_per_day" || out["max"] != 50.0 || out["used"] != 50.0 || out["detail"] != errs[0] {
		t.Fatalf("one more: %v", out)
	}
	resend := base + "/" + first["id"].(string) + ":resend"
	if out := owner.problem(http.StatusPaymentRequired, "plan-limit", "POST", resend, nil); out["limit"] != "invitations_per_day" {
		t.Fatalf("resending: %v", out)
	}

	// a verified domain
	asOperatorSQL(t, pool, `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
		VALUES ($1, 'staff.test', 'c', now(), 1)`, tid)
	owner.must(http.StatusOK, "POST", resend, nil)
	if invited, errs = inviteCSV(owner, base, "b", 160); invited != 149 || strings.Contains(errs[0], "verify") {
		t.Fatalf("with a verified domain: %d more, then %v", invited, errs)
	}
	// the plan
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/plans/big", map[string]any{"name": "Big",
		"limits": map[string]any{"max_invitations_per_day": 201}})
	op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+tid+"/plan", map[string]any{"plan": "big"})
	owner.must(http.StatusOK, "POST", resend, nil)
	if out := owner.problem(http.StatusPaymentRequired, "plan-limit", "POST", resend, nil); out["max"] != 201.0 {
		t.Fatalf("past the plan's number: %v", out)
	}
	// another day
	asOperatorSQL(t, pool, `UPDATE tenant SET invitations_day = invitations_day - 1 WHERE id = $1`, tid)
	owner.must(http.StatusOK, "POST", resend, nil)
}

// TestInvitationSubject: the subject names the inviter and the organisation only when the organisation has verified a
// domain; names are written on one line.
func TestInvitationSubject(t *testing.T) {
	srv, st, _, pool := setupPool(t)
	owner := client{t: t, srv: srv, user: ids.New(), name: "Olga  \t Owner"}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme  Ltd"})["id"].(string)
	sender := &fakeSender{}
	invite := func(to string) sentMail {
		t.Helper()
		owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/invitations", map[string]any{"email": to})
		if n, err := (&mail.Mailer{Store: st, Sender: sender}).Round(context.Background()); err != nil || n != 1 {
			t.Fatalf("sent %d, %v", n, err)
		}
		return sender.sent[len(sender.sent)-1]
	}
	got := invite("a@staff.test")
	if got.subject != "You are invited to join an organisation on Matura" ||
		!strings.Contains(got.body, "Olga Owner invited a@staff.test to join Acme Ltd on Matura.") {
		t.Errorf("without a verified domain: %+v", got)
	}
	asOperatorSQL(t, pool, `INSERT INTO tenant_domain (tenant_id, domain, challenge, verified_at, version)
		VALUES ($1, 'staff.test', 'c', now(), 1)`, tid)
	if got = invite("b@staff.test"); got.subject != "Olga Owner invited you to Acme Ltd" {
		t.Errorf("with a verified domain: %+v", got)
	}
}

// TestResentWhileMailWaits: an invitation sent again, or withdrawn, before its mail left reaches the person once, with
// the link that works.
func TestResentWhileMailWaits(t *testing.T) {
	srv, st, _, _ := setupPool(t)
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid + "/invitations"
	inv := owner.must(http.StatusCreated, "POST", base, map[string]any{"email": "a@staff.test"})
	owner.must(http.StatusOK, "POST", base+"/"+inv["id"].(string)+":resend", nil)
	last := owner.must(http.StatusOK, "POST", base+"/"+inv["id"].(string)+":resend", nil)
	owner.must(http.StatusCreated, "POST", base, map[string]any{"email": "b@staff.test"})
	again := owner.must(http.StatusCreated, "POST", base, map[string]any{"email": "b@staff.test"}) // takes its place
	gone := owner.must(http.StatusCreated, "POST", base, map[string]any{"email": "c@staff.test"})
	owner.must(http.StatusNoContent, "DELETE", base+"/"+gone["id"].(string), nil)

	sender := &fakeSender{}
	if _, err := (&mail.Mailer{Store: st, Sender: sender}).Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 2 || sender.sent[0].to != "a@staff.test" || sender.sent[1].to != "b@staff.test" ||
		!strings.Contains(sender.sent[0].body, last["accept_url"].(string)) ||
		!strings.Contains(sender.sent[1].body, again["accept_url"].(string)) {
		t.Fatalf("sent %+v", sender.sent)
	}
}
