// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// TestDestroyedKeyIsNotServedFromCache (R13): a replica that still caches a tenant key another replica destroyed
// gives out no data key and opens none.
func TestDestroyedKeyIsNotServedFromCache(t *testing.T) {
	srv, st, ring, pool := setupKeys(t)
	ctx := context.Background()
	other := store.New(pool).EnableTenantKeys(ring, nil, time.Hour) // the other replica
	ring.SetTenantKeys(st.TenantKeys())
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	app, err := st.AuthenticateApp(ctx, "notes", sec["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	tid := uuid.MustParse(aid)
	dk, err := other.NewDataKey(ctx, app, tid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.UnwrapDataKey(ctx, app, tid, dk.Wrapped); err != nil { // now cached
		t.Fatal(err)
	}
	var n int
	asOperator(t, pool, `WITH u AS (UPDATE tenant_key SET wrapped = NULL, status = 'destroyed', destroyed_at = now()
		WHERE tenant_id = $1 RETURNING 1) SELECT count(*) FROM u`, []any{aid}, &n)
	if _, err := other.UnwrapDataKey(ctx, app, tid, dk.Wrapped); !errors.Is(err, store.ErrTenantKeyDestroyed) {
		t.Fatalf("a destroyed key was served from the cache: %v", err)
	}
}
