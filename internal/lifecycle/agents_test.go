// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/lifecycle"
)

// TestPurgerRemovesClientsOfDeletedTenantsAgents: when an organisation's deletion finishes, its agents' clients go
// from Keycloak; a failure is tried again next round, and so is a round without Keycloak. The agents of another
// organisation, a deleted one of them too, keep what they have.
func TestPurgerRemovesClientsOfDeletedTenantsAgents(t *testing.T) {
	e := newEnv(t)
	gone, kept := e.tenant("gone", "o1@acme.test"), e.tenant("kept", "o2@acme.test")
	agent := func(tid uuid.UUID, client, status string) {
		id := ids.New()
		e.exec(`INSERT INTO app_user (id, kind, status, display_name, version) VALUES ($1, 'agent', 'active', 'Bot', 1)`, id)
		e.exec(`INSERT INTO agent (id, tenant_id, kind, name, client_id, client_uuid, status, version)
			VALUES ($1, $2, 'agent', 'Bot', 'agent-' || $3, $3, $4, 1)`, id, tid, client, status)
	}
	agent(gone, "gone-1", "active")
	agent(gone, "gone-2", "deactivated")
	agent(kept, "kept-1", "active")
	agent(kept, "kept-2", "deleted")
	const keptRows = `SELECT count(*) FROM agent a JOIN app_user u ON u.id = a.id WHERE a.tenant_id = $1 AND a.name = 'Bot'
		AND u.display_name = 'Bot' AND u.status = 'active' AND a.client_uuid LIKE 'kept-%'`
	e.exec(`UPDATE tenant SET status = 'deleting' WHERE id = $1`, gone)

	p := &lifecycle.Purger{Store: e.st, Resolver: &fakeDNS{}}
	if _, finished, err := p.Round(ctx); err != nil || finished != 1 {
		t.Fatalf("without Keycloak: %d %v", finished, err)
	}
	const left = `SELECT count(*) FROM agent WHERE tenant_id = $1 AND status = 'deleted' AND client_uuid <> ''`
	if n := e.count(left, gone); n != 2 {
		t.Fatalf("without Keycloak %d clients wait to be removed, want 2", n)
	}
	kc := &fakePortalClients{fail: true}
	p.AgentClients = kc
	if _, _, err := p.Round(ctx); err == nil {
		t.Fatal("a failing Keycloak was not reported")
	}
	if n := e.count(left, gone); n != 2 {
		t.Fatalf("after a failure %d clients wait to be removed, want 2", n)
	}
	kc.fail = false
	for range 2 { // the second round has nothing to do
		if _, _, err := p.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(kc.deleted)
	if !slices.Equal(kc.deleted, []string{"gone-1", "gone-2"}) {
		t.Errorf("clients deleted: %v", kc.deleted)
	}
	if n := e.count(left, gone); n != 0 {
		t.Errorf("%d clients still wait", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_event WHERE tenant_id = $1 AND action = 'agent.client_removed'`, gone); n != 2 {
		t.Errorf("%d removals audited, want 2", n)
	}
	if n := e.count(keptRows, kept); n != 2 {
		t.Errorf("the other organisation has %d of its 2 agents as they were", n)
	}
}
