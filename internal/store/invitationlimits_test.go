// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestInvitationLimits: invitations made at once are counted one by one, those that nobody can accept any more do not
// count as open, a refused one costs nothing, operators are not limited, and 0 is no limit.
func TestInvitationLimits(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	owner := ids.New()
	if _, err := st.UpsertUser(ctx, store.UserProfile{ID: owner, Email: "o@acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	acme, err := st.CreateTenant(ctx, store.Scope{UserID: owner}, store.NewTenant{Slug: "acme", Name: "Acme"}, owner)
	if err != nil {
		t.Fatal(err)
	}
	invite := func(sc store.Scope, to string) (store.Invitation, error) {
		return st.CreateInvitation(ctx, sc, acme.ID, store.NewInvitation{Email: to, Token: ids.New().String()}, nil)
	}
	refused := func(err error, limit string, most int) {
		t.Helper()
		var lim *store.LimitError
		if !errors.As(err, &lim) || lim.Limit != limit || *lim.Max != most {
			t.Fatalf("got %v, want limit %s of %d", err, limit, most)
		}
	}
	me := store.Scope{UserID: owner}
	st.SetInvitationLimits(store.InvitationLimits{PerDay: 9, PerDayUnverified: 5, Pending: 1})

	if _, err := invite(me, "o@acme.test"); !errors.Is(err, store.ErrConflict) { // a member
		t.Fatalf("inviting a member: %v", err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	made := 0
	for i := range 12 {
		wg.Go(func() {
			_, err := invite(me, fmt.Sprintf("p%d@acme.test", i))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				made++
			} else if lim := (*store.LimitError)(nil); !errors.As(err, &lim) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if made != 5 {
		t.Fatalf("%d of 12 invitations at once, want 5", made)
	}
	_, err = invite(me, "more@acme.test")
	refused(err, "invitations_per_day", 5)
	if _, err := invite(store.Scope{UserID: owner, Operator: true}, "op@acme.test"); err != nil {
		t.Fatalf("an operator: %v", err)
	}

	// six are open (the operator's too), and never fewer than a day's number may be
	st.SetInvitationLimits(store.InvitationLimits{Pending: 6})
	_, err = invite(me, "more@acme.test")
	refused(err, "pending_invitations", 6)
	if !strings.Contains(err.Error(), "revoke") {
		t.Errorf("the refusal does not say what to do: %v", err)
	}
	if _, err := invite(me, "op@acme.test"); err != nil {
		t.Fatalf("one that takes the place of an open one: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE invitation SET expires_at = now() WHERE email = 'op@acme.test'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := invite(me, "more@acme.test"); err != nil {
		t.Fatalf("after one expired: %v", err)
	}
	st.SetInvitationLimits(store.InvitationLimits{})
	for i := range 3 {
		if _, err := invite(me, fmt.Sprintf("q%d@acme.test", i)); err != nil {
			t.Fatalf("without limits: %v", err)
		}
	}
}
