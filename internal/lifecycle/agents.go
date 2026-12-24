// SPDX-License-Identifier: Apache-2.0

package lifecycle

import (
	"context"
	"errors"
	"fmt"
)

// AgentClients removes the Keycloak clients of agents and service accounts, each with its service-account user;
// removing one that is not there is not an error.
type AgentClients interface {
	DeleteClient(ctx context.Context, uuid string) error
}

// removeAgentClients removes from Keycloak the clients of deleted organisations' agents (technical specification
// §5.3). A failure is tried again next round. Without Keycloak they stay recorded: an agent is only ever made with a
// client, so there is one to remove once Keycloak is configured again.
func (p *Purger) removeAgentClients(ctx context.Context) error {
	if p.AgentClients == nil {
		return nil
	}
	due, err := p.Store.AgentClientsToRemove(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range due {
		if err := p.AgentClients.DeleteClient(ctx, d.ClientUUID); err != nil {
			errs = append(errs, fmt.Errorf("removing the client of agent %s: %w", d.AgentID, err))
			continue
		}
		if err := p.Store.AgentClientRemoved(ctx, d.TenantID, d.AgentID); err != nil {
			errs = append(errs, fmt.Errorf("agent %s: %w", d.AgentID, err))
			continue
		}
		p.Log.Info("client of a deleted tenant's agent removed", "tenant", d.TenantID, "agent", d.AgentID)
	}
	return errors.Join(errs...)
}
