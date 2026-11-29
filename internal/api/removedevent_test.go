// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// The events that tell apps a membership ended say when it ended, not when it last changed before.
func TestRemovalEventsCarryTheRemovalTime(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice := client{t: t, srv: srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})
	tid := acme["id"].(string)

	// one removed by an owner, one erased
	removed, erased := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	for _, c := range []client{removed, erased} {
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		alice.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/members",
			map[string]any{"user_id": c.user, "tenant_role": "member"})
	}
	alice.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+tid+"/members/"+removed.user.String(), nil)
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/users/"+erased.user.String(), nil)

	// the outbox is behind row-level security, which a transaction opens as the relay's does
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	var events, stale int
	if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE (o.payload->>'updated_at')::timestamptz
			<> m.updated_at)
		FROM outbox o JOIN membership m ON m.tenant_id = o.tenant_id AND m.user_id = (o.payload->>'user_id')::uuid
		WHERE o.type = 'matura.membership.removed'`).Scan(&events, &stale); err != nil {
		t.Fatal(err)
	}
	if events != 2 || stale != 0 {
		t.Fatalf("%d removal events, %d with another time than the removal; want 2 and 0", events, stale)
	}
}
