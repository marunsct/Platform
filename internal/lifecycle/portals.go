// SPDX-License-Identifier: Apache-2.0

package lifecycle

import (
	"context"
	"errors"
	"fmt"
)

// PortalClients removes the Keycloak clients of organisations' own portals (docs/review/2026-11-30-portals-roles-
// linking.md §1.5); removing one that is not there is not an error.
type PortalClients interface {
	DeleteClient(ctx context.Context, uuid string) error
}

// removePortals removes the portal of each deleted organisation: its client from Keycloak first, then its settings.
// Without Keycloak there is no client to remove. A failure is tried again next round.
func (p *Purger) removePortals(ctx context.Context) error {
	due, err := p.Store.PortalsToRemove(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range due {
		if d.ClientUUID != "" && p.PortalClients != nil {
			if err := p.PortalClients.DeleteClient(ctx, d.ClientUUID); err != nil {
				errs = append(errs, fmt.Errorf("removing the portal client of tenant %s: %w", d.TenantID, err))
				continue
			}
		}
		if err := p.Store.PortalRemoved(ctx, d.TenantID); err != nil {
			errs = append(errs, fmt.Errorf("portal of tenant %s: %w", d.TenantID, err))
			continue
		}
		if d.ClientUUID != "" {
			p.Log.Info("portal client of a deleted tenant removed", "tenant", d.TenantID)
		}
	}
	return errors.Join(errs...)
}
