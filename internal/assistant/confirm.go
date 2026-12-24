// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Confirmation (§5.3): only the person who was asked, before the proposal expires, once; for a sensitive one with
// the word on the card typed; and only the call exactly as stored, whose hash still matches. The model has no tool
// that confirms: only the person's own request to the confirm route calls Confirm.

// ConfirmRequest is the person pressing Confirm on a card.
type ConfirmRequest struct {
	Principal Principal
	ActionID  uuid.UUID
	// Typed is what the person typed for a sensitive proposal.
	Typed string
	// Dispatcher makes the call as the confirming request's user, with that request's token.
	Dispatcher Dispatcher
}

// ConfirmResult is the outcome of a confirmed action. Response is the API's whole answer, for the person's screen
// only: package api returns it with Cache-Control: no-store, and a one-time value in it opens the portal's
// shown-once dialog. It is never stored and never reaches the model.
type ConfirmResult struct {
	Action   store.AssistantAction
	Response Response
	// Next are the steps offered once the change is done, written by the server (also stored as a widget).
	Next []NextStep
}

// Confirm executes one proposal.
func (s *Service) Confirm(ctx context.Context, req ConfirmRequest) (ConfirmResult, error) {
	p := req.Principal
	st, err := s.require(ctx, p)
	if err != nil {
		return ConfirmResult{}, err
	}
	a, err := s.o.Store.Action(ctx, p, req.ActionID)
	if err != nil {
		return ConfirmResult{}, actionProblem(err)
	}
	if err := stateProblem(a.State); err != nil {
		return ConfirmResult{Action: a}, err
	}
	if a.Class == "sensitive" && !typedMatches(a.ConfirmWord, req.Typed) {
		// not consumed: the person may type it again
		return ConfirmResult{Action: a}, problem(http.StatusUnprocessableEntity, CodeTyped,
			"type "+quote(a.ConfirmWord)+" to confirm")
	}
	return s.execute(ctx, p, level(st), req.Dispatcher, a.ID)
}

// ConfirmBatch executes several change proposals of one turn together, with one press (§5.3): at most MaxBatch,
// all of class change, all of one turn of one conversation, and all still waiting. Sensitive proposals, and those
// of a tainted turn, are always confirmed one by one. The results are in the order of ids; one that fails does not stop the others.
func (s *Service) ConfirmBatch(ctx context.Context, p Principal, ids []uuid.UUID, d Dispatcher) ([]ConfirmResult, error) {
	st, err := s.require(ctx, p)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 || len(ids) > s.limits.MaxBatch {
		return nil, problem(http.StatusBadRequest, CodeNotBatchable, "confirm between one and the batch limit of proposals together")
	}
	var conv uuid.UUID
	turn := -1
	seen := map[uuid.UUID]bool{}
	for _, id := range ids {
		if seen[id] {
			return nil, problem(http.StatusBadRequest, CodeNotBatchable, "a proposal is listed twice")
		}
		seen[id] = true
		a, err := s.o.Store.Action(ctx, p, id)
		if err != nil {
			return nil, actionProblem(err)
		}
		if err := stateProblem(a.State); err != nil {
			return nil, err
		}
		if a.Class != "change" {
			return nil, problem(http.StatusBadRequest, CodeNotBatchable, "sensitive proposals are confirmed one by one")
		}
		if a.Tainted {
			return nil, problem(http.StatusBadRequest, CodeNotBatchable,
				"proposals made after reading your organisation's data are confirmed one by one")
		}
		if turn >= 0 && (a.ConversationID != conv || a.TurnSeq != turn) {
			return nil, problem(http.StatusBadRequest, CodeNotBatchable, "only the proposals of one turn are confirmed together")
		}
		conv, turn = a.ConversationID, a.TurnSeq
	}
	out := make([]ConfirmResult, 0, len(ids))
	for _, id := range ids {
		r, err := s.execute(ctx, p, level(st), d, id)
		if err != nil {
			if pr, ok := AsProblem(err); ok && pr.Status < 500 {
				out = append(out, r)
				continue
			}
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// execute claims the action (proposed → executing, once), checks its hash, makes the stored call and records the
// outcome, with a redacted note of it in the conversation for the model's next turn.
func (s *Service) execute(ctx context.Context, p Principal, lvl string, d Dispatcher, id uuid.UUID) (ConfirmResult, error) {
	if d == nil {
		return ConfirmResult{}, errors.New("assistant: a confirmation needs a Dispatcher")
	}
	a, err := s.o.Store.ClaimAction(ctx, p, id)
	if errors.Is(err, store.ErrAssistantActionTampered) {
		_ = s.o.Store.RecordRefusal(ctx, p, a.OperationID, "tampered", map[string]any{"action": id.String(),
			"conversation": a.ConversationID.String()})
	}
	if err != nil {
		return ConfirmResult{Action: a}, actionProblem(err)
	}
	e, ok := s.o.Catalogue.Get(a.OperationID)
	path, rawQuery, _ := strings.Cut(a.Path, "?")
	query, qerr := url.ParseQuery(rawQuery)
	m, params, matched := s.o.Catalogue.Match(a.Method, path)
	var body map[string]any
	if len(a.Body) > 0 && decodeJSON(a.Body, &body) != nil {
		qerr = errors.New("the stored body is not a JSON object")
	}
	tid, hasTenant := params["tid"]
	// the catalogue may have changed since the proposal (a new release): what is no longer proposable is not run;
	// and the call stays in the conversation's organisation
	if !ok || !matched || m.ID != e.ID || qerr != nil || !e.ClassFor(body).Proposable() ||
		hasTenant && tid != p.TenantID.String() || !hasTenant && !strings.HasPrefix(path, "/v1/me") ||
		strings.Contains(path, "/assistant") {
		_ = s.o.Store.FinishAction(ctx, p, id, store.AssistantRefused, 0, "")
		_ = s.o.Store.RecordRefusal(ctx, p, a.OperationID, "not-allowed", map[string]any{"action": id.String()})
		a.State = store.AssistantRefused
		return ConfirmResult{Action: a}, problem(http.StatusConflict, CodeDecided, "this suggestion can no longer be made")
	}
	call := Call{OperationID: a.OperationID, Method: a.Method, Path: path, Query: query, Body: a.Body,
		ConversationID: a.ConversationID, ActionID: a.ID}
	if a.Method == http.MethodPost {
		call.IdempotencyKey = a.ID.String()
	}
	resp, err := d.Do(ctx, call)
	// recorded whatever happens to the request that confirmed it
	sctx := context.WithoutCancel(ctx)
	if err != nil {
		_ = s.o.Store.FinishAction(sctx, p, id, store.AssistantFailed, 0, "")
		a.State = store.AssistantFailed
		return ConfirmResult{Action: a}, problem(http.StatusBadGateway, CodeUnavailable, "the change could not be made")
	}
	state := store.AssistantDone
	if resp.Status < 200 || resp.Status > 299 {
		state = store.AssistantFailed
	}
	if err := s.o.Store.FinishAction(sctx, p, id, state, resp.Status, resp.RequestID); err != nil {
		s.log.Warn("assistant: recording an action's outcome failed", "action", id, "err", err)
	}
	a.State, a.RequestID = state, resp.RequestID
	st := resp.Status
	a.ResultStatus = &st
	a.Body = nil

	// what the model learns of it: the redacted result, never a one-time value
	note := map[string]any{"action_id": a.ID, "operation_id": a.OperationID, "status": resp.Status}
	tainted := false
	if res, rerr := s.redact.Response(a.OperationID, resp.Status, resp.Header, resp.Body); rerr == nil {
		note["result"] = json.RawMessage(res.Body)
		tainted = res.Tainted
	}
	if resp.Status == http.StatusPreconditionFailed {
		note["note"] = "the record changed since the proposal; propose it again if the person still wants it"
	}
	raw, _ := json.Marshal(note)
	what := "the person confirmed an action; its outcome: " + string(raw)
	msgs := []store.NewAssistantMessage{{Role: store.AssistantRoleOutcome, Content: what, Tainted: tainted}}
	var next []NextStep
	if state == store.AssistantDone {
		var c Card
		_ = json.Unmarshal(a.Card, &c)
		if next = s.nextAfterConfirm(p, lvl, e, c.Task); len(next) > 0 {
			msgs = append(msgs, newNext(next).message())
		}
	}
	if _, err := s.o.Store.Append(sctx, p, a.ConversationID, s.Keep(), "", msgs); err != nil {
		s.log.Warn("assistant: storing an action's outcome failed", "action", id, "err", err)
	}
	return ConfirmResult{Action: a, Response: resp, Next: next}, nil
}

// Cancel discards a proposal, and tells the model so in the conversation.
func (s *Service) Cancel(ctx context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error) {
	a, err := s.o.Store.Action(ctx, p, id)
	if err != nil {
		return a, actionProblem(err)
	}
	if err := s.o.Store.CancelAction(ctx, p, id); err != nil {
		return a, actionProblem(err)
	}
	a.State = store.AssistantCancelled
	raw, _ := json.Marshal(map[string]any{"action_id": a.ID, "operation_id": a.OperationID})
	if _, err := s.o.Store.Append(context.WithoutCancel(ctx), p, a.ConversationID, s.Keep(), "", []store.NewAssistantMessage{
		{Role: store.AssistantRoleOutcome, Content: "the person cancelled a proposal: " + string(raw)}}); err != nil {
		s.log.Warn("assistant: storing a cancellation failed", "action", id, "err", err)
	}
	return a, nil
}

func typedMatches(want, typed string) bool {
	if want == "" {
		want = "confirm"
	}
	return strings.EqualFold(strings.TrimSpace(typed), strings.TrimSpace(want))
}

func quote(s string) string { return "“" + s + "”" }

func stateProblem(state string) error {
	switch state {
	case store.AssistantProposed:
		return nil
	case store.AssistantExpired:
		return problem(http.StatusGone, CodeExpired, store.ErrAssistantActionExpired.Error())
	}
	return problem(http.StatusConflict, CodeDecided, store.ErrAssistantActionDecided.Error())
}

func actionProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return problem(http.StatusNotFound, CodeNotFound, "no such suggestion")
	case errors.Is(err, store.ErrAssistantActionExpired):
		return problem(http.StatusGone, CodeExpired, err.Error())
	case errors.Is(err, store.ErrAssistantActionDecided):
		return problem(http.StatusConflict, CodeDecided, err.Error())
	case errors.Is(err, store.ErrAssistantActionTampered):
		return problem(http.StatusConflict, CodeTampered, err.Error())
	}
	return err
}

// --- conversations ------------------------------------------------------------------------------------------------

// StartConversation starts an empty conversation for the person in the organisation.
func (s *Service) StartConversation(ctx context.Context, p Principal) (store.AssistantConversation, error) {
	if _, err := s.require(ctx, p); err != nil {
		return store.AssistantConversation{}, err
	}
	return s.o.Store.CreateConversation(ctx, p, "", s.Keep())
}

// Conversations lists the person's conversations in the organisation, newest first.
func (s *Service) Conversations(ctx context.Context, p Principal) ([]store.AssistantConversation, error) {
	if _, err := s.require(ctx, p); err != nil {
		return nil, err
	}
	return s.o.Store.Conversations(ctx, p, 50)
}

// Conversation returns one of the person's conversations with its messages and proposals.
func (s *Service) Conversation(ctx context.Context, p Principal, id uuid.UUID) (store.AssistantThread, error) {
	if _, err := s.require(ctx, p); err != nil {
		return store.AssistantThread{}, err
	}
	th, err := s.o.Store.Thread(ctx, p, id)
	if errors.Is(err, store.ErrNotFound) {
		return th, problem(http.StatusNotFound, CodeNotFound, "no such conversation")
	}
	return th, err
}

// DeleteConversation removes one of the person's conversations. It works while the assistant is off, too: people
// can always delete what they said.
func (s *Service) DeleteConversation(ctx context.Context, p Principal, id uuid.UUID) error {
	err := s.o.Store.DeleteConversation(ctx, p, id)
	if errors.Is(err, store.ErrNotFound) {
		return problem(http.StatusNotFound, CodeNotFound, "no such conversation")
	}
	return err
}

// DeleteConversations removes all of the person's conversations in the organisation.
func (s *Service) DeleteConversations(ctx context.Context, p Principal) (int, error) {
	return s.o.Store.DeleteConversations(ctx, p)
}
