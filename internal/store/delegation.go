// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DelegationOrganisationAgents is the one value of a manifest's auth.delegation. Keycloak lets a client exchange a
// person's token only when the client is in that token's audience, so with it a person's token for the app names the
// organisation's agents that hold a role in the app. Being named lets an agent ask; agentTokenContext decides what it
// gets.
const DelegationOrganisationAgents = "organisation_agents"

// maxDelegates is how many agents a token names, so that it still fits a header; the Keycloak extension adds no more.
const maxDelegates = 20

// normalizeDelegation validates auth.delegation.
func (m *Manifest) normalizeDelegation() error {
	if d := m.Auth.Delegation; d != "" && d != DelegationOrganisationAgents {
		return invalid("auth.delegation must be %s, or left out", DelegationOrganisationAgents)
	}
	return nil
}

// delegates lists the client ids of the organisation's agents that could get a token for the app in a person's name:
// active, not expired, an active member and with a role in the app. The oldest come first, at most maxDelegates; more
// says that others were left out. tx is in the organisation's scope.
func delegates(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) (ids []string, more bool, err error) {
	rows, err := tx.Query(ctx, `SELECT a.client_id FROM agent a
		WHERE a.tenant_id = $1 AND a.kind = 'agent' AND a.status = 'active'
		AND (a.expires_at IS NULL OR a.expires_at > now())
		AND EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id = a.tenant_id AND m.user_id = a.id
			AND m.status = 'active')
		AND EXISTS (SELECT 1 FROM role_grant g WHERE g.tenant_id = a.tenant_id AND g.app_id = $2
			AND g.subject_type = 'user' AND g.subject_id = a.id AND g.status = 'active')
		ORDER BY a.created_at, a.id LIMIT $3`, tenantID, appID, maxDelegates+1)
	if err != nil {
		return nil, false, err
	}
	ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, err
	}
	if len(ids) > maxDelegates {
		return ids[:maxDelegates], true, nil
	}
	return ids, false, nil
}
