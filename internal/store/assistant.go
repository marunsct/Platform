// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// The in-product assistant's conversations, messages, pending actions, usage and turn leases
// (docs/review/2026-11-29-assistant.md §5.3, §7, §8.2, §10, §12.2).
//
// A conversation belongs to one person in one organisation; every query names both, and row-level security checks
// both as well. Titles, message content, action bodies and cards are sealed with the organisation's key (the
// installation's when tenant keys are off); sealing and opening happen outside the transaction, as everywhere in this
// package, because a tenant's key service may be slow. Callers pass the installation's key manager.

// Errors of pending actions.
var (
	// ErrAssistantActionExpired: the action was not confirmed within its ten minutes.
	ErrAssistantActionExpired = errors.New("this suggestion has expired; ask the assistant again")
	// ErrAssistantActionDecided: the action was already confirmed, cancelled or refused.
	ErrAssistantActionDecided = errors.New("this suggestion was already confirmed or cancelled")
	// ErrAssistantActionTampered: the stored call no longer matches its hash, so it is not executed.
	ErrAssistantActionTampered = errors.New("this suggestion was changed after it was made and is refused")
	// ErrAssistantBusy: the person already has a turn running in this organisation.
	ErrAssistantBusy = errors.New("the assistant is still answering your previous message")
)

// Roles of stored messages.
const (
	AssistantRoleUser      = "user"      // what the person sent: typed, or a choice clicked (Origin)
	AssistantRoleAssistant = "assistant" // the model's answer
	AssistantRoleTool      = "tool"      // a compact summary of what the tools of a turn did, without tenant data
	AssistantRoleOutcome   = "outcome"   // a confirmed action's redacted result
	// AssistantRoleWidget is what the server drew besides text: a question, a button to a page, next steps
	// (docs/review/2026-11-30-assistant-ux.md §5.1). Its content is a JSON object with a type; never sent to the model.
	AssistantRoleWidget = "widget"
)

// Origins of a user message (F7). Only typed text is the person's own words; a choice's text was written by the model,
// and a message that quotes a card (Propose it again) carries the values the model proposed. A user message stored
// without an origin (before migration 0090) has none and counts as neither.
const (
	AssistantOriginTyped  = "typed"
	AssistantOriginChoice = "choice"
	AssistantOriginQuoted = "quoted"
)

// AssistantStep is one thing an answer checked: a documentation section read or an API operation called, by its
// label (the section's title or the operation's summary, never tenant data), and how it ended: done or failed.
type AssistantStep struct {
	Label string `json:"label"`
	State string `json:"state"`
}

// States of a pending action.
const (
	AssistantProposed  = "proposed"
	AssistantExecuting = "executing"
	AssistantDone      = "done"
	AssistantFailed    = "failed"
	AssistantCancelled = "cancelled"
	AssistantExpired   = "expired"
	AssistantRefused   = "refused"
)

// AssistantActionTTL is how long a proposal waits for its confirmation.
const AssistantActionTTL = 10 * time.Minute

// AssistantKeep is how long a conversation is kept after its last change for a retention of days: at least one hour,
// so that a proposal can still be confirmed with retention 0 (§8.2).
func AssistantKeep(days int) time.Duration {
	if days <= 0 {
		return time.Hour
	}
	return time.Duration(days) * 24 * time.Hour
}

// AssistantCallHash is the SHA-256 a pending action's confirmation checks: of the method, the path and the exact body.
func AssistantCallHash(method, path string, body []byte) []byte {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n", method, path)
	h.Write(body)
	return h.Sum(nil)
}

func assistantTitleAAD(id uuid.UUID) string   { return "assistant_conversation:" + id.String() }
func assistantMessageAAD(id uuid.UUID) string { return "assistant_message:" + id.String() }
func assistantChoicesAAD(id uuid.UUID) string { return "assistant_message:" + id.String() + ":choices" }
func assistantBodyAAD(id uuid.UUID) string    { return "assistant_action:" + id.String() + ":body" }
func assistantCardAAD(id uuid.UUID) string    { return "assistant_action:" + id.String() + ":card" }

// AssistantConversation is one person's conversation in one organisation.
type AssistantConversation struct {
	ID        uuid.UUID `json:"id"`
	TenantID  uuid.UUID `json:"tenant_id"`
	UserID    uuid.UUID `json:"user_id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`

	titleSealed []byte
}

// AssistantMessage is one stored message of a conversation.
type AssistantMessage struct {
	ID           uuid.UUID       `json:"id"`
	Seq          int             `json:"seq"`
	Role         string          `json:"role"`
	Content      string          `json:"content"`
	Citations    json.RawMessage `json:"citations"`
	Model        string          `json:"model,omitempty"`
	InputTokens  int             `json:"input_tokens"`
	OutputTokens int             `json:"output_tokens"`
	Tainted      bool            `json:"tainted"`
	// Origin of a user message: AssistantOriginTyped or AssistantOriginChoice; empty for other roles and for user
	// messages stored before origins were recorded.
	Origin string `json:"origin,omitempty"`
	// Choices are those an answer offered the person to click (its ask), kept so that a clicked one is recognised; on
	// a user message, the records the person chose in a question the server wrote (its pick), as kind:id.
	Choices []string `json:"choices,omitempty"`
	// Widget is a widget message's JSON object (its content is then empty).
	Widget json.RawMessage `json:"widget,omitempty"`
	// Steps are what an answer checked.
	Steps     []AssistantStep `json:"steps,omitempty"`
	CreatedAt time.Time       `json:"created_at"`

	sealed, choicesSealed, steps []byte
}

// NewAssistantMessage is a message to append.
type NewAssistantMessage struct {
	Role         string
	Content      string
	Citations    json.RawMessage // a JSON array; nil is []
	Model        string
	InputTokens  int
	OutputTokens int
	Tainted      bool
	Origin       string   // user messages only: AssistantOriginTyped, AssistantOriginChoice or AssistantOriginQuoted
	Choices      []string // what an answer offered, or the records chosen in a pick (AssistantMessage.Choices)
	// ID, when not zero, is the message's id: a widget's is sent to the portal before it is stored.
	ID uuid.UUID
	// Widget is a widget message's JSON object, with a "type"; Content stays empty.
	Widget json.RawMessage
	// Steps are what an answer checked (assistant messages only).
	Steps []AssistantStep
}

// AssistantAction is a change the assistant proposed.
type AssistantAction struct {
	ID             uuid.UUID `json:"id"`
	TenantID       uuid.UUID `json:"tenant_id"`
	UserID         uuid.UUID `json:"user_id"`
	ConversationID uuid.UUID `json:"conversation_id"`
	// TurnSeq is the seq of the person's message whose turn proposed it; the change actions of one turn may be
	// confirmed together.
	TurnSeq     int    `json:"turn_seq"`
	OperationID string `json:"operation_id"`
	Class       string `json:"class"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	// Body is the exact request body; it is opened only when the action is claimed for execution.
	Body       []byte `json:"-"`
	CallSHA256 []byte `json:"-"`
	// Card is what the person is shown, as the server wrote it (JSON).
	Card json.RawMessage `json:"card"`
	// ConfirmWord is what the person types to confirm a sensitive action; empty for a change.
	ConfirmWord  string     `json:"-"`
	Tainted      bool       `json:"tainted"`
	State        string     `json:"state"`
	ExpiresAt    time.Time  `json:"expires_at"`
	ResultStatus *int       `json:"result_status,omitempty"`
	RequestID    string     `json:"request_id,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`

	bodySealed, cardSealed []byte
}

// NewAssistantAction is a proposal to store.
type NewAssistantAction struct {
	TenantID, UserID, ConversationID uuid.UUID
	TurnSeq                          int
	OperationID, Class, Method, Path string
	Body                             []byte
	Card                             json.RawMessage
	ConfirmWord                      string
	Tainted                          bool
}

// AssistantThread is a conversation with its messages and actions.
type AssistantThread struct {
	Conversation AssistantConversation `json:"conversation"`
	Messages     []AssistantMessage    `json:"messages"`
	Actions      []AssistantAction     `json:"actions"`
}

const assistantConversationCols = `id, tenant_id, user_id, title_sealed, created_at, updated_at, expires_at`

func scanAssistantConversation(row pgx.Row) (AssistantConversation, error) {
	var c AssistantConversation
	err := row.Scan(&c.ID, &c.TenantID, &c.UserID, &c.titleSealed, &c.CreatedAt, &c.UpdatedAt, &c.ExpiresAt)
	return c, mapErr(err)
}

const assistantMessageCols = `id, seq, role, content_sealed, citations, model, input_tokens, output_tokens, tainted,
	coalesce(origin, ''), choices_sealed, steps, created_at`

func scanAssistantMessage(row pgx.Row) (AssistantMessage, error) {
	var m AssistantMessage
	err := row.Scan(&m.ID, &m.Seq, &m.Role, &m.sealed, &m.Citations, &m.Model, &m.InputTokens, &m.OutputTokens,
		&m.Tainted, &m.Origin, &m.choicesSealed, &m.steps, &m.CreatedAt)
	if err == nil && len(m.steps) > 0 {
		if err = json.Unmarshal(m.steps, &m.Steps); err != nil {
			err = fmt.Errorf("the steps of message %s: %w", m.ID, err)
		}
	}
	m.steps = nil
	return m, mapErr(err)
}

// the state shows expired for a proposal past its time, whether or not retention has marked it yet
const assistantActionCols = `id, tenant_id, user_id, conversation_id, turn_seq, operation_id, class, method, path,
	body_sealed, call_sha256, card_sealed, confirm_word, tainted,
	CASE WHEN state = 'proposed' AND expires_at <= now() THEN 'expired' ELSE state END,
	expires_at, result_status, coalesce(request_id, ''), created_at, decided_at`

func scanAssistantAction(row pgx.Row) (AssistantAction, error) {
	var a AssistantAction
	err := row.Scan(&a.ID, &a.TenantID, &a.UserID, &a.ConversationID, &a.TurnSeq, &a.OperationID, &a.Class, &a.Method,
		&a.Path, &a.bodySealed, &a.CallSHA256, &a.cardSealed, &a.ConfirmWord, &a.Tainted, &a.State, &a.ExpiresAt,
		&a.ResultStatus, &a.RequestID, &a.CreatedAt, &a.DecidedAt)
	return a, mapErr(err)
}

// seconds is a duration as make_interval takes it.
func seconds(d time.Duration) float64 { return d.Seconds() }

func assistantScope(sc Scope, tenantID, userID uuid.UUID) Scope {
	sc.TenantID, sc.UserID = tenantID, userID
	return sc
}

func (s *Store) sealAssistant(km secrets.KeyManager, tenantID uuid.UUID, plain []byte, aad string) ([]byte, error) {
	out, err := s.forTenant(km, tenantID).Seal(plain, aad)
	if err != nil {
		return nil, fmt.Errorf("sealing assistant data: %w", err)
	}
	return out, nil
}

func openAssistant(km secrets.KeyManager, ct []byte, aad string) ([]byte, error) {
	if len(ct) == 0 {
		return nil, nil
	}
	out, err := km.Open(ct, aad)
	if err != nil {
		return nil, fmt.Errorf("opening assistant data: %w", err)
	}
	return out, nil
}

func (c *AssistantConversation) open(km secrets.KeyManager) error {
	t, err := openAssistant(km, c.titleSealed, assistantTitleAAD(c.ID))
	c.Title, c.titleSealed = string(t), nil
	return err
}

func (m *AssistantMessage) open(km secrets.KeyManager) error {
	t, err := openAssistant(km, m.sealed, assistantMessageAAD(m.ID))
	m.Content, m.sealed = string(t), nil
	if err != nil {
		return err
	}
	if m.Role == AssistantRoleWidget {
		if !json.Valid(t) {
			return fmt.Errorf("opening assistant data: widget %s is not JSON", m.ID)
		}
		m.Widget, m.Content = json.RawMessage(t), ""
	}
	c, err := openAssistant(km, m.choicesSealed, assistantChoicesAAD(m.ID))
	m.choicesSealed = nil
	if err != nil || c == nil {
		return err
	}
	if err := json.Unmarshal(c, &m.Choices); err != nil {
		return fmt.Errorf("opening assistant data: the choices of message %s: %w", m.ID, err)
	}
	return nil
}

func (a *AssistantAction) openCard(km secrets.KeyManager) error {
	t, err := openAssistant(km, a.cardSealed, assistantCardAAD(a.ID))
	a.Card, a.cardSealed = t, nil
	return err
}

// CreateAssistantConversation starts a conversation for the person in the organisation; it is kept for keep after its
// last change (AssistantKeep).
func (s *Store) CreateAssistantConversation(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID uuid.UUID,
	title string, keep time.Duration) (AssistantConversation, error) {
	id := ids.New()
	var sealed []byte
	if title != "" {
		var err error
		if sealed, err = s.sealAssistant(km, tenantID, []byte(title), assistantTitleAAD(id)); err != nil {
			return AssistantConversation{}, err
		}
	}
	var out AssistantConversation
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		var err error
		out, err = scanAssistantConversation(tx.QueryRow(ctx, `INSERT INTO assistant_conversation (id, tenant_id, user_id,
			title_sealed, expires_at) VALUES ($1, $2, $3, $4, now() + make_interval(secs => $5)) RETURNING `+assistantConversationCols,
			id, tenantID, userID, sealed, seconds(keep)))
		return err
	})
	if err != nil {
		return out, err
	}
	out.titleSealed, out.Title = nil, title
	return out, nil
}

// ListAssistantConversations returns the person's conversations in the organisation, most recent first.
func (s *Store) ListAssistantConversations(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID uuid.UUID,
	limit int) ([]AssistantConversation, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []AssistantConversation
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+assistantConversationCols+` FROM assistant_conversation
			WHERE tenant_id = $1 AND user_id = $2 AND expires_at > now() ORDER BY updated_at DESC, id LIMIT $3`,
			tenantID, userID, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantConversation, error) {
			return scanAssistantConversation(r)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if err := out[i].open(km); err != nil {
			return nil, err
		}
	}
	return nonNilSlice(out), nil
}

// AssistantThread returns one of the person's conversations with its messages and actions. ErrNotFound when it is
// not theirs, in this organisation, or has expired.
func (s *Store) AssistantThread(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID, id uuid.UUID) (AssistantThread, error) {
	var out AssistantThread
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		var err error
		out.Conversation, err = scanAssistantConversation(tx.QueryRow(ctx, `SELECT `+assistantConversationCols+`
			FROM assistant_conversation WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND expires_at > now()`,
			tenantID, userID, id))
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+assistantMessageCols+` FROM assistant_message
			WHERE tenant_id = $1 AND user_id = $2 AND conversation_id = $3 ORDER BY seq`, tenantID, userID, id)
		if err != nil {
			return err
		}
		if out.Messages, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantMessage, error) {
			return scanAssistantMessage(r)
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT `+assistantActionCols+` FROM assistant_action
			WHERE tenant_id = $1 AND user_id = $2 AND conversation_id = $3 ORDER BY created_at, id`, tenantID, userID, id)
		if err != nil {
			return err
		}
		out.Actions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantAction, error) {
			return scanAssistantAction(r)
		})
		return err
	})
	if err != nil {
		return out, err
	}
	if err := out.Conversation.open(km); err != nil {
		return out, err
	}
	for i := range out.Messages {
		if err := out.Messages[i].open(km); err != nil {
			return out, err
		}
	}
	for i := range out.Actions {
		out.Actions[i].bodySealed = nil
		if err := out.Actions[i].openCard(km); err != nil {
			return out, err
		}
	}
	out.Messages, out.Actions = nonNilSlice(out.Messages), nonNilSlice(out.Actions)
	return out, nil
}

// DeleteAssistantConversation removes one of the person's conversations with its messages and actions.
func (s *Store) DeleteAssistantConversation(ctx context.Context, sc Scope, tenantID, userID, id uuid.UUID) error {
	return s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM assistant_conversation WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			tenantID, userID, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// DeleteAssistantConversations removes all of the person's conversations in the organisation and says how many.
func (s *Store) DeleteAssistantConversations(ctx context.Context, sc Scope, tenantID, userID uuid.UUID) (int, error) {
	var n int64
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM assistant_conversation WHERE tenant_id = $1 AND user_id = $2`, tenantID, userID)
		n = tag.RowsAffected()
		return err
	})
	return int(n), err
}

// AppendAssistantMessages adds messages to one of the person's conversations, numbering them after the last, and
// keeps the conversation for keep from now. title, when not empty, becomes the conversation's title if it has none.
func (s *Store) AppendAssistantMessages(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID, conversationID uuid.UUID,
	keep time.Duration, title string, msgs []NewAssistantMessage) ([]AssistantMessage, error) {
	type sealedMsg struct {
		id      uuid.UUID
		sealed  []byte
		choices []byte
		origin  *string
		cites   json.RawMessage
		steps   any
	}
	prepared := make([]sealedMsg, len(msgs))
	for i, m := range msgs {
		switch m.Role {
		case AssistantRoleUser, AssistantRoleAssistant, AssistantRoleTool, AssistantRoleOutcome, AssistantRoleWidget:
		default:
			return nil, invalid("unknown message role %q", m.Role)
		}
		content := []byte(m.Content)
		switch {
		case m.Role == AssistantRoleWidget:
			var w struct {
				Type string `json:"type"`
			}
			if m.Content != "" || json.Unmarshal(m.Widget, &w) != nil || w.Type == "" {
				return nil, invalid("a widget is a JSON object with a type, and no content")
			}
			content = m.Widget
		case len(m.Widget) > 0:
			return nil, invalid("only a widget message has a widget")
		}
		var steps any // NULL, or the steps as JSON
		if len(m.Steps) > 0 {
			if m.Role != AssistantRoleAssistant {
				return nil, invalid("only an answer has steps")
			}
			raw, err := json.Marshal(m.Steps)
			if err != nil {
				return nil, err
			}
			steps = json.RawMessage(raw)
		}
		if m.InputTokens < 0 || m.OutputTokens < 0 {
			return nil, invalid("token counts cannot be negative")
		}
		var origin *string
		switch {
		case m.Role == AssistantRoleUser && (m.Origin == AssistantOriginTyped || m.Origin == AssistantOriginChoice):
			origin = &m.Origin
		case m.Role == AssistantRoleUser && m.Origin == AssistantOriginQuoted:
			origin = &m.Origin
		case m.Origin != "":
			return nil, invalid("origin %q is not one of a user message", m.Origin)
		}
		if len(m.Choices) > 0 && m.Role != AssistantRoleAssistant && !(m.Role == AssistantRoleUser && m.Origin == AssistantOriginChoice) {
			return nil, invalid("only an answer offers choices, and only a choice made has records")
		}
		id := m.ID
		if id == uuid.Nil {
			id = ids.New()
		}
		ct, err := s.sealAssistant(km, tenantID, content, assistantMessageAAD(id))
		if err != nil {
			return nil, err
		}
		var choices []byte
		if len(m.Choices) > 0 {
			plain, err := json.Marshal(m.Choices)
			if err != nil {
				return nil, err
			}
			if choices, err = s.sealAssistant(km, tenantID, plain, assistantChoicesAAD(id)); err != nil {
				return nil, err
			}
		}
		cites := m.Citations
		if len(bytes.TrimSpace(cites)) == 0 || string(bytes.TrimSpace(cites)) == "null" {
			cites = json.RawMessage(`[]`)
		}
		prepared[i] = sealedMsg{id: id, sealed: ct, choices: choices, origin: origin, cites: cites, steps: steps}
	}
	var titleSealed []byte
	if title != "" {
		var err error
		if titleSealed, err = s.sealAssistant(km, tenantID, []byte(title), assistantTitleAAD(conversationID)); err != nil {
			return nil, err
		}
	}
	out := make([]AssistantMessage, 0, len(msgs))
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		out = out[:0]
		var seq int
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT max(seq) FROM assistant_message WHERE conversation_id = c.id), 0)
			FROM assistant_conversation c WHERE c.tenant_id = $1 AND c.user_id = $2 AND c.id = $3 AND c.expires_at > now()
			FOR UPDATE OF c`, tenantID, userID, conversationID).Scan(&seq); err != nil {
			return mapErr(err)
		}
		for i, m := range msgs {
			seq++
			p := prepared[i]
			msg, err := scanAssistantMessage(tx.QueryRow(ctx, `INSERT INTO assistant_message (id, tenant_id, user_id,
				conversation_id, seq, role, content_sealed, citations, model, input_tokens, output_tokens, tainted,
				origin, choices_sealed, steps)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) RETURNING `+assistantMessageCols,
				p.id, tenantID, userID, conversationID, seq, m.Role, p.sealed, p.cites, m.Model, m.InputTokens,
				m.OutputTokens, m.Tainted, p.origin, p.choices, p.steps))
			if err != nil {
				return err
			}
			msg.sealed, msg.Content, msg.Widget = nil, m.Content, m.Widget
			msg.choicesSealed, msg.Choices = nil, m.Choices
			out = append(out, msg)
		}
		_, err := tx.Exec(ctx, `UPDATE assistant_conversation SET updated_at = now(), expires_at = now() + make_interval(secs => $4),
			title_sealed = coalesce(title_sealed, $5) WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			tenantID, userID, conversationID, seconds(keep), titleSealed)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateAssistantWidget changes one widget of one of the person's conversations in place: a task form's state
// (docs/review/2026-11-30-assistant-ux.md §12.3). change gets the widget as stored and returns what replaces it, of
// the same type; an error from change is returned as it is and nothing is written. The new content is sealed again
// under the message's id, and written only if the stored content is still what change was given (compare and swap,
// tried again a few times), so that two requests that change one form at once are applied one after the other.
// ErrNotFound when there is no such widget in the conversation for this person and organisation.
func (s *Store) UpdateAssistantWidget(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID, conversationID,
	id uuid.UUID, change func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	sc = assistantScope(sc, tenantID, userID)
	for range 4 {
		var old []byte
		err := s.tx(ctx, sc, func(tx pgx.Tx) error {
			return mapErr(tx.QueryRow(ctx, `SELECT m.content_sealed FROM assistant_message m
				JOIN assistant_conversation c ON c.id = m.conversation_id
				WHERE m.tenant_id = $1 AND m.user_id = $2 AND m.conversation_id = $3 AND m.id = $4 AND m.role = 'widget'
				AND c.tenant_id = $1 AND c.user_id = $2 AND c.expires_at > now()`,
				tenantID, userID, conversationID, id).Scan(&old))
		})
		if err != nil {
			return nil, err
		}
		plain, err := openAssistant(km, old, assistantMessageAAD(id))
		if err != nil {
			return nil, err
		}
		next, err := change(json.RawMessage(plain))
		if err != nil {
			return nil, err
		}
		var was, now struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(plain, &was) != nil || json.Unmarshal(next, &now) != nil || now.Type == "" || now.Type != was.Type {
			return nil, invalid("a widget keeps its type")
		}
		sealed, err := s.sealAssistant(km, tenantID, next, assistantMessageAAD(id))
		if err != nil {
			return nil, err
		}
		var n int64
		err = s.tx(ctx, sc, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE assistant_message SET content_sealed = $5
				WHERE tenant_id = $1 AND user_id = $2 AND conversation_id = $3 AND id = $4 AND role = 'widget'
				AND content_sealed = $6`, tenantID, userID, conversationID, id, sealed, old)
			n = tag.RowsAffected()
			return err
		})
		if err != nil {
			return nil, err
		}
		if n == 1 {
			return next, nil
		}
	}
	return nil, fmt.Errorf("%w: the widget changed while it was being changed", ErrConflict)
}

// CreateAssistantAction stores a proposal, which waits AssistantActionTTL for the person's confirmation.
func (s *Store) CreateAssistantAction(ctx context.Context, sc Scope, km secrets.KeyManager, in NewAssistantAction) (AssistantAction, error) {
	switch {
	case in.Class != "change" && in.Class != "sensitive":
		return AssistantAction{}, invalid("only change and sensitive operations are proposed")
	case in.Method != "POST" && in.Method != "PUT" && in.Method != "PATCH" && in.Method != "DELETE":
		return AssistantAction{}, invalid("a proposal changes something: POST, PUT, PATCH or DELETE")
	case len(in.Path) < 4 || in.Path[:4] != "/v1/":
		return AssistantAction{}, invalid("a proposal calls the organisation API under /v1/")
	case !json.Valid(in.Card):
		return AssistantAction{}, invalid("the card is not JSON")
	}
	id := ids.New()
	var body []byte
	if len(in.Body) > 0 {
		var err error
		if body, err = s.sealAssistant(km, in.TenantID, in.Body, assistantBodyAAD(id)); err != nil {
			return AssistantAction{}, err
		}
	}
	card, err := s.sealAssistant(km, in.TenantID, in.Card, assistantCardAAD(id))
	if err != nil {
		return AssistantAction{}, err
	}
	var out AssistantAction
	err = s.tx(ctx, assistantScope(sc, in.TenantID, in.UserID), func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assistant_conversation WHERE tenant_id = $1
			AND user_id = $2 AND id = $3 AND expires_at > now())`, in.TenantID, in.UserID, in.ConversationID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		var err error
		out, err = scanAssistantAction(tx.QueryRow(ctx, `INSERT INTO assistant_action (id, tenant_id, user_id,
			conversation_id, turn_seq, operation_id, class, method, path, body_sealed, call_sha256, card_sealed,
			confirm_word, tainted, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14,
			now() + make_interval(secs => $15)) RETURNING `+assistantActionCols,
			id, in.TenantID, in.UserID, in.ConversationID, in.TurnSeq, in.OperationID, in.Class, in.Method, in.Path, body,
			AssistantCallHash(in.Method, in.Path, in.Body), card, in.ConfirmWord, in.Tainted, seconds(AssistantActionTTL)))
		return err
	})
	if err != nil {
		return out, err
	}
	out.bodySealed, out.cardSealed, out.Card = nil, nil, in.Card
	return out, nil
}

// AssistantAction returns one of the person's actions with its card (not its body).
func (s *Store) AssistantAction(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID, id uuid.UUID) (AssistantAction, error) {
	var out AssistantAction
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		var err error
		out, err = scanAssistantAction(tx.QueryRow(ctx, `SELECT `+assistantActionCols+` FROM assistant_action
			WHERE tenant_id = $1 AND user_id = $2 AND id = $3`, tenantID, userID, id))
		return err
	})
	if err != nil {
		return out, err
	}
	out.bodySealed = nil
	return out, out.openCard(km)
}

// ClaimAssistantAction moves one of the person's proposals to executing, in one conditional update, so that it runs
// at most once however often it is confirmed, and returns it with its body opened and checked against its hash.
// ErrNotFound when it is not theirs; ErrAssistantActionExpired, ErrAssistantActionDecided; ErrAssistantActionTampered
// (and the action is refused) when the stored call does not match its hash.
func (s *Store) ClaimAssistantAction(ctx context.Context, sc Scope, km secrets.KeyManager, tenantID, userID, id uuid.UUID) (AssistantAction, error) {
	sc = assistantScope(sc, tenantID, userID)
	var out AssistantAction
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		var err error
		out, err = scanAssistantAction(tx.QueryRow(ctx, `UPDATE assistant_action SET state = 'executing', decided_at = now()
			WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND state = 'proposed' AND expires_at > now()
			RETURNING `+assistantActionCols, tenantID, userID, id))
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		cur, err := scanAssistantAction(tx.QueryRow(ctx, `SELECT `+assistantActionCols+` FROM assistant_action
			WHERE tenant_id = $1 AND user_id = $2 AND id = $3`, tenantID, userID, id))
		switch {
		case err != nil:
			return err
		case cur.State == AssistantExpired:
			return ErrAssistantActionExpired
		default:
			return ErrAssistantActionDecided
		}
	})
	if err != nil {
		return out, err
	}
	body, err := openAssistant(km, out.bodySealed, assistantBodyAAD(out.ID))
	if err == nil {
		err = out.openCard(km)
	}
	if err != nil {
		_ = s.FinishAssistantAction(context.WithoutCancel(ctx), sc, tenantID, userID, id, AssistantFailed, 0, "")
		return out, err
	}
	out.Body, out.bodySealed = body, nil
	if !bytes.Equal(AssistantCallHash(out.Method, out.Path, out.Body), out.CallSHA256) {
		_ = s.FinishAssistantAction(context.WithoutCancel(ctx), sc, tenantID, userID, id, AssistantRefused, 0, "")
		return out, ErrAssistantActionTampered
	}
	return out, nil
}

// FinishAssistantAction records how an executing action ended: done or failed with the API's status, or refused.
func (s *Store) FinishAssistantAction(ctx context.Context, sc Scope, tenantID, userID, id uuid.UUID, state string,
	status int, requestID string) error {
	switch state {
	case AssistantDone, AssistantFailed, AssistantRefused:
	default:
		return invalid("an executing action ends done, failed or refused")
	}
	var st *int
	if status != 0 {
		st = &status
	}
	return s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE assistant_action SET state = $4, result_status = $5, request_id = $6
			WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND state = 'executing'`,
			tenantID, userID, id, state, st, nullable(requestID))
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// RefuseAssistantAction marks one of the person's proposals refused without running it (a confirmation the server
// will not accept, such as a wrong typed word for the third time).
func (s *Store) RefuseAssistantAction(ctx context.Context, sc Scope, tenantID, userID, id uuid.UUID) error {
	return s.decideAssistantAction(ctx, sc, tenantID, userID, id, AssistantRefused)
}

// CancelAssistantAction discards one of the person's proposals. ErrAssistantActionDecided when it is no longer
// waiting.
func (s *Store) CancelAssistantAction(ctx context.Context, sc Scope, tenantID, userID, id uuid.UUID) error {
	return s.decideAssistantAction(ctx, sc, tenantID, userID, id, AssistantCancelled)
}

func (s *Store) decideAssistantAction(ctx context.Context, sc Scope, tenantID, userID, id uuid.UUID, state string) error {
	return s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE assistant_action SET state = $4, decided_at = now()
			WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND state = 'proposed'`, tenantID, userID, id, state)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assistant_action WHERE tenant_id = $1 AND user_id = $2
			AND id = $3)`, tenantID, userID, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		return ErrAssistantActionDecided
	})
}

// AssistantUsage is what the assistant used, for one person and day or summed.
type AssistantUsage struct {
	Turns        int   `json:"turns"`
	ToolCalls    int   `json:"tool_calls"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

// Tokens is input and output tokens together.
func (u AssistantUsage) Tokens() int64 { return u.InputTokens + u.OutputTokens }

// AddAssistantUsage adds to the person's counters of the day (UTC).
func (s *Store) AddAssistantUsage(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, day time.Time, add AssistantUsage) error {
	return s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO assistant_usage AS u (tenant_id, user_id, day, turns, tool_calls, input_tokens,
			output_tokens) VALUES ($1, $2, $3::date, $4, $5, $6, $7)
			ON CONFLICT (tenant_id, user_id, day) DO UPDATE SET turns = u.turns + EXCLUDED.turns,
				tool_calls = u.tool_calls + EXCLUDED.tool_calls, input_tokens = u.input_tokens + EXCLUDED.input_tokens,
				output_tokens = u.output_tokens + EXCLUDED.output_tokens`,
			tenantID, userID, day.UTC().Format(time.DateOnly), add.Turns, add.ToolCalls, add.InputTokens, add.OutputTokens)
		return err
	})
}

// AssistantGate is what decides whether a person may start a turn in an organisation, read in one transaction: the
// organisation's own setting, its plan, and the usage the limits count (§8.2, §10).
type AssistantGate struct {
	// Tenant is the organisation's own setting: nil for the installation's default.
	Tenant *bool
	// TenantStatus is the organisation's status (active, suspended, ...).
	TenantStatus string
	// PlanAllows: the plan's features (with the organisation's overrides) do not turn the assistant off.
	PlanAllows bool
	// MonthTokenLimit is max_assistant_tokens_month from the overrides or the plan: nil for none, 0 for off.
	MonthTokenLimit *int64
	// MonthTokens is what the organisation used this calendar month (UTC).
	MonthTokens int64
	// UserToday is what the person used today in this organisation (UTC).
	UserToday AssistantUsage
}

// AssistantGate reads the gate for a person and organisation at now.
func (s *Store) AssistantGate(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, now time.Time) (AssistantGate, error) {
	var out AssistantGate
	day := now.UTC().Format(time.DateOnly)
	month := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		var planLimit, overLimit []byte
		if err := tx.QueryRow(ctx, `SELECT t.assistant, t.status, p.limits -> 'max_assistant_tokens_month',
				t.entitlement_overrides -> 'max_assistant_tokens_month'
			FROM tenant t LEFT JOIN plan p ON p.id = t.plan WHERE t.id = $1`, tenantID).
			Scan(&out.Tenant, &out.TenantStatus, &planLimit, &overLimit); err != nil {
			return mapErr(err)
		}
		limits, err := effectiveLimits(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		allowed, set := limits.Features["assistant"]
		out.PlanAllows = !set || allowed
		for _, raw := range [][]byte{overLimit, planLimit} {
			if len(raw) == 0 || string(raw) == "null" {
				continue
			}
			var n int64
			if json.Unmarshal(raw, &n) == nil {
				if n < 0 { // a negative number is no limit, as for the other limits
					break
				}
				out.MonthTokenLimit = &n
				break
			}
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(input_tokens + output_tokens), 0) FROM assistant_usage
			WHERE tenant_id = $1 AND day >= $2::date`, tenantID, month).Scan(&out.MonthTokens); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT turns, tool_calls, input_tokens, output_tokens FROM assistant_usage
			WHERE tenant_id = $1 AND user_id = $2 AND day = $3::date`, tenantID, userID, day).
			Scan(&out.UserToday.Turns, &out.UserToday.ToolCalls, &out.UserToday.InputTokens, &out.UserToday.OutputTokens)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return out, err
}

// AssistantInstallationUsage sums the whole installation's usage of one day (UTC), for the daily budget and the
// operator's page.
func (s *Store) AssistantInstallationUsage(ctx context.Context, day time.Time) (AssistantUsage, error) {
	var out AssistantUsage
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(sum(turns), 0), coalesce(sum(tool_calls), 0),
			coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0) FROM assistant_usage WHERE day = $1::date`,
			day.UTC().Format(time.DateOnly)).Scan(&out.Turns, &out.ToolCalls, &out.InputTokens, &out.OutputTokens)
	})
	return out, err
}

// AssistantTenantUsage sums an organisation's usage from a day (UTC) on, for its settings page.
func (s *Store) AssistantTenantUsage(ctx context.Context, sc Scope, tenantID uuid.UUID, from time.Time) (AssistantUsage, error) {
	var out AssistantUsage
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(sum(turns), 0), coalesce(sum(tool_calls), 0),
			coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0) FROM assistant_usage
			WHERE tenant_id = $1 AND day >= $2::date`, tenantID, from.UTC().Format(time.DateOnly)).
			Scan(&out.Turns, &out.ToolCalls, &out.InputTokens, &out.OutputTokens)
	})
	return out, err
}

// OtherActiveTenant says whether the installation has an active organisation besides tenantID: whether what the
// installation has for the assistant is shared.
func (s *Store) OtherActiveTenant(ctx context.Context, tenantID uuid.UUID) (bool, error) {
	var other bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant WHERE id <> $1 AND status = 'active')`, tenantID).Scan(&other)
	})
	return other, err
}

// AcquireAssistantTurn takes the person's turn lease in the organisation for ttl. It returns the lease's token, or
// ErrAssistantBusy while another turn of theirs holds an unexpired lease.
func (s *Store) AcquireAssistantTurn(ctx context.Context, sc Scope, tenantID, userID, conversationID uuid.UUID, ttl time.Duration) (uuid.UUID, error) {
	token := ids.New()
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		var got uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO assistant_turn_lease AS l (tenant_id, user_id, conversation_id, token, until)
			VALUES ($1, $2, $3, $4, now() + make_interval(secs => $5))
			ON CONFLICT (tenant_id, user_id) DO UPDATE SET conversation_id = EXCLUDED.conversation_id,
				token = EXCLUDED.token, until = EXCLUDED.until, stop_requested = false WHERE l.until <= now()
			RETURNING token`, tenantID, userID, conversationID, token, seconds(ttl)).Scan(&got)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAssistantBusy
		}
		return err
	})
	return token, err
}

// ReleaseAssistantTurn gives the lease back, if it is still the one taken with token.
func (s *Store) ReleaseAssistantTurn(ctx context.Context, sc Scope, tenantID, userID, token uuid.UUID) error {
	return s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM assistant_turn_lease WHERE tenant_id = $1 AND user_id = $2 AND token = $3`,
			tenantID, userID, token)
		return err
	})
}

// StopAssistantTurn asks the person's running turn in the conversation to stop and returns its lease's token; uuid.Nil
// when none runs there. A conversation that is not theirs is ErrNotFound.
func (s *Store) StopAssistantTurn(ctx context.Context, sc Scope, tenantID, userID, conversationID uuid.UUID) (uuid.UUID, error) {
	var token uuid.UUID
	err := s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		token = uuid.Nil
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM assistant_conversation WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
			tenantID, userID, conversationID).Scan(&one); err != nil {
			return mapErr(err)
		}
		err := tx.QueryRow(ctx, `UPDATE assistant_turn_lease SET stop_requested = true
			WHERE tenant_id = $1 AND user_id = $2 AND conversation_id = $3 AND until > now() RETURNING token`,
			tenantID, userID, conversationID).Scan(&token)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return token, err
}

// AssistantTurnState says whether the lease taken with token is still held, and whether its turn was asked to stop.
func (s *Store) AssistantTurnState(ctx context.Context, sc Scope, tenantID, userID, token uuid.UUID) (held, stop bool, err error) {
	err = s.tx(ctx, assistantScope(sc, tenantID, userID), func(tx pgx.Tx) error {
		held, stop = false, false
		err := tx.QueryRow(ctx, `SELECT stop_requested FROM assistant_turn_lease
			WHERE tenant_id = $1 AND user_id = $2 AND token = $3 AND until > now()`, tenantID, userID, token).Scan(&stop)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		held = err == nil
		return err
	})
	return held, stop, err
}

// AssistantPurge counts what PurgeAssistant removed.
type AssistantPurge struct {
	Conversations int64 `json:"conversations"`
	Expired       int64 `json:"expired_actions"`
	UsageRows     int64 `json:"usage_rows"`
}

// AssistantUsageKept is how long usage counters are kept: a year and a month, for the month-on-month figures.
const AssistantUsageKept = 400 * 24 * time.Hour

// PurgeAssistant is the retention run for the assistant (§8.2): proposals past their time are marked expired, a
// proposal stuck executing for an hour (its replica stopped) is marked failed, conversations past their expiry are
// removed with their messages and actions, and so are stale leases and usage counters older than AssistantUsageKept.
func (s *Store) PurgeAssistant(ctx context.Context) (AssistantPurge, error) {
	var out AssistantPurge
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE assistant_action SET state = 'expired' WHERE state = 'proposed' AND expires_at <= now()`)
		if err != nil {
			return err
		}
		out.Expired = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `UPDATE assistant_action SET state = 'failed' WHERE state = 'executing'
			AND decided_at < now() - interval '1 hour'`); err != nil {
			return err
		}
		if tag, err = tx.Exec(ctx, `DELETE FROM assistant_conversation WHERE expires_at <= now()`); err != nil {
			return err
		}
		out.Conversations = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `DELETE FROM assistant_turn_lease WHERE until <= now()`); err != nil {
			return err
		}
		tag, err = tx.Exec(ctx, `DELETE FROM assistant_usage WHERE day < (now() - make_interval(secs => $1))::date`, seconds(AssistantUsageKept))
		out.UsageRows = tag.RowsAffected()
		return err
	})
	return out, err
}

// purgeTenantAssistant removes everything the assistant holds for an organisation that is being purged.
func purgeTenantAssistant(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	for _, q := range []string{
		`DELETE FROM assistant_conversation WHERE tenant_id = $1`, // messages and actions go with them
		`DELETE FROM assistant_usage WHERE tenant_id = $1`,
		`DELETE FROM assistant_turn_lease WHERE tenant_id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, tenantID); err != nil {
			return err
		}
	}
	return nil
}

// eraseUserAssistant removes a person's conversations, usage and leases in every organisation (their erasure).
func eraseUserAssistant(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	for _, q := range []string{
		`DELETE FROM assistant_conversation WHERE user_id = $1`,
		`DELETE FROM assistant_usage WHERE user_id = $1`,
		`DELETE FROM assistant_turn_lease WHERE user_id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, userID); err != nil {
			return err
		}
	}
	return nil
}

// AssistantExport is one conversation in a person's own data export.
type AssistantExport struct {
	AssistantConversation
	Messages []AssistantMessage `json:"messages"`
	Actions  []AssistantAction  `json:"actions"`
}

// exportUserAssistant reads a person's conversations in every organisation, sealed; openUserAssistant opens them once
// the transaction is over.
func exportUserAssistant(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]AssistantExport, error) {
	rows, err := tx.Query(ctx, `SELECT `+assistantConversationCols+` FROM assistant_conversation WHERE user_id = $1
		ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	convs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantConversation, error) {
		return scanAssistantConversation(r)
	})
	if err != nil {
		return nil, err
	}
	out := make([]AssistantExport, len(convs))
	for i, c := range convs {
		out[i].AssistantConversation = c
		rows, err := tx.Query(ctx, `SELECT `+assistantMessageCols+` FROM assistant_message WHERE conversation_id = $1
			ORDER BY seq`, c.ID)
		if err != nil {
			return nil, err
		}
		if out[i].Messages, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantMessage, error) {
			return scanAssistantMessage(r)
		}); err != nil {
			return nil, err
		}
		rows, err = tx.Query(ctx, `SELECT `+assistantActionCols+` FROM assistant_action WHERE conversation_id = $1
			ORDER BY created_at, id`, c.ID)
		if err != nil {
			return nil, err
		}
		if out[i].Actions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (AssistantAction, error) {
			return scanAssistantAction(r)
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ErrAssistantExportKeys: the export holds sealed conversations and the store has no key ring to open them.
var ErrAssistantExportKeys = errors.New("assistant conversations cannot be opened: the store has no key ring")

func (s *Store) openUserAssistant(exports []AssistantExport) error {
	if len(exports) == 0 {
		return nil
	}
	if s.tenantKeys == nil || s.tenantKeys.ring == nil {
		return ErrAssistantExportKeys
	}
	km := s.tenantKeys.ring
	for i := range exports {
		e := &exports[i]
		if err := e.AssistantConversation.open(km); err != nil {
			return err
		}
		for j := range e.Messages {
			if err := e.Messages[j].open(km); err != nil {
				return err
			}
		}
		for j := range e.Actions {
			a := &e.Actions[j]
			body, err := openAssistant(km, a.bodySealed, assistantBodyAAD(a.ID))
			if err != nil {
				return err
			}
			// the person's own request, as it would have been sent; shown as text in the export
			a.Body, a.bodySealed = body, nil
			if err := a.openCard(km); err != nil {
				return err
			}
		}
		e.Messages, e.Actions = nonNilSlice(e.Messages), nonNilSlice(e.Actions)
	}
	return nil
}

// TenantAssistant returns the organisation's own assistant setting (nil: the installation's default) and the
// organisation record's version.
func (s *Store) TenantAssistant(ctx context.Context, sc Scope, tenantID uuid.UUID) (*bool, int64, error) {
	var on *bool
	var v int64
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT assistant, version FROM tenant WHERE id = $1`, tenantID).Scan(&on, &v))
	})
	return on, v, err
}

// SetTenantAssistant sets the organisation's own assistant setting (nil: back to the installation's default), an
// audited change of the organisation record. ifVersion 0 skips the version check. Apps are not told: the setting is
// not part of the contract's tenant.
func (s *Store) SetTenantAssistant(ctx context.Context, sc Scope, tenantID uuid.UUID, on *bool, ifVersion int64) (Tenant, error) {
	var out Tenant
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var cur *bool
		var v int64
		if err := tx.QueryRow(ctx, `SELECT assistant, version FROM tenant WHERE id = $1 FOR UPDATE`, tenantID).
			Scan(&cur, &v); err != nil {
			return mapErr(err)
		}
		if ifVersion != 0 && ifVersion != v {
			return ErrVersion
		}
		next, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if out, err = scanTenant(tx.QueryRow(ctx, `UPDATE tenant SET assistant = $2, version = $3, updated_at = now()
			WHERE id = $1 RETURNING `+tenantCols, tenantID, on, next)); err != nil {
			return err
		}
		data := map[string]any{"from": assistantSetting(cur), "assistant": assistantSetting(on)}
		if err := audit(ctx, tx, tenantID, "tenant.assistant.changed", "tenants/"+tenantID.String(), data); err != nil {
			return err
		}
		return auditOperator(ctx, tx, sc, tenantID, "tenant.assistant.changed", data)
	})
	return out, err
}

func assistantSetting(on *bool) string {
	switch {
	case on == nil:
		return "default"
	case *on:
		return "on"
	}
	return "off"
}
