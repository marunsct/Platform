// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// What an agent did, for its organisation's admins (technical specification §20.7): the audit log finds it by the agent's
// id; here is what the log did not have.

// lastTokenEvery is how exact last_token_at is, and so how often it is written.
const lastTokenEvery = 5 * time.Minute

// noteAgentToken records that the agent gets a token now, unless that was noted lately. The agent is as it was read when
// the request began.
func noteAgentToken(ctx context.Context, tx pgx.Tx, ag Agent) error {
	if ag.LastTokenAt != nil && time.Since(*ag.LastTokenAt) < lastTokenEvery {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE agent SET last_token_at = now() WHERE id = $1
		AND (last_token_at IS NULL OR last_token_at < now() - make_interval(secs => $2))`, ag.ID, lastTokenEvery.Seconds())
	return err
}

// maxAskedApp is what is kept, in bytes, of the name an agent's client asked a token for.
const maxAskedApp = 200

// AgentRefusal is a token request of an agent that was refused, as its organisation may see it.
type AgentRefusal struct {
	TenantID  uuid.UUID
	AgentID   uuid.UUID
	Kind      string    // agent or service
	Delegated bool      // it was for somebody else
	Person    uuid.UUID // whom it was for, when that is an active member of the organisation; else uuid.Nil
	App       string    // the slug of the app asked for, when the organisation has it
	Asked     string    // what the client called it
}

// AgentRefusalOf describes a refused token request of the client: ErrNotFound when the client is no agent's, or the
// organisation's records are being deleted. Somebody who is no member is not named: the log is the organisation's, and
// whoever holds the agent's secret chooses whom to ask for.
func (s *Store) AgentRefusalOf(ctx context.Context, clientID string, userID uuid.UUID, asked string) (AgentRefusal, error) {
	asked = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, asked)
	out := AgentRefusal{Asked: truncate(asked, maxAskedApp)}
	var member bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT a.id, a.tenant_id, a.kind,
				EXISTS (SELECT 1 FROM membership m JOIN app_user u ON u.id = m.user_id WHERE m.tenant_id = a.tenant_id
					AND m.user_id = $2 AND m.status = 'active' AND u.kind = 'human' AND u.status <> 'deleted'),
				coalesce((SELECT p.slug FROM app p JOIN tenant_app ta ON ta.app_id = p.id AND ta.tenant_id = a.tenant_id
					WHERE p.client_id = $3 OR p.slug = $3 OR p.manifest->'auth'->'resources' ? $3
					ORDER BY p.client_id = $3 DESC, p.slug = $3 LIMIT 1), '')
			FROM agent a JOIN tenant t ON t.id = a.tenant_id
			WHERE a.client_id = $1 AND t.status NOT IN ('deleting', 'deleted')`, clientID, userID, asked).
			Scan(&out.AgentID, &out.TenantID, &out.Kind, &member, &out.App))
	})
	out.Delegated = userID != out.AgentID
	if member {
		out.Person = userID
	}
	return out, err
}

// RecordAgentRefusal writes the refusal into the organisation's audit log, with the agent as actor.
func (s *Store) RecordAgentRefusal(ctx context.Context, f AgentRefusal, requestID, reason string) error {
	data := map[string]any{"reason": reason, "delegated": f.Delegated}
	if f.App != "" {
		data["app"] = f.App
	}
	if f.Asked != "" {
		data["asked"] = f.Asked
	}
	if f.Person != uuid.Nil {
		data["user_id"] = f.Person
	}
	// no address: the request came from Keycloak
	ctx = WithActor(ctx, Actor{Kind: f.Kind, ID: f.AgentID, OnBehalfOf: f.Person, RequestID: requestID})
	return s.RecordAudit(ctx, Scope{}, f.TenantID, "agent.token_refused",
		agentSubject(Agent{ID: f.AgentID, TenantID: f.TenantID}), data)
}

// AgentDecision is what a person decided about something an agent did or wanted to do (§20.6).
type AgentDecision struct {
	ID       string    `json:"id"`   // the app's, or for an answer given at Matura one of Matura's
	Kind     string    `json:"kind"` // approval, rejection, override, intervention or stop
	PersonID uuid.UUID `json:"person_id"`
	App      string    `json:"app"` // slug
	Action   string    `json:"action"`
	AtMatura bool      `json:"answered_in_matura"` // the person answered at Matura; otherwise it is the app's word
	Time     time.Time `json:"occurred_at"`
}

// AgentDecisions lists the records of one agent, newest first, a page at a time. An agent that was deleted keeps them.
func (s *Store) AgentDecisions(ctx context.Context, sc Scope, tenantID, agentID uuid.UUID, p Page) (out []AgentDecision, next string, err error) {
	after, err := p.after("agent-oversight", "tss")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM agent WHERE tenant_id = $1 AND id = $2`, tenantID, agentID).Scan(&one); err != nil {
			return mapErr(err)
		}
		rows, err := tx.Query(ctx, `SELECT o.event_id, o.kind, o.person_id, a.slug, o.action, o.at_matura, o.occurred_at
			FROM agent_oversight o JOIN app a ON a.id = o.app_id
			WHERE o.tenant_id = $1 AND o.agent_id = $2 AND ($3 OR (o.occurred_at, a.slug, o.event_id) < ($4, $5, $6))
			ORDER BY o.occurred_at DESC, a.slug DESC, o.event_id DESC LIMIT $7`, tenantID, agentID, after == nil,
			timeOr(keyAt(after, 0)), keyAt(after, 1), keyAt(after, 2), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (d AgentDecision, err error) {
			err = r.Scan(&d.ID, &d.Kind, &d.PersonID, &d.App, &d.Action, &d.AtMatura, &d.Time)
			return d, err
		})
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "agent-oversight", func(d AgentDecision) []string { return []string{timeKey(d.Time), d.App, d.ID} })
	return out, next, nil
}

// DecisionNames names the people and apps of the decisions, by the rules of AuditNames.
func (s *Store) DecisionNames(ctx context.Context, sc Scope, list []AgentDecision) (AuditNames, error) {
	events := make([]AuditEvent, len(list))
	for i, d := range list {
		events[i] = AuditEvent{Actor: AuditActor{ID: &d.PersonID}, Target: "apps/" + d.App}
	}
	return s.AuditNames(ctx, sc, events, true)
}
