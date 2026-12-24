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
	EventText = "text" // {"text"}: a piece of the answer
	EventTool = "tool" // {"name", "operation_id", "state", "label"}: a discreet activity line
	// EventAsk is an AskWidget with, for one release, the old {"question", "choices"} of its first question.
	EventAsk    = "ask"
	EventAction = "action" // a store.AssistantAction with its card: a proposal waiting for confirmation
	// EventHandoff is {"id", "kind", "page", "url", "label", "fields", "why", "prefill"}: a button (a widget).
	EventHandoff   = "handoff"
	EventCitations = "citations" // [{"id", "title", "path", "url"}]
	// EventNext is a NextWidget: at most three next steps, written by the server.
	EventNext = "next"
	// EventForm is a FormWidget: a task's form, written by the server (start_task).
	EventForm  = "form"
	EventUsage = "usage" // {"input_tokens", "output_tokens", "tool_calls"}
	// EventError is {"code", "detail", "retry"}; code declined means: drop the text shown so far. retry says whether
	// sending the same message again may help.
	EventError = "error"
	EventDone  = "done" // {"message_id", "stop"}
)

// Stops of a turn, in the done event.
const (
	StopEnd       = "end"
	StopToolLimit = "tool_limit"
	StopMaxTokens = "max_tokens"
	StopTimeout   = "timeout"
	StopStopped   = "stopped" // the person stopped it
	StopDeclined  = "declined"
	StopError     = "error"
)

// TurnRequest is one message the person sent: what they typed (Message), their answer to the latest question
// (Answer), or the request to propose a decided proposal again (Repeat). Exactly one of the three is given.
type TurnRequest struct {
	Principal      Principal
	ConversationID uuid.UUID
	Message        string
	// Answer answers the conversation's latest question (§5.2); the server writes the person's message from it.
	Answer *Answer
	// Repeat is a proposal of this conversation that is no longer waiting ("Propose it again"); the server writes the
	// person's message from its card, and it is not their own words.
	Repeat uuid.UUID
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
	stop     <-chan struct{} // closed when the person stops the turn through this replica
	thread   store.AssistantThread
	userSeq  int
	in       input
	budgets  []budget
	closed   bool
}

// input is what a turn starts from: the person's messages to store, in order, and what the model is sent.
type input struct {
	msgs  []store.NewAssistantMessage
	text  string // what the model is sent as the person's message
	typed string // the part the person typed: their own words
	taint bool   // it holds text written in the organisation (an option read from its data)
	// picked are the records the person chose in a question the server wrote (pick), as targetKey names them
	picked []string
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
	given := 0
	for _, g := range []bool{msg != "", req.Answer != nil, req.Repeat != uuid.Nil} {
		if g {
			given++
		}
	}
	switch {
	case given == 0:
		return nil, problem(http.StatusBadRequest, CodeInvalid, "the message is empty")
	case given > 1:
		return nil, problem(http.StatusBadRequest, CodeInvalid, "send one of message, answer and repeat")
	case utf8.RuneCountInString(msg) > s.limits.MaxMessageChars:
		return nil, problem(http.StatusUnprocessableEntity, CodeInvalid, "the message is too long")
	case req.Dispatcher == nil:
		return nil, errors.New("assistant: a turn needs a Dispatcher")
	}
	if err := secretProblem(msg); err != nil {
		return nil, err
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
	var budgets []budget
	if g.MonthTokenLimit != nil {
		budgets = append(budgets, budget{*g.MonthTokenLimit - g.MonthTokens, planLimitText})
	}
	if g.UserToday.Turns >= s.limits.TurnsPerDay {
		pr := problem(http.StatusTooManyRequests, CodeRateLimited, "you have reached today's limit of messages to the assistant")
		pr.RetryAfter = time.Until(now.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour))
		return nil, pr
	}
	shared, err := s.o.Store.Shared(ctx, p)
	if err != nil {
		return nil, err
	}
	if b := s.limits.DailyTokenBudget; b > 0 {
		u, err := s.o.Store.InstallationUsage(ctx, now)
		if err != nil {
			return nil, err
		}
		if u.Tokens() >= b {
			return nil, problem(http.StatusServiceUnavailable, CodeBudget, "the assistant is unavailable until tomorrow: the installation's daily budget is used up")
		}
		budgets = append(budgets, budget{b - u.Tokens(), budgetText})
		if shared && s.limits.TenantShare < 100 {
			if u, err = s.o.Store.TenantUsage(ctx, p, now); err != nil {
				return nil, err
			}
			left := s.limits.share() - u.Tokens()
			if left <= 0 {
				return nil, problem(http.StatusServiceUnavailable, CodeBudget, "the assistant is unavailable to your organisation until tomorrow: it has used its share of the installation's daily budget")
			}
			budgets = append(budgets, budget{left, shareText})
		}
	}
	th, err := s.o.Store.Thread(ctx, p, req.ConversationID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, problem(http.StatusNotFound, CodeNotFound, "no such conversation")
	}
	if err != nil {
		return nil, err
	}
	turns, chars, prevUser := 0, 0, false
	for _, m := range th.Messages {
		// an answer may be stored as two messages, what was chosen and what was typed: one turn
		if m.Role == store.AssistantRoleUser && !prevUser {
			turns++
		}
		prevUser = m.Role == store.AssistantRoleUser
		chars += len(m.Content) // a widget's content is empty: it is not sent to the model
	}
	if turns >= s.limits.MaxTurns || chars/4 > s.limits.MaxHistoryTokens {
		return nil, problem(http.StatusConflict, CodeTooLong, "this conversation is long; start a new one to go on")
	}
	var in input
	switch {
	case req.Answer != nil:
		if err = s.findAnswered(ctx, req, level(st), th); err == nil {
			in, err = s.answerOf(th, *req.Answer)
		}
	case req.Repeat != uuid.Nil:
		in, err = repeatOf(th, req.Repeat)
	default:
		in = input{text: msg, msgs: []store.NewAssistantMessage{{Role: store.AssistantRoleUser, Content: msg,
			Origin: s.originOf(msg, th)}}}
		if in.msgs[0].Origin == store.AssistantOriginTyped {
			in.typed = msg
		}
	}
	if err != nil {
		return nil, err
	}
	if !s.turns.take(p.TenantID, shared) {
		s.minute.Return(key)
		pr := problem(http.StatusTooManyRequests, CodeBusy, "the assistant is answering many people at the moment")
		pr.RetryAfter = busyRetry
		return nil, pr
	}
	lease, err := s.o.Store.AcquireTurn(ctx, p, req.ConversationID, s.limits.TurnTimeout+30*time.Second)
	if err != nil {
		s.turns.give(p.TenantID)
	}
	if errors.Is(err, store.ErrAssistantBusy) {
		return nil, problem(http.StatusConflict, CodeBusy, store.ErrAssistantBusy.Error())
	}
	if err != nil {
		return nil, err
	}
	t := &Turn{s: s, req: req, settings: st, lease: lease, stop: s.running.add(lease), thread: th, in: in, budgets: budgets}
	if req.Answer != nil {
		// checked again under the lease: another answer may have been stored since the conversation was read
		if t.thread, err = s.o.Store.Thread(ctx, p, req.ConversationID); err == nil {
			t.in, err = s.answerOf(t.thread, *req.Answer)
		}
		if err != nil {
			t.Close()
			return nil, err
		}
		th, in = t.thread, t.in
	}
	t.req.Message = in.text
	title := ""
	if th.Conversation.Title == "" {
		title = titleOf(in.text)
	}
	stored, err := s.o.Store.Append(ctx, p, req.ConversationID, s.Keep(), title, in.msgs)
	if err != nil {
		t.Close()
		return nil, err
	}
	t.userSeq = stored[len(stored)-1].Seq
	return t, nil
}

// secretProblem refuses text that seems to hold a secret.
func secretProblem(text string) error {
	if what, ok := LooksSecret(text); ok {
		return problem(http.StatusUnprocessableEntity, CodeSecret,
			"the message seems to contain "+what+"; remove it and send again. Secrets are entered in the portal's own forms, never in the conversation")
	}
	return nil
}

// originOf says where msg came from: the text of a choice the assistant offered earlier in the conversation, which
// the portal sends when the person clicks it (F7); text quoting the card of one of the conversation's proposals,
// which the portal's "Propose it again" sends and whose values the model proposed; the text of an earlier message that
// was not typed (an answer the server wrote, sent again); or typed. The server decides from
// what it stored, not from anything the browser says. Someone who types a choice's exact text, or a card's title,
// is counted as not having typed it, which can only make the assistant ask again.
func (s *Service) originOf(msg string, th store.AssistantThread) string {
	m := sameText(msg)
	for _, h := range th.Messages {
		for _, c := range h.Choices {
			if sameText(c) == m {
				return store.AssistantOriginChoice
			}
		}
		// the same words again ("Ask again" resends the last message): as they were the first time
		if h.Role == store.AssistantRoleUser && (h.Origin == store.AssistantOriginChoice || h.Origin == store.AssistantOriginQuoted) &&
			sameText(h.Content) == m {
			return h.Origin
		}
	}
	for _, a := range th.Actions {
		if title, ok := s.quotable(a); ok && strings.Contains(m, sameText(title)) {
			return store.AssistantOriginQuoted
		}
	}
	return store.AssistantOriginTyped
}

// quotable returns the title of a proposal's card when it holds values the model chose: every title but an
// operation's fixed sentence, and long enough not to turn up in ordinary words by chance.
func (s *Service) quotable(a store.AssistantAction) (string, bool) {
	var c Card
	if json.Unmarshal(a.Card, &c) != nil || utf8.RuneCountInString(strings.TrimSpace(c.Title)) < 8 {
		return "", false
	}
	if e, ok := s.o.Catalogue.Get(a.OperationID); ok && len(e.Placeholders()) == 0 {
		fixed := e.Card
		if fixed == "" {
			fixed = e.Summary
		}
		if sameText(fixed) == sameText(c.Title) {
			return "", false
		}
	}
	return c.Title, true
}

// repeatOf is the person's message for "Propose it again": written by the server from the proposal's card, and
// quoted, since the card's values are the model's.
func repeatOf(th store.AssistantThread, id uuid.UUID) (input, error) {
	for _, a := range th.Actions {
		if a.ID != id {
			continue
		}
		if a.State == store.AssistantProposed {
			return input{}, problem(http.StatusConflict, CodeWaiting, "this suggestion is still waiting for your decision")
		}
		var c Card
		if err := json.Unmarshal(a.Card, &c); err != nil {
			return input{}, err
		}
		lead := "Please propose this again: "
		if a.State == store.AssistantFailed && a.ResultStatus != nil && *a.ResultStatus == http.StatusPreconditionFailed {
			lead = "The record changed. Please propose this again: "
		}
		msg := lead + c.Title
		return input{text: msg, msgs: []store.NewAssistantMessage{{Role: store.AssistantRoleUser, Content: msg,
			Origin: store.AssistantOriginQuoted}}}, nil
	}
	return input{}, problem(http.StatusNotFound, CodeNotFound, "no such suggestion in this conversation")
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

// Close gives the turn's lease and its place back. Run does it itself.
func (t *Turn) Close() {
	if t.closed {
		return
	}
	t.closed = true
	t.s.running.remove(t.lease)
	defer t.s.turns.give(t.req.Principal.TenantID)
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
	page      string   // the page the person is on, a hint
	userTexts []string // what the person typed in this conversation, this turn's message last if typed
	typed     string   // what the person typed in this turn; empty for a clicked choice
	picked    []string // the records the person chose in this conversation's picks, as targetKey names them
	asked     []string // the choices this turn's questions offered
	widgets   []store.NewAssistantMessage
	steps     []store.AssistantStep
	tainted   bool
	toolCalls int
	proposals []proposed
	citations []Citation
	summaries []string
	resolved  map[string]resolution // resolutions made for cards in this turn
	openForms int                   // the conversation's task forms not closed yet
	// formID and task are the task form a proposal comes from (SubmitTask), for its card.
	formID, task string
}

type proposed struct {
	id     uuid.UUID
	op     string
	class  string
	action store.AssistantAction
}

// Run runs the turn to its end: it streams the model's answer and runs the tools the model asks for, within the
// turn's limits, then stores the answer and the usage. It is not cut short when ctx is cancelled (the connection
// dropped): the turn finishes within its timeout and the portal re-reads the conversation (§12.1). StopTurn does cut it
// short: the request to the model ends, and what there is of the answer and its use are stored. emit is called in order
// from this goroutine; what it does with an event (or its failure) does not change the turn.
func (t *Turn) Run(ctx context.Context, emit func(Event)) TurnResult {
	defer t.Close()
	s, p := t.s, t.req.Principal
	ctx, cancelTime := context.WithTimeout(context.WithoutCancel(ctx), s.limits.TurnTimeout)
	defer cancelTime()
	ctx, cancel := context.WithCancelCause(ctx)
	defer t.watch(ctx, cancel)()
	if emit == nil {
		emit = func(Event) {}
	}
	ts := &turnState{s: s, ctx: ctx, p: p, d: t.req.Dispatcher, conv: t.req.ConversationID, userSeq: t.userSeq,
		level: level(t.settings), page: t.req.Page, resolved: map[string]resolution{}}
	ts.emit = func(ev Event) {
		ts.step(ev)
		emit(ev)
	}
	history := historyMessages(t.thread.Messages)
	ts.history(t.thread)
	if t.in.typed != "" {
		ts.typed = t.in.typed
		ts.userTexts = append(ts.userTexts, t.in.typed)
	}
	ts.picked = append(ts.picked, t.in.picked...)
	if t.in.taint { // an option the person chose from the organisation's data: its text reaches the model now
		ts.tainted = true
	}
	messages := append(history, provider.Message{Role: provider.User, Text: t.req.Message})

	res := TurnResult{Stop: StopEnd}
	var text strings.Builder
	model := ""
	lastInput := 0 // what the request before used: the next one holds all of it
	prov := s.o.Models.Provider()
	tools := s.ProviderTools(t.settings)
	note := contextNote(p, ts.level, t.req.Page, t.req.Record)

	retried := false
	for n := 0; prov != nil; n++ {
		if t.stopped(ctx, cancel) {
			res.Stop = cutShort(ctx, &text, emit)
			break
		}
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
		req := provider.Request{System: s.system, Context: note, Tools: tools, Messages: messages, MaxOutputTokens: remaining}
		estimate := requestChars(req) / 4
		if why := t.spent(res, max(estimate, lastInput)); n > 0 && why != "" {
			res.Stop = StopMaxTokens
			text.WriteString(why)
			emit(Event{EventText, map[string]string{"text": why}})
			break
		}
		stream, err := prov.Stream(ctx, req)
		if err != nil {
			if ctx.Err() != nil { // sent, and cut short while the model worked on it
				res.InputTokens += estimate
			}
			if wait, ok := retryAfter(ctx, err); ok && !retried {
				retried = true
				pause(ctx, wait)
				continue
			}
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
			// the provider worked on it and will bill it, but did not say how much
			res.InputTokens += estimate
			res.OutputTokens += (stepText.Len() + callChars(calls)) / 4
			if wait, ok := retryAfter(ctx, serr); ok && !retried && stepText.Len() == 0 {
				retried = true
				pause(ctx, wait)
				continue
			}
			text.WriteString(stepText.String())
			res.Stop = t.failed(ctx, serr, &text, emit)
			break
		}
		in, out := done.Usage.InputTokens, done.Usage.OutputTokens
		if in == 0 && out == 0 { // a provider that reports nothing: four characters a token
			in = estimate
			out = (stepText.Len() + callChars(calls)) / 4
		}
		retried, lastInput = false, in
		res.InputTokens += in
		res.OutputTokens += out
		if done.Model != "" {
			model = done.Model
		}
		if done.Stop == provider.StopRefusal {
			// the partial text is discarded (§11.2): the portal drops what it showed on this error
			text.Reset()
			text.WriteString(declinedText)
			emit(Event{EventError, map[string]any{"code": StopDeclined, "detail": declinedText, "retry": false}})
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
			if t.stopped(ctx, cancel) {
				break
			}
			results = append(results, ts.run(c))
		}
		messages = append(messages, provider.Message{Role: provider.User, ToolResults: results})
		if ctx.Err() != nil {
			res.Stop = cutShort(ctx, &text, emit)
			break
		}
	}
	if prov == nil {
		res.Stop = StopError
		text.WriteString(unavailableTxt)
		emit(Event{EventError, map[string]any{"code": CodeUnavailable, "detail": unavailableTxt, "retry": false}})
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
	answer := len(msgs)
	msgs = append(msgs, store.NewAssistantMessage{Role: store.AssistantRoleAssistant, Content: res.Text, Citations: cites,
		Model: model, InputTokens: res.InputTokens, OutputTokens: res.OutputTokens, Tainted: ts.tainted, Choices: ts.asked,
		Steps: ts.finalSteps()})
	// the widgets drawn during the turn follow the answer they belong to
	msgs = append(msgs, ts.widgets...)
	// what the person is offered next, only after an answer that asked, proposed and handed off nothing
	var next *NextWidget
	if res.Stop == StopEnd && len(ts.proposals) == 0 && len(ts.widgets) == 0 {
		if items := s.nextAfterAnswer(p, ts.level, ts.page, ts.citations); len(items) > 0 {
			w := newNext(items)
			next = &w
			msgs = append(msgs, w.message())
		}
	}
	if stored, err := s.o.Store.Append(sctx, p, t.req.ConversationID, s.Keep(), "", msgs); err != nil {
		s.log.Warn("assistant: storing a turn's answer failed", "conversation", t.req.ConversationID, "err", err)
	} else {
		res.MessageID = stored[answer].ID
	}
	if err := s.o.Store.AddUsage(sctx, p, s.now(), store.AssistantUsage{Turns: 1, ToolCalls: ts.toolCalls,
		InputTokens: int64(res.InputTokens), OutputTokens: int64(res.OutputTokens)}); err != nil {
		s.log.Warn("assistant: recording usage failed", "err", err)
	}
	if len(ts.citations) > 0 {
		emit(Event{EventCitations, ts.citations})
	}
	if next != nil {
		emit(Event{EventNext, next})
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
		return cutShort(ctx, text, emit)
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
	emit(Event{EventError, map[string]any{"code": CodeUnavailable, "detail": unavailableTxt, "provider_code": code,
		"retry": true}})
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
		// widgets are what the portal drew; the model's record of them is the tool summary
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
