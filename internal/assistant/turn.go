// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/redact"
	"github.com/marunsct/Platform/internal/store"
)

// Event is one event of a turn's stream (§12.1). Package api writes each as a server-sent event: "event: <Type>"
// and "data: <Data as JSON>".
type Event struct {
	Type string
	Data any
}

// Event types.
const (
	EventText      = "text"      // {"text"}: a piece of the answer
	EventTool      = "tool"      // {"name", "operation_id", "state", "label"}: a discreet activity line
	EventAsk       = "ask"       // {"question", "choices"}
	EventAction    = "action"    // a store.AssistantAction with its card: a proposal waiting for confirmation
	EventHandoff   = "handoff"   // {"kind", "page", "url", "label", "fields"}: a button
	EventCitations = "citations" // [{"id", "title", "path", "url"}]
	EventUsage     = "usage"     // {"input_tokens", "output_tokens", "tool_calls"}
	EventError     = "error"     // {"code", "detail"}; code declined means: drop the text shown so far
	EventDone      = "done"      // {"message_id", "stop"}
)

// Stops of a turn, in the done event.
const (
	StopEnd       = "end"
	StopToolLimit = "tool_limit"
	StopMaxTokens = "max_tokens"
	StopTimeout   = "timeout"
	StopDeclined  = "declined"
	StopError     = "error"
)

// TurnRequest is one message the person sent.
type TurnRequest struct {
	Principal      Principal
	ConversationID uuid.UUID
	Message        string
	// Page is the portal route the person is on and Record the id of the record they have open, if any: hints for
	// the model, which grant nothing (§12.3).
	Page   string
	Record string
	// Dispatcher makes the turn's reads as the request's user, with the token the request carried.
	Dispatcher Dispatcher
}

// Turn is a started turn: its checks passed, its lease is held and the person's message is stored. Run it, or Close
// it to give the lease back.
type Turn struct {
	s        *Service
	req      TurnRequest
	settings provider.Settings
	lease    uuid.UUID
	thread   store.AssistantThread
	userSeq  int
	origin   string // of the person's message: store.AssistantOriginTyped or store.AssistantOriginChoice
	closed   bool
}

// Citation is a documentation section an answer used.
type Citation struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Path  string `json:"path"`
	URL   string `json:"url,omitempty"`
}

// TurnResult is how a turn ended.
type TurnResult struct {
	MessageID    uuid.UUID
	Stop         string
	Text         string
	Tainted      bool
	ToolCalls    int
	Proposals    []uuid.UUID
	InputTokens  int
	OutputTokens int
}

// StartTurn checks that the person may send this message now (§10), takes their turn lease and stores the message.
// Every refusal is a *Problem, answered before any stream starts.
func (s *Service) StartTurn(ctx context.Context, req TurnRequest) (*Turn, error) {
	p := req.Principal
	st, err := s.require(ctx, p)
	if err != nil {
		return nil, err
	}
	msg := strings.TrimSpace(req.Message)
	switch {
	case msg == "":
		return nil, problem(http.StatusBadRequest, CodeInvalid, "the message is empty")
	case utf8.RuneCountInString(msg) > s.limits.MaxMessageChars:
		return nil, problem(http.StatusUnprocessableEntity, CodeInvalid, "the message is too long")
	case req.Dispatcher == nil:
		return nil, errors.New("assistant: a turn needs a Dispatcher")
	}
	if what, ok := LooksSecret(msg); ok {
		return nil, problem(http.StatusUnprocessableEntity, CodeSecret,
			"the message seems to contain "+what+"; remove it and send again. Secrets are entered in the portal's own forms, never in the conversation")
	}
	now := s.now()
	key := p.TenantID.String() + ":" + p.UserID.String()
	if ok, retry := s.minute.Take(key); !ok {
		pr := problem(http.StatusTooManyRequests, CodeRateLimited, "too many messages; wait a moment")
		pr.RetryAfter = retry
		return nil, pr
	}
	g, err := s.o.Store.Gate(ctx, p, now)
	if err != nil {
		return nil, err
	}
	if g.MonthTokenLimit != nil && g.MonthTokens >= *g.MonthTokenLimit {
		return nil, problem(http.StatusPaymentRequired, CodePlanLimit, "the organisation's plan allows no more assistant use this month")
	}
	if g.UserToday.Turns >= s.limits.TurnsPerDay {
		pr := problem(http.StatusTooManyRequests, CodeRateLimited, "you have reached today's limit of messages to the assistant")
		pr.RetryAfter = time.Until(now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour))
		return nil, pr
	}
	if b := s.limits.DailyTokenBudget; b > 0 {
		u, err := s.o.Store.InstallationUsage(ctx, now)
		if err != nil {
			return nil, err
		}
		if u.Tokens() >= b {
			return nil, problem(http.StatusServiceUnavailable, CodeBudget, "the assistant is unavailable until tomorrow: the installation's daily budget is used up")
		}
	}
	th, err := s.o.Store.Thread(ctx, p, req.ConversationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, problem(http.StatusNotFound, CodeNotFound, "no such conversation")
	}
	if err != nil {
		return nil, err
	}
	turns, chars := 0, 0
	for _, m := range th.Messages {
		if m.Role == store.AssistantRoleUser {
			turns++
		}
		chars += len(m.Content)
	}
	if turns >= s.limits.MaxTurns || chars/4 > s.limits.MaxHistoryTokens {
		return nil, problem(http.StatusConflict, CodeTooLong, "this conversation is long; start a new one to go on")
	}
	lease, err := s.o.Store.AcquireTurn(ctx, p, req.ConversationID, s.limits.TurnTimeout+30*time.Second)
	if errors.Is(err, store.ErrAssistantBusy) {
		return nil, problem(http.StatusConflict, CodeBusy, store.ErrAssistantBusy.Error())
	}
	if err != nil {
		return nil, err
	}
	t := &Turn{s: s, req: req, settings: st, lease: lease, thread: th, origin: originOf(msg, th.Messages)}
	t.req.Message = msg
	title := ""
	if th.Conversation.Title == "" {
		title = titleOf(msg)
	}
	stored, err := s.o.Store.Append(ctx, p, req.ConversationID, s.Keep(), title,
		[]store.NewAssistantMessage{{Role: store.AssistantRoleUser, Content: msg, Origin: t.origin}})
	if err != nil {
		t.Close()
		return nil, err
	}
	t.userSeq = stored[0].Seq
	return t, nil
}

// originOf says whether msg is the text of a choice the assistant offered earlier in the conversation, which the
// portal sends when the person clicks it, or typed (F7). The server decides from the choices it stored, not from
// anything the browser says: a choice's words are the model's, however the message arrived. Someone who types a
// choice's exact text is counted as having chosen it, which can only make the assistant ask again.
func originOf(msg string, history []store.AssistantMessage) string {
	m := sameText(msg)
	for _, h := range history {
		for _, c := range h.Choices {
			if sameText(c) == m {
				return store.AssistantOriginChoice
			}
		}
	}
	return store.AssistantOriginTyped
}

// sameText is s as compared with a choice: spaces collapsed, case ignored.
func sameText(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// titleOf is a conversation's title from its first message.
func titleOf(msg string) string {
	msg = strings.Join(strings.Fields(msg), " ")
	if utf8.RuneCountInString(msg) <= 80 {
		return msg
	}
	r := []rune(msg)
	return string(r[:79]) + "…"
}

// Close gives the turn's lease back. Run does it itself.
func (t *Turn) Close() {
	if t.closed {
		return
	}
	t.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = t.s.o.Store.ReleaseTurn(ctx, t.req.Principal, t.lease)
}

// turnState is what one turn's tools share.
type turnState struct {
	s         *Service
	ctx       context.Context
	p         Principal
	d         Dispatcher
	conv      uuid.UUID
	userSeq   int
	level     string
	emit      func(Event)
	userTexts []string // what the person typed in this conversation, this turn's message last if typed
	typed     string   // this turn's message if the person typed it; empty for a clicked choice
	asked     []string // the choices this turn's questions offered
	tainted   bool
	toolCalls int
	proposals []proposed
	citations []Citation
	summaries []string
	resolved  map[string]resolution // resolutions made for cards in this turn
}

type proposed struct {
	id     uuid.UUID
	op     string
	class  string
	action store.AssistantAction
}

// Run runs the turn to its end: it streams the model's answer and runs the tools the model asks for, within the
// turn's limits, then stores the answer and the usage. It is not cut short when ctx is cancelled (the connection
// dropped): the turn finishes within its timeout and the portal re-reads the conversation (§12.1). emit is called
// in order from this goroutine; what it does with an event (or its failure) does not change the turn.
func (t *Turn) Run(ctx context.Context, emit func(Event)) TurnResult {
	defer t.Close()
	s, p := t.s, t.req.Principal
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.limits.TurnTimeout)
	defer cancel()
	if emit == nil {
		emit = func(Event) {}
	}
	ts := &turnState{s: s, ctx: ctx, p: p, d: t.req.Dispatcher, conv: t.req.ConversationID, userSeq: t.userSeq,
		level: level(t.settings), emit: emit, resolved: map[string]resolution{}}
	history := historyMessages(t.thread.Messages)
	for _, m := range t.thread.Messages {
		// only typed text is the person's own words: a clicked choice was written by the model (F7), and a message
		// stored before origins were recorded is not known to be typed
		if m.Role == store.AssistantRoleUser && m.Origin == store.AssistantOriginTyped {
			ts.userTexts = append(ts.userTexts, m.Content)
		}
		// taint sticks to a conversation: text read in an earlier turn can still be in what the model says now
		if m.Tainted {
			ts.tainted = true
		}
	}
	if t.origin == store.AssistantOriginTyped {
		ts.typed = t.req.Message
		ts.userTexts = append(ts.userTexts, t.req.Message)
	}
	messages := append(history, provider.Message{Role: provider.User, Text: t.req.Message})

	res := TurnResult{Stop: StopEnd}
	var text strings.Builder
	model := ""
	prov := s.o.Models.Provider()
	tools := s.toolsFor(ts.level)
	defs := make([]provider.Tool, len(tools))
	for i, tl := range tools {
		defs[i] = provider.Tool{Name: tl.name, Description: tl.description, Schema: tl.schema}
	}
	note := contextNote(p, ts.level, t.req.Page, t.req.Record)

	for prov != nil {
		remaining := s.limits.MaxOutputTokens - res.OutputTokens
		if remaining <= 0 {
			res.Stop = StopMaxTokens
			text.WriteString(maxTokensText)
			emit(Event{EventText, map[string]string{"text": maxTokensText}})
			break
		}
		if t.settings.MaxOutputTokens > 0 {
			remaining = min(remaining, t.settings.MaxOutputTokens)
		}
		req := provider.Request{System: s.system, Context: note, Tools: defs, Messages: messages, MaxOutputTokens: remaining}
		stream, err := prov.Stream(ctx, req)
		if err != nil {
			res.Stop = t.failed(ctx, err, &text, emit)
			break
		}
		var calls []provider.ToolCall
		var done *provider.Event
		var stepText strings.Builder
		for stream.Next() {
			ev := stream.Event()
			switch ev.Kind {
			case provider.EventText:
				stepText.WriteString(ev.Text)
				emit(Event{EventText, map[string]string{"text": ev.Text}})
			case provider.EventToolCall:
				if ev.ToolCall != nil {
					calls = append(calls, *ev.ToolCall)
				}
			case provider.EventDone:
				e := ev
				done = &e
			}
		}
		serr := stream.Err()
		_ = stream.Close()
		if done == nil {
			if serr == nil {
				serr = &provider.Error{Code: provider.CodeProtocol, Message: "the stream ended without its end"}
			}
			text.WriteString(stepText.String())
			res.Stop = t.failed(ctx, serr, &text, emit)
			break
		}
		in, out := done.Usage.InputTokens, done.Usage.OutputTokens
		if in == 0 && out == 0 { // a provider that reports nothing: four characters a token
			in = requestChars(req) / 4
			out = (stepText.Len() + callChars(calls)) / 4
		}
		res.InputTokens += in
		res.OutputTokens += out
		if done.Model != "" {
			model = done.Model
		}
		if done.Stop == provider.StopRefusal {
			// the partial text is discarded (§11.2): the portal drops what it showed on this error
			text.Reset()
			text.WriteString(declinedText)
			emit(Event{EventError, map[string]string{"code": StopDeclined, "detail": declinedText}})
			res.Stop = StopDeclined
			break
		}
		text.WriteString(stepText.String())
		if done.Message != nil {
			messages = append(messages, *done.Message)
		} else {
			messages = append(messages, provider.Message{Role: provider.Assistant, Text: stepText.String(), ToolCalls: calls})
		}
		if done.Stop == provider.StopMaxTokens {
			res.Stop = StopMaxTokens
			text.WriteString(maxTokensText)
			emit(Event{EventText, map[string]string{"text": maxTokensText}})
			break
		}
		if len(calls) == 0 {
			break
		}
		if ts.toolCalls+len(calls) > s.limits.MaxToolCalls {
			res.Stop = StopToolLimit
			text.WriteString(toolLimitText)
			emit(Event{EventText, map[string]string{"text": toolLimitText}})
			break
		}
		results := make([]provider.ToolResult, 0, len(calls))
		for _, c := range calls {
			results = append(results, ts.run(c))
		}
		messages = append(messages, provider.Message{Role: provider.User, ToolResults: results})
		if ctx.Err() != nil {
			res.Stop = StopTimeout
			text.WriteString(timeoutText)
			emit(Event{EventText, map[string]string{"text": timeoutText}})
			break
		}
	}
	if prov == nil {
		res.Stop = StopError
		text.WriteString(unavailableTxt)
		emit(Event{EventError, map[string]string{"code": CodeUnavailable, "detail": unavailableTxt}})
	}

	res.Text, res.Tainted, res.ToolCalls = text.String(), ts.tainted, ts.toolCalls
	for _, pr := range ts.proposals {
		res.Proposals = append(res.Proposals, pr.id)
	}
	// stored with a context of its own: the turn's may have run out
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer scancel()
	cites, _ := json.Marshal(nonNil(ts.citations))
	var msgs []store.NewAssistantMessage
	if len(ts.summaries) > 0 {
		msgs = append(msgs, store.NewAssistantMessage{Role: store.AssistantRoleTool, Content: strings.Join(ts.summaries, "\n")})
	}
	msgs = append(msgs, store.NewAssistantMessage{Role: store.AssistantRoleAssistant, Content: res.Text, Citations: cites,
		Model: model, InputTokens: res.InputTokens, OutputTokens: res.OutputTokens, Tainted: ts.tainted, Choices: ts.asked})
	if stored, err := s.o.Store.Append(sctx, p, t.req.ConversationID, s.Keep(), "", msgs); err != nil {
		s.log.Warn("assistant: storing a turn's answer failed", "conversation", t.req.ConversationID, "err", err)
	} else {
		res.MessageID = stored[len(stored)-1].ID
	}
	if err := s.o.Store.AddUsage(sctx, p, s.now(), store.AssistantUsage{Turns: 1, ToolCalls: ts.toolCalls,
		InputTokens: int64(res.InputTokens), OutputTokens: int64(res.OutputTokens)}); err != nil {
		s.log.Warn("assistant: recording usage failed", "err", err)
	}
	if len(ts.citations) > 0 {
		emit(Event{EventCitations, ts.citations})
	}
	emit(Event{EventUsage, map[string]int{"input_tokens": res.InputTokens, "output_tokens": res.OutputTokens,
		"tool_calls": ts.toolCalls}})
	emit(Event{EventDone, map[string]any{"message_id": res.MessageID, "stop": res.Stop}})
	// counts and timings only: never prompts, results or output (§8.1)
	s.log.Info("assistant turn", "conversation", t.req.ConversationID, "stop", res.Stop, "tool_calls", ts.toolCalls,
		"proposals", len(ts.proposals), "input_tokens", res.InputTokens, "output_tokens", res.OutputTokens,
		"tainted", ts.tainted)
	return res
}

// failed ends a turn on a provider or network failure: whatever text came stays, and the person is told.
func (t *Turn) failed(ctx context.Context, err error, text *strings.Builder, emit func(Event)) string {
	if ctx.Err() != nil {
		text.WriteString(timeoutText)
		emit(Event{EventText, map[string]string{"text": timeoutText}})
		return StopTimeout
	}
	code := string(provider.CodeUnavailable)
	var pe *provider.Error
	if errors.As(err, &pe) {
		code = string(pe.Code)
	}
	if text.Len() > 0 {
		text.WriteString("\n\n")
	}
	text.WriteString(unavailableTxt)
	emit(Event{EventError, map[string]string{"code": CodeUnavailable, "detail": unavailableTxt, "provider_code": code}})
	return StopError
}

// historyMessages turns the stored conversation into the model's history: plain text, with the compact tool
// summaries and the outcomes of confirmed actions as notes on the assistant's side, never as the person's words.
// Consecutive messages of one side are joined.
func historyMessages(stored []store.AssistantMessage) []provider.Message {
	var out []provider.Message
	add := func(role provider.Role, text string) {
		if text == "" {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Text += "\n\n" + text
			return
		}
		out = append(out, provider.Message{Role: role, Text: text})
	}
	for _, m := range stored {
		switch m.Role {
		case store.AssistantRoleUser:
			add(provider.User, m.Content)
		case store.AssistantRoleAssistant:
			add(provider.Assistant, m.Content)
		case store.AssistantRoleTool:
			add(provider.Assistant, "[What the tools did in this turn]\n"+m.Content)
		case store.AssistantRoleOutcome:
			add(provider.Assistant, "[Matura: "+m.Content+"]")
		}
	}
	return out
}

func requestChars(r provider.Request) int {
	n := len(r.System) + len(r.Context)
	for _, t := range r.Tools {
		n += len(t.Name) + len(t.Description) + len(t.Schema)
	}
	for _, m := range r.Messages {
		n += len(m.Text)
		for _, c := range m.ToolCalls {
			n += len(c.Name) + len(c.Input)
		}
		for _, tr := range m.ToolResults {
			n += len(tr.Content)
		}
	}
	return n
}

func callChars(calls []provider.ToolCall) int {
	n := 0
	for _, c := range calls {
		n += len(c.Name) + len(c.Input)
	}
	return n
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// redacted is what the model may see of one response, through the redactor.
func (ts *turnState) redacted(op string, r Response) (redact.Result, error) {
	return ts.s.redact.Response(op, r.Status, r.Header, r.Body)
}
