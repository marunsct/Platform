// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// Store is what the orchestrator keeps: conversations, messages, actions, usage and the turn lease, always for the
// principal's own person and organisation. NewStore implements it over *store.Store; tests use a fake.
type Store interface {
	Gate(ctx context.Context, p Principal, now time.Time) (store.AssistantGate, error)
	InstallationUsage(ctx context.Context, day time.Time) (store.AssistantUsage, error)
	// TenantUsage is what the principal's organisation used on day (UTC).
	TenantUsage(ctx context.Context, p Principal, day time.Time) (store.AssistantUsage, error)
	// Shared says whether the installation has an active organisation besides the principal's.
	Shared(ctx context.Context, p Principal) (bool, error)
	AddUsage(ctx context.Context, p Principal, day time.Time, u store.AssistantUsage) error
	AcquireTurn(ctx context.Context, p Principal, conversation uuid.UUID, ttl time.Duration) (uuid.UUID, error)
	ReleaseTurn(ctx context.Context, p Principal, token uuid.UUID) error
	// StopTurn asks the person's running turn in the conversation to stop, on whichever replica it runs, and returns its
	// lease's token; uuid.Nil when none runs.
	StopTurn(ctx context.Context, p Principal, conversation uuid.UUID) (uuid.UUID, error)
	// TurnState says whether the lease is still held and whether its turn was asked to stop.
	TurnState(ctx context.Context, p Principal, token uuid.UUID) (held, stop bool, err error)

	CreateConversation(ctx context.Context, p Principal, title string, keep time.Duration) (store.AssistantConversation, error)
	Conversations(ctx context.Context, p Principal, limit int) ([]store.AssistantConversation, error)
	Thread(ctx context.Context, p Principal, conversation uuid.UUID) (store.AssistantThread, error)
	DeleteConversation(ctx context.Context, p Principal, conversation uuid.UUID) error
	DeleteConversations(ctx context.Context, p Principal) (int, error)
	Append(ctx context.Context, p Principal, conversation uuid.UUID, keep time.Duration, title string,
		msgs []store.NewAssistantMessage) ([]store.AssistantMessage, error)
	// UpdateWidget changes one stored widget in place (a task form's state): change gets it as stored and returns its
	// replacement, applied only if nothing changed it meanwhile (store.Store.UpdateAssistantWidget).
	UpdateWidget(ctx context.Context, p Principal, conversation, id uuid.UUID,
		change func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)

	CreateAction(ctx context.Context, p Principal, a store.NewAssistantAction) (store.AssistantAction, error)
	Action(ctx context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error)
	ClaimAction(ctx context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error)
	FinishAction(ctx context.Context, p Principal, id uuid.UUID, state string, status int, requestID string) error
	CancelAction(ctx context.Context, p Principal, id uuid.UUID) error

	// RecordRefusal writes assistant.action.refused to the organisation's audit log: a proposal the server refused
	// on policy grounds, with the operation and the reason, never the body (§9). The actor comes from ctx.
	RecordRefusal(ctx context.Context, p Principal, operationID, reason string, data map[string]any) error
}

// NewStore is the Store over maturad's database. km is the installation's key manager (*secrets.Ring): content is
// sealed under the organisation's key through it.
func NewStore(st *store.Store, km secrets.KeyManager) Store { return &dbStore{st: st, km: km} }

type dbStore struct {
	st *store.Store
	km secrets.KeyManager
}

func scope(p Principal) store.Scope { return store.Scope{TenantID: p.TenantID, UserID: p.UserID} }

func (d *dbStore) Gate(ctx context.Context, p Principal, now time.Time) (store.AssistantGate, error) {
	return d.st.AssistantGate(ctx, scope(p), p.TenantID, p.UserID, now)
}

func (d *dbStore) InstallationUsage(ctx context.Context, day time.Time) (store.AssistantUsage, error) {
	return d.st.AssistantInstallationUsage(ctx, day)
}

func (d *dbStore) TenantUsage(ctx context.Context, p Principal, day time.Time) (store.AssistantUsage, error) {
	return d.st.AssistantTenantUsage(ctx, scope(p), p.TenantID, day)
}

func (d *dbStore) Shared(ctx context.Context, p Principal) (bool, error) {
	return d.st.OtherActiveTenant(ctx, p.TenantID)
}

func (d *dbStore) AddUsage(ctx context.Context, p Principal, day time.Time, u store.AssistantUsage) error {
	return d.st.AddAssistantUsage(ctx, scope(p), p.TenantID, p.UserID, day, u)
}

func (d *dbStore) AcquireTurn(ctx context.Context, p Principal, conversation uuid.UUID, ttl time.Duration) (uuid.UUID, error) {
	return d.st.AcquireAssistantTurn(ctx, scope(p), p.TenantID, p.UserID, conversation, ttl)
}

func (d *dbStore) ReleaseTurn(ctx context.Context, p Principal, token uuid.UUID) error {
	return d.st.ReleaseAssistantTurn(ctx, scope(p), p.TenantID, p.UserID, token)
}

func (d *dbStore) StopTurn(ctx context.Context, p Principal, conversation uuid.UUID) (uuid.UUID, error) {
	return d.st.StopAssistantTurn(ctx, scope(p), p.TenantID, p.UserID, conversation)
}

func (d *dbStore) TurnState(ctx context.Context, p Principal, token uuid.UUID) (held, stop bool, err error) {
	return d.st.AssistantTurnState(ctx, scope(p), p.TenantID, p.UserID, token)
}

func (d *dbStore) CreateConversation(ctx context.Context, p Principal, title string, keep time.Duration) (store.AssistantConversation, error) {
	return d.st.CreateAssistantConversation(ctx, scope(p), d.km, p.TenantID, p.UserID, title, keep)
}

func (d *dbStore) Conversations(ctx context.Context, p Principal, limit int) ([]store.AssistantConversation, error) {
	return d.st.ListAssistantConversations(ctx, scope(p), d.km, p.TenantID, p.UserID, limit)
}

func (d *dbStore) Thread(ctx context.Context, p Principal, conversation uuid.UUID) (store.AssistantThread, error) {
	return d.st.AssistantThread(ctx, scope(p), d.km, p.TenantID, p.UserID, conversation)
}

func (d *dbStore) DeleteConversation(ctx context.Context, p Principal, conversation uuid.UUID) error {
	return d.st.DeleteAssistantConversation(ctx, scope(p), p.TenantID, p.UserID, conversation)
}

func (d *dbStore) DeleteConversations(ctx context.Context, p Principal) (int, error) {
	return d.st.DeleteAssistantConversations(ctx, scope(p), p.TenantID, p.UserID)
}

func (d *dbStore) Append(ctx context.Context, p Principal, conversation uuid.UUID, keep time.Duration, title string,
	msgs []store.NewAssistantMessage) ([]store.AssistantMessage, error) {
	return d.st.AppendAssistantMessages(ctx, scope(p), d.km, p.TenantID, p.UserID, conversation, keep, title, msgs)
}

func (d *dbStore) UpdateWidget(ctx context.Context, p Principal, conversation, id uuid.UUID,
	change func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return d.st.UpdateAssistantWidget(ctx, scope(p), d.km, p.TenantID, p.UserID, conversation, id, change)
}

func (d *dbStore) CreateAction(ctx context.Context, p Principal, a store.NewAssistantAction) (store.AssistantAction, error) {
	a.TenantID, a.UserID = p.TenantID, p.UserID
	return d.st.CreateAssistantAction(ctx, scope(p), d.km, a)
}

func (d *dbStore) Action(ctx context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error) {
	return d.st.AssistantAction(ctx, scope(p), d.km, p.TenantID, p.UserID, id)
}

func (d *dbStore) ClaimAction(ctx context.Context, p Principal, id uuid.UUID) (store.AssistantAction, error) {
	return d.st.ClaimAssistantAction(ctx, scope(p), d.km, p.TenantID, p.UserID, id)
}

func (d *dbStore) FinishAction(ctx context.Context, p Principal, id uuid.UUID, state string, status int, requestID string) error {
	return d.st.FinishAssistantAction(ctx, scope(p), p.TenantID, p.UserID, id, state, status, requestID)
}

func (d *dbStore) CancelAction(ctx context.Context, p Principal, id uuid.UUID) error {
	return d.st.CancelAssistantAction(ctx, scope(p), p.TenantID, p.UserID, id)
}

func (d *dbStore) RecordRefusal(ctx context.Context, p Principal, operationID, reason string, data map[string]any) error {
	ev := map[string]any{"operation_id": operationID, "reason": reason}
	for k, v := range data {
		ev[k] = v
	}
	return d.st.RecordAudit(ctx, scope(p), p.TenantID, "assistant.action.refused", "assistant/"+operationID, ev)
}
