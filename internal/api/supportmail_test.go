// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
)

type queued struct{ to, subject, body string }

// supportMails returns the queued messages about support access in a tenant, by recipient.
func supportMails(t *testing.T, pool *pgxpool.Pool, tid string) []queued {
	t.Helper()
	ctx := context.Background()
	var out []queued
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT to_address, subject, body_text FROM email_outbox
			WHERE tenant_id = $1 AND subject LIKE 'Support access %' ORDER BY id`, tid)
		if err != nil {
			return err
		}
		var q queued
		_, err = pgx.ForEachRow(rows, []any{&q.to, &q.subject, &q.body}, func() error { out = append(out, q); return nil })
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func recipients(mails []queued) []string {
	var out []string
	for _, m := range mails {
		out = append(out, m.to)
	}
	slices.Sort(out)
	return out
}

// TestSupportAccessEmailsOwners: a support access request is emailed to the tenant's active owners, and only to
// them, so that it does not wait unseen until it lapses.
func TestSupportAccessEmailsOwners(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	second := client{t: t, srv: srv, user: ids.New()}
	admin := client{t: t, srv: srv, user: ids.New()}
	gone := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + aid
	for c, role := range map[*client]string{&second: "owner", &admin: "admin", &gone: "owner"} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		alice.asOperator().must(http.StatusCreated, "POST", base+"/members",
			map[string]any{"user_id": c.user, "tenant_role": role})
	}
	alice.must(http.StatusOK, "PATCH", base+"/members/"+gone.user.String(), map[string]any{"status": "deactivated"})
	address := func(c client) string { return c.user.String()[24:] + "@example.test" }
	owners := []string{address(alice), address(second)}
	slices.Sort(owners)
	requests := "/admin/v1/tenants/" + aid + "/support-access"

	// refused requests send nothing
	op.must(http.StatusUnprocessableEntity, "POST", requests, map[string]any{"reason": " ", "duration_minutes": 60})
	if m := supportMails(t, pool, aid); len(m) != 0 {
		t.Fatalf("refused request mailed: %v", m)
	}

	op.must(http.StatusCreated, "POST", requests, map[string]any{"reason": "ticket 7: members missing", "duration_minutes": 90})
	mails := supportMails(t, pool, aid)
	if got := recipients(mails); !slices.Equal(got, owners) {
		t.Fatalf("recipients %v, want the active owners %v", got, owners)
	}
	m := mails[0]
	if m.subject != "Support access requested for Acme" {
		t.Fatalf("subject: %q", m.subject)
	}
	for _, want := range []string{address(op), "ticket 7: members missing", "1 hour 30 minutes", "approve",
		"http://matura.test/portal/t/" + aid + "/settings"} {
		if !strings.Contains(m.body, want) {
			t.Errorf("the message lacks %q:\n%s", want, m.body)
		}
	}

	// without approval the owners learn that it has started; a name cannot add header lines. The API takes no line breaks
	// in a name, but an earlier version did, so one may be stored.
	alice.must(http.StatusOK, "PATCH", base, map[string]any{"support_access": "allowed"})
	sqlAsOperator(t, pool, `UPDATE tenant SET name = $2 WHERE id = $1`, aid, "Acme\r\nBcc: x@evil.test")
	op.must(http.StatusCreated, "POST", requests, map[string]any{"reason": "outage", "duration_minutes": 15})
	mails = supportMails(t, pool, aid)[2:]
	if got := recipients(mails); !slices.Equal(got, owners) {
		t.Fatalf("auto-approved recipients %v, want %v", got, owners)
	}
	if s := mails[0].subject; s != "Support access started for Acme Bcc: x@evil.test" {
		t.Fatalf("subject: %q", s)
	}
	if !strings.Contains(mails[0].body, "revoke") || !strings.Contains(mails[0].body, "15 minutes") {
		t.Fatalf("auto-approved message:\n%s", mails[0].body)
	}

	// turned off: refused, nothing sent
	alice.must(http.StatusOK, "PATCH", base, map[string]any{"support_access": "off"})
	op.problem(http.StatusForbidden, "support-access-off", "POST", requests, map[string]any{"reason": "x", "duration_minutes": 15})
	if n := len(supportMails(t, pool, aid)); n != 4 {
		t.Fatalf("%d messages, want 4", n)
	}

	// owners of a suspended tenant cannot answer, and are told so
	alice.must(http.StatusOK, "PATCH", base, map[string]any{"support_access": "approval"})
	op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+aid+":suspend", map[string]any{"reason": "abuse report"})
	op.must(http.StatusCreated, "POST", requests, map[string]any{"reason": "look", "duration_minutes": 60})
	last := supportMails(t, pool, aid)[4]
	if !strings.Contains(last.body, "suspended") || strings.Contains(last.body, "abuse report") {
		t.Fatalf("suspended message:\n%s", last.body)
	}
}
