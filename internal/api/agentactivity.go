// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// What an agent did (technical specification §20.7).

// How many refused token requests of one agent are recorded, whatever the reasons and whoever they were for: a burst,
// and then ten a minute (per replica).
const (
	agentRefusalRate  = 1.0 / 6
	agentRefusalBurst = 60
)

// agentRefusalTime is how long recording a refusal may take: Keycloak waits three seconds for the answer.
const agentRefusalTime = time.Second

// noteAgentRefused records in the organisation's audit log that a client was refused a token, when it is an agent's:
// for each reason and person as often as other refusals (auditDenied). It never changes the answer.
func (s *Server) noteAgentRefused(r *http.Request, clientID string, userID uuid.UUID, asked string, err error) {
	var ref *store.TokenRefusal
	if !errors.As(err, &ref) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), agentRefusalTime)
	defer cancel()
	f, err := s.store.AgentRefusalOf(ctx, clientID, userID, asked)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err == nil {
		// without a person's id for people the log does not name: whoever asks could make up any number of them
		if ok, _ := s.denied.Take(f.AgentID.String() + " token " + ref.Code + " " + f.Person.String()); !ok {
			return
		}
		if ok, _ := s.agentRefusals.Take(f.AgentID.String()); !ok {
			return
		}
		err = s.store.RecordAgentRefusal(ctx, f, requestID(r), ref.Code)
	}
	if err != nil {
		s.log.WarnContext(ctx, "recording an agent's refused token request", "err", err)
	}
}

// GET /v1/tenants/{tid}/agents/{id}/oversight: owners and admins see what people decided about an agent (§20.6).
func (s *Server) agentDecisions(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	aid, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	include, ok := includeNames(w, r)
	if !ok {
		return
	}
	items, next, err := s.store.AgentDecisions(r.Context(), sc, tid, aid, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := listPage(items, next)
	if include {
		if out["names"], err = s.store.DecisionNames(r.Context(), sc.InTenant(tid), items); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}
