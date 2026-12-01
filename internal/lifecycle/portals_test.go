// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
)

type fakePortalClients struct {
	mu      sync.Mutex
	deleted []string
	fail    bool
}

func (f *fakePortalClients) DeleteClient(_ context.Context, uuid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("keycloak is down")
	}
	f.deleted = append(f.deleted, uuid)
	return nil
}

// TestPurgerRemovesPortalsOfDeletedTenants: the client of a deleted organisation's own portal goes from Keycloak, then
// its settings; a failure keeps them for the next round; another organisation's portal stays
// (docs/review/2026-11-30-portals-roles-linking.md §1.5).
func TestPurgerRemovesPortalsOfDeletedTenants(t *testing.T) {
	e := newEnv(t)
	gone, kept := ids.New(), ids.New()
	for i, tid := range []string{gone.String(), kept.String()} {
		e.exec(`INSERT INTO tenant (id, slug, name, kind, status, version) VALUES ($1, $2, 'T', 'company', $3, 1)`,
			tid, []string{"gone", "kept"}[i], []string{"deleted", "active"}[i])
		e.exec(`INSERT INTO tenant_portal (tenant_id, mode, external_url, redirect_uris, origins, client_id, client_uuid,
			client_kind, version) VALUES ($1, 'external', 'https://p.test/', '{https://p.test/cb}', '{https://p.test}',
			$2, $3, 'public', 1)`, tid, "matura-portal-"+tid, "kc-"+tid)
	}
	kc := &fakePortalClients{fail: true}
	p := &lifecycle.Purger{Store: e.st, PortalClients: kc, Resolver: &fakeDNS{}}
	if _, _, err := p.Round(ctx); err == nil {
		t.Fatal("a failing Keycloak was not reported")
	}
	if n := e.count(`SELECT count(*) FROM tenant_portal`); n != 2 {
		t.Fatalf("after a failure: %d portals", n)
	}
	kc.mu.Lock()
	kc.fail = false
	kc.mu.Unlock()
	if _, _, err := p.Round(ctx); err != nil {
		t.Fatal(err)
	}
	kc.mu.Lock()
	defer kc.mu.Unlock()
	if !slices.Equal(kc.deleted, []string{"kc-" + gone.String()}) {
		t.Errorf("clients deleted: %v", kc.deleted)
	}
	if n := e.count(`SELECT count(*) FROM tenant_portal WHERE tenant_id = $1`, gone); n != 0 {
		t.Error("the deleted organisation's portal is left")
	}
	if n := e.count(`SELECT count(*) FROM tenant_portal WHERE tenant_id = $1`, kept); n != 1 {
		t.Error("another organisation's portal was removed")
	}
}
