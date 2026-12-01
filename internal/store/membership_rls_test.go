// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/store"
)

// A person who belongs to tenant A reads their own membership, and the tenant, from any scope ("my tenants"), but
// changes neither from outside it: scoped to tenant B, or to none, they cannot delete or move the membership, nor
// delete the tenant (technical specification §3). Inside A, and as an operator, leaving and erasure still work.
func TestOwnMembershipIsReadOnlyOutsideItsTenant(t *testing.T) {
	db, su := isolationDB(t)
	s := store.New(db)
	owner := user(t, s, "owner@acme.test")
	both := user(t, s, "both@acme.test")
	a := tenant(t, s, owner, "acme")
	b := tenant(t, s, both, "globex")
	if _, err := s.AddMember(ctx, store.Scope{UserID: owner}, a.ID, both, "member"); err != nil {
		t.Fatal(err)
	}
	state := func() (status, tenantID string) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT status, tenant_id::text FROM membership WHERE user_id = $1 AND tenant_id <> $2`,
			both, b.ID).Scan(&status, &tenantID); err != nil {
			t.Fatal(err)
		}
		return status, tenantID
	}
	for _, scoped := range []string{b.ID.String(), ""} {
		for _, stmt := range []string{
			`DELETE FROM membership WHERE tenant_id = $1`,
			`UPDATE membership SET tenant_id = nullif(current_setting('matura.tenant_id'), '')::uuid WHERE tenant_id = $1
				AND current_setting('matura.tenant_id') <> ''`,
			`UPDATE membership SET status = 'removed' WHERE tenant_id = $1`,
			`DELETE FROM tenant WHERE id = $1`,
			`UPDATE tenant SET name = 'taken' WHERE id = $1`,
		} {
			var n int64
			err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT set_config('matura.tenant_id', $1, true), set_config('matura.user_id', $2, true),
					set_config('matura.scope', 'tenant', true)`, scoped, both.String()); err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, stmt, a.ID)
				if err != nil {
					return err
				}
				n = tag.RowsAffected()
				return errRollback
			})
			if n != 0 || err != errRollback {
				t.Errorf("scoped to %q: %s reached %d rows (%v)", scoped, stmt, n, err)
			}
		}
	}
	if status, in := state(); status != "active" || in != a.ID.String() {
		t.Fatalf("the membership is now %s in %s", status, in)
	}
	// still listed from outside
	mine, _, err := s.ListTenants(ctx, store.Scope{UserID: both}, store.TenantListQuery{})
	if err != nil || len(mine) != 2 {
		t.Fatalf("my tenants: %d, %v", len(mine), err)
	}
	// leaving (scoped to the tenant) and erasure (operator) work
	if err := s.RemoveMember(ctx, store.Scope{UserID: both}, a.ID, both); err != nil {
		t.Fatalf("leaving: %v", err)
	}
	if status, _ := state(); status != "removed" {
		t.Fatalf("after leaving the membership is %s", status)
	}
	if _, err := s.AddMember(ctx, store.Scope{UserID: owner}, a.ID, both, "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMember(ctx, store.Scope{UserID: both}, b.ID, owner, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, store.Scope{UserID: both, Operator: true}, both); err != nil {
		t.Fatalf("erasure: %v", err)
	}
	if status, _ := state(); status != "removed" {
		t.Fatalf("after erasure the membership is %s", status)
	}
}
