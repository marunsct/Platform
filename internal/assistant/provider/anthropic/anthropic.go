// SPDX-License-Identifier: Apache-2.0

// Package anthropic talks to Anthropic's Messages API through the official Go SDK (owner decision A4; the SDK is
// Apache-2.0, which docs/adr/0002 allows). It follows the current API: it always streams; it sends no sampling
// parameters and no thinking budget (current models think adaptively, and effort sets how deep); tool choice is
// auto, with strict tool schemas (the first maxStrictTools of a request); all tool results of one model message go back in one user message; within a turn
// the model's content blocks, thinking blocks included, are passed back unchanged; a refusal is a normal outcome;
// the cache marker sits on the fixed prefix (tools and instructions), with everything that varies after it; and the
// server-side refusal fallback is on with Anthropic's own endpoint.
//
// The client is built without the SDK's environment defaults: it never reads ANTHROPIC_API_KEY, ANTHROPIC_BASE_URL,
// profiles on disk or workload identity, only the operator's configuration, and it sends no OpenTelemetry spans.
// The SDK does not retry: the orchestrator decides that from provider.Error.Retryable.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

// FallbackBeta is the beta that turns on the server-side refusal fallback.
const FallbackBeta = anthropic.AnthropicBetaServerSideFallback2026_07_01

// Client is one configured Anthropic endpoint.
type Client struct {
	cfg    provider.Config
	client anthropic.Client
}

// New returns a client for cfg, sending through hc (provider.HTTPClient in production).
func New(cfg provider.Config, hc *http.Client) *Client {
	cfg = cfg.WithDefaults()
	return &Client{cfg: cfg, client: anthropic.NewClient(
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(cfg.APIKey.Reveal()),
		option.WithBaseURL(cfg.Endpoint()+"/"),
		option.WithHTTPClient(hc),
		option.WithMaxRetries(0),
		option.WithoutOpenTelemetry(),
	)}
}

// maxStrictTools is how many strict tools one request may have for Claude 5.5 and earlier (later models take more).
// Tools that are not strict do not count; the orchestrator checks every tool's input itself either way.
const maxStrictTools = 20

// tool turns a provider tool into an SDK tool. The schema's properties and required list go in their fields,
// and every other keyword (additionalProperties first of all) in the extra fields.
func tool(t provider.Tool, strict bool) (anthropic.BetaToolUnionParam, error) {
	var schema map[string]any
	if len(t.Schema) > 0 {
		if err := json.Unmarshal(t.Schema, &schema); err != nil {
			return anthropic.BetaToolUnionParam{}, err
		}
		normalise(schema)
	}
	in := anthropic.BetaToolInputSchemaParam{Properties: schema["properties"], ExtraFields: map[string]any{}}
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				in.Required = append(in.Required, s)
			}
		}
	}
	for k, v := range schema {
		if k != "properties" && k != "required" && k != "type" {
			in.ExtraFields[k] = v
		}
	}
	if in.Properties == nil {
		in.Properties = map[string]any{}
	}
	p := anthropic.BetaToolParam{Name: t.Name, InputSchema: in}
	if strict {
		p.Strict = anthropic.Bool(true)
	}
	if t.Description != "" {
		p.Description = anthropic.String(t.Description)
	}
	return anthropic.BetaToolUnionParam{OfTool: &p}, nil
}

// params builds the request: tools, then the fixed instructions with the cache marker, then what varies.
func (c *Client) params(req provider.Request) (anthropic.BetaMessageNewParams, error) {
	max := req.MaxOutputTokens
	if max <= 0 {
		max = c.cfg.MaxOutputTokens
	}
	p := anthropic.BetaMessageNewParams{Model: anthropic.Model(c.cfg.Model), MaxTokens: int64(max)}
	for i, t := range req.Tools {
		u, err := tool(t, i < maxStrictTools)
		if err != nil {
			return p, err
		}
		p.Tools = append(p.Tools, u)
	}
	if req.System != "" {
		p.System = append(p.System, anthropic.BetaTextBlockParam{Text: req.System,
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam()})
	}
	if req.Context != "" {
		p.System = append(p.System, anthropic.BetaTextBlockParam{Text: req.Context})
	}
	if e := c.cfg.SentEffort(); e != "" {
		p.OutputConfig = anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(e)}
	}
	if c.cfg.Fallback() {
		p.Betas = append(p.Betas, FallbackBeta)
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}
	for _, m := range req.Messages {
		switch m.Role {
		case provider.Assistant:
			if native, ok := m.Native.(anthropic.BetaMessageParam); ok {
				p.Messages = append(p.Messages, native)
				continue
			}
			var blocks []anthropic.BetaContentBlockParamUnion
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, anthropic.NewBetaToolUseBlock(tc.ID, json.RawMessage(tc.Input), tc.Name))
			}
			p.Messages = append(p.Messages,
				anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
		default:
			// all results of one model message in one user message, results first
			var blocks []anthropic.BetaContentBlockParamUnion
			for _, r := range m.ToolResults {
				blocks = append(blocks, anthropic.NewBetaToolResultBlock(r.CallID, r.Content, r.IsError))
			}
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
			}
			p.Messages = append(p.Messages, anthropic.NewBetaUserMessage(blocks...))
		}
	}
	return p, nil
}

func (c *Client) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	p, err := c.params(req)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeConfig, Message: "a tool's schema is not JSON"}
	}
	s := c.client.Beta.Messages.NewStreaming(ctx, p)
	st := &stream{c: c, s: s}
	// the SDK sends the request on the first Next; read until the first event so that a refused request is an
	// error of Stream, as the interface says, and not of the stream
	if !st.fill() {
		if err := st.Err(); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return st, nil
}

type stream struct {
	c     *Client
	s     *ssestream.Stream[anthropic.BetaRawMessageStreamEventUnion]
	acc   anthropic.BetaMessage
	queue []provider.Event
	cur   provider.Event
	err   error
	ended bool
}

// fill reads events until something is queued or the stream ends.
func (st *stream) fill() bool {
	for len(st.queue) == 0 {
		if st.ended || st.err != nil {
			return false
		}
		if !st.s.Next() {
			if err := st.s.Err(); err != nil {
				st.err = st.c.mapError(err)
			} else {
				st.finish()
			}
			continue
		}
		ev := st.s.Current()
		if err := st.acc.Accumulate(ev); err != nil {
			st.err = &provider.Error{Code: provider.CodeProtocol, Message: "the stream's events did not fit together"}
			continue
		}
		if d, ok := ev.AsAny().(anthropic.BetaRawContentBlockDeltaEvent); ok {
			if t, ok := d.Delta.AsAny().(anthropic.BetaTextDelta); ok && t.Text != "" {
				st.queue = append(st.queue, provider.Event{Kind: provider.EventText, Text: t.Text})
			}
		}
		if _, ok := ev.AsAny().(anthropic.BetaRawMessageStopEvent); ok {
			st.finish()
		}
	}
	return true
}

// finish queues the tool calls of the complete message and the final event.
func (st *stream) finish() {
	if st.ended {
		return
	}
	st.ended = true
	if st.acc.ID == "" && len(st.acc.Content) == 0 {
		st.err = &provider.Error{Code: provider.CodeUnreachable, Message: "the stream ended before the answer did"}
		return
	}
	if st.acc.StopReason == "" {
		st.err = &provider.Error{Code: provider.CodeUnreachable, Message: "the stream ended before the answer did"}
		return
	}
	content := afterFallback(st.acc.Content)
	msg := &provider.Message{Role: provider.Assistant}
	for _, b := range content {
		switch v := b.AsAny().(type) {
		case anthropic.BetaTextBlock:
			msg.Text += v.Text
		case anthropic.BetaToolUseBlock:
			call := provider.ToolCall{ID: v.ID, Name: v.Name, Input: json.RawMessage(v.JSON.Input.Raw())}
			if len(call.Input) == 0 {
				call.Input = json.RawMessage(`{}`)
			}
			msg.ToolCalls = append(msg.ToolCalls, call)
			c := call
			st.queue = append(st.queue, provider.Event{Kind: provider.EventToolCall, ToolCall: &c})
		}
	}
	msg.Native = nativeParam(st.acc)
	stop := provider.StopOther
	switch st.acc.StopReason {
	case anthropic.BetaStopReasonEndTurn, anthropic.BetaStopReasonStopSequence:
		stop = provider.StopEnd
	case anthropic.BetaStopReasonToolUse:
		stop = provider.StopToolUse
	case anthropic.BetaStopReasonMaxTokens, anthropic.BetaStopReasonModelContextWindowExceeded:
		stop = provider.StopMaxTokens
	case anthropic.BetaStopReasonRefusal:
		stop = provider.StopRefusal
	}
	u := st.acc.Usage
	// Anthropic counts the input read from and written to the cache apart; InputTokens is all of it, as with OpenAI
	st.queue = append(st.queue, provider.Event{Kind: provider.EventDone, Stop: stop, Message: msg,
		Model: string(st.acc.Model), Usage: provider.Usage{
			InputTokens: int(u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens), OutputTokens: int(u.OutputTokens),
			CacheReadTokens: int(u.CacheReadInputTokens), CacheWriteTokens: int(u.CacheCreationInputTokens)}})
}

// afterFallback returns the content that counts after a mid-output server-side fallback: the declined attempt's
// tool calls before the last fallback block are not the answer. Text before it was already streamed and is kept.
func afterFallback(content []anthropic.BetaContentBlockUnion) []anthropic.BetaContentBlockUnion {
	last := -1
	for i, b := range content {
		if b.Type == "fallback" {
			last = i
		}
	}
	if last < 0 {
		return content
	}
	var out []anthropic.BetaContentBlockUnion
	for i, b := range content {
		if i < last && b.Type != "text" {
			continue
		}
		out = append(out, b)
	}
	return out
}

// nativeParam is the message to pass back within the turn: every block unchanged, except that before the last
// fallback block thinking, redacted thinking and tool use blocks are left out, as the API asks, and the fallback
// block stays where it was.
func nativeParam(m anthropic.BetaMessage) anthropic.BetaMessageParam {
	p := m.ToParam()
	last := -1
	for i, b := range m.Content {
		if b.Type == "fallback" {
			last = i
		}
	}
	if last < 0 || p.OfAssistant == nil {
		return p
	}
	var kept []anthropic.BetaContentBlockParamUnion
	for i, b := range m.Content {
		if i < last && (b.Type == "thinking" || b.Type == "redacted_thinking" || b.Type == "tool_use") {
			continue
		}
		kept = append(kept, p.OfAssistant.Content[i])
	}
	p.OfAssistant.Content = kept
	return p
}

// mapError turns the SDK's errors into provider errors with nothing but the status, a code and the API's own
// message.
func (c *Client) mapError(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		if status == 0 || status == http.StatusOK {
			// an error event in the middle of a stream that started well
			code := provider.CodeServer
			switch apiErr.Type() {
			case "overloaded_error":
				code = provider.CodeOverloaded
			case "rate_limit_error":
				code = provider.CodeRateLimited
			case "invalid_request_error":
				code = provider.CodeBadRequest
			}
			return &provider.Error{Code: code, Message: provider.Clean(apiErr.Message, c.cfg.APIKey)}
		}
		e := provider.StatusError(status, apiErr.Message, c.cfg.APIKey)
		if apiErr.Response != nil {
			e.RetryAfter = provider.RetryAfter(apiErr.Response.Header)
		}
		return e
	}
	return provider.Transport(err, c.cfg.APIKey)
}

func (st *stream) Next() bool {
	if !st.fill() {
		return false
	}
	st.cur, st.queue = st.queue[0], st.queue[1:]
	return true
}

func (st *stream) Event() provider.Event { return st.cur }
func (st *stream) Err() error            { return st.err }
func (st *stream) Close() error          { st.ended = true; return st.s.Close() }
