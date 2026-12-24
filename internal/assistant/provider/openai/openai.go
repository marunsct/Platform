// SPDX-License-Identifier: Apache-2.0

// Package openai talks to OpenAI's Chat Completions API and to every server that speaks its wire format: local
// models (Ollama, vLLM, llama.cpp, LM Studio) and hosted ones. It uses plain HTTP, because it serves many
// different servers (owner decision A4), and always streams.
package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

// Client is one configured server.
type Client struct {
	cfg  provider.Config
	http *http.Client
	url  string
}

// New returns a client for cfg, sending through hc (provider.HTTPClient in production).
func New(cfg provider.Config, hc *http.Client) *Client {
	cfg = cfg.WithDefaults()
	return &Client{cfg: cfg, http: hc, url: cfg.Endpoint() + "/chat/completions"}
}

type wireMessage struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content"`
	ToolCalls  []wireCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type wireCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type wireRequest struct {
	Model         string        `json:"model"`
	Messages      []wireMessage `json:"messages"`
	Tools         []wireTool    `json:"tools,omitempty"`
	ToolChoice    string        `json:"tool_choice,omitempty"`
	Stream        bool          `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
	MaxTokens           int    `json:"max_tokens,omitempty"`
	MaxCompletionTokens int    `json:"max_completion_tokens,omitempty"`
	ReasoningEffort     string `json:"reasoning_effort,omitempty"`
}

func str(s string) *string { return &s }

// body builds the wire request. The fixed instructions and the tools come first and never change between requests,
// so that servers that cache prefixes can.
func (c *Client) body(req provider.Request) ([]byte, error) {
	w := wireRequest{Model: c.cfg.Model, Stream: true}
	w.StreamOptions = &struct {
		IncludeUsage bool `json:"include_usage"`
	}{true}
	max := req.MaxOutputTokens
	if max <= 0 {
		max = c.cfg.MaxOutputTokens
	}
	if c.cfg.Kind == provider.OpenAI {
		w.MaxCompletionTokens = max // OpenAI's reasoning models refuse max_tokens
		w.ReasoningEffort = c.cfg.SentEffort()
	} else {
		w.MaxTokens = max
	}
	if req.System != "" {
		w.Messages = append(w.Messages, wireMessage{Role: "system", Content: str(req.System)})
	}
	if req.Context != "" {
		w.Messages = append(w.Messages, wireMessage{Role: "system", Content: str(req.Context)})
	}
	for _, t := range req.Tools {
		var wt wireTool
		wt.Type = "function"
		wt.Function.Name, wt.Function.Description, wt.Function.Parameters = t.Name, t.Description, t.Schema
		if len(wt.Function.Parameters) == 0 {
			wt.Function.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		w.Tools = append(w.Tools, wt)
	}
	if len(w.Tools) > 0 {
		w.ToolChoice = "auto"
	}
	for _, m := range req.Messages {
		switch m.Role {
		case provider.Assistant:
			wm := wireMessage{Role: "assistant"}
			if m.Text != "" || len(m.ToolCalls) == 0 {
				wm.Content = str(m.Text)
			}
			for _, tc := range m.ToolCalls {
				var call wireCall
				call.ID, call.Type = tc.ID, "function"
				call.Function.Name, call.Function.Arguments = tc.Name, string(tc.Input)
				if !json.Valid(tc.Input) {
					call.Function.Arguments = "{}" // servers parse it; the model reads in the result that it was not JSON
				}
				wm.ToolCalls = append(wm.ToolCalls, call)
			}
			w.Messages = append(w.Messages, wm)
		default:
			// the wire format wants one tool message per result, right after the assistant message
			for _, r := range m.ToolResults {
				content := r.Content
				if r.IsError {
					content = "Error: " + content
				}
				w.Messages = append(w.Messages, wireMessage{Role: "tool", ToolCallID: r.CallID, Content: str(content)})
			}
			if m.Text != "" {
				w.Messages = append(w.Messages, wireMessage{Role: "user", Content: str(m.Text)})
			}
		}
	}
	return json.Marshal(w)
}

func (c *Client) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	body, err := c.body(req)
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeConfig, Message: "the request could not be built"}
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, &provider.Error{Code: provider.CodeConfig, Message: "the base URL is not usable"}
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "text/event-stream")
	if c.cfg.APIKey.Set() {
		hr.Header.Set("Authorization", "Bearer "+c.cfg.APIKey.Reveal())
	}
	resp, err := c.http.Do(hr)
	if err != nil {
		return nil, provider.Transport(err, c.cfg.APIKey)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		e := provider.StatusError(resp.StatusCode, errorMessage(raw), c.cfg.APIKey)
		e.RetryAfter = provider.RetryAfter(resp.Header)
		return nil, e
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "text/event-stream") && !strings.HasPrefix(ct, "application/x-ndjson") && ct != "" {
		resp.Body.Close()
		return nil, &provider.Error{Code: provider.CodeProtocol, Status: resp.StatusCode,
			Message: "the server did not answer with an event stream"}
	}
	return &stream{c: c, body: resp.Body, sc: newScanner(resp.Body), calls: map[int]*provider.ToolCall{}}, nil
}

// errorMessage reads the error message of an OpenAI-shaped error body: {"error": {"message": "…"}} or, as Ollama
// sends, {"error": "…"}. Anything else gives no message: a body is never shown.
func errorMessage(raw []byte) string {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || len(e.Error) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(e.Error, &s) == nil {
		return s
	}
	var o struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(e.Error, &o)
	return o.Message
}

func newScanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	return sc
}

type chunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content   *string    `json:"content"`
			Refusal   *string    `json:"refusal"`
			ToolCalls []wireCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type stream struct {
	c      *Client
	body   io.ReadCloser
	sc     *bufio.Scanner
	queue  []provider.Event
	cur    provider.Event
	err    error
	ended  bool
	text   strings.Builder
	calls  map[int]*provider.ToolCall
	finish string
	refuse bool
	usage  provider.Usage
	model  string
}

func (s *stream) Next() bool {
	for len(s.queue) == 0 {
		if s.ended || s.err != nil {
			return false
		}
		s.read()
	}
	s.cur, s.queue = s.queue[0], s.queue[1:]
	return true
}

// read reads one SSE line and queues what it brings.
func (s *stream) read() {
	if !s.sc.Scan() {
		err := s.sc.Err()
		switch {
		case err != nil:
			s.err = provider.Transport(err, s.c.cfg.APIKey)
		case s.finish != "":
			s.end() // some servers close without [DONE]
		default:
			s.err = &provider.Error{Code: provider.CodeUnreachable, Message: "the stream ended before the answer did"}
		}
		return
	}
	line := strings.TrimRight(s.sc.Text(), "\r")
	data, ok := strings.CutPrefix(line, "data:")
	if !ok {
		return // blank lines, comments, event: and id: lines
	}
	data = strings.TrimSpace(data)
	if data == "[DONE]" {
		s.end()
		return
	}
	var ch chunk
	if err := json.Unmarshal([]byte(data), &ch); err != nil {
		s.err = &provider.Error{Code: provider.CodeProtocol, Message: "the stream held a chunk that is not JSON"}
		return
	}
	if len(ch.Error) > 0 {
		msg := errorMessage([]byte(`{"error":` + string(ch.Error) + `}`))
		s.err = &provider.Error{Code: provider.CodeServer, Message: provider.Clean(msg, s.c.cfg.APIKey)}
		return
	}
	if ch.Model != "" {
		s.model = ch.Model
	}
	if u := ch.Usage; u != nil {
		s.usage.InputTokens, s.usage.OutputTokens = u.PromptTokens, u.CompletionTokens
		if u.PromptTokensDetails != nil {
			s.usage.CacheReadTokens = u.PromptTokensDetails.CachedTokens
		}
	}
	for _, c := range ch.Choices {
		if c.Index != 0 {
			continue
		}
		if c.Delta.Content != nil && *c.Delta.Content != "" {
			s.text.WriteString(*c.Delta.Content)
			s.queue = append(s.queue, provider.Event{Kind: provider.EventText, Text: *c.Delta.Content})
		}
		if c.Delta.Refusal != nil && *c.Delta.Refusal != "" {
			s.refuse = true
		}
		for i, tc := range c.Delta.ToolCalls {
			idx := i
			if tc.Index != nil {
				idx = *tc.Index
			}
			call := s.calls[idx]
			if call == nil {
				call = &provider.ToolCall{}
				s.calls[idx] = call
			}
			if tc.ID != "" {
				call.ID = tc.ID
			}
			if tc.Function.Name != "" {
				call.Name = tc.Function.Name
			}
			call.Input = append(call.Input, tc.Function.Arguments...)
		}
		if c.FinishReason != nil && *c.FinishReason != "" {
			s.finish = *c.FinishReason
		}
	}
}

// end queues the tool calls, now complete, and the final event. Arguments that are not JSON are passed on as the model
// wrote them: the orchestrator tells the model, which may correct itself.
func (s *stream) end() {
	s.ended = true
	msg := &provider.Message{Role: provider.Assistant, Text: s.text.String()}
	idx := make([]int, 0, len(s.calls))
	for i := range s.calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		call := *s.calls[i]
		if call.ID == "" {
			call.ID = fmt.Sprintf("call_%d", i)
		}
		if len(bytes.TrimSpace(call.Input)) == 0 {
			call.Input = json.RawMessage(`{}`)
		}
		msg.ToolCalls = append(msg.ToolCalls, call)
		s.queue = append(s.queue, provider.Event{Kind: provider.EventToolCall, ToolCall: &call})
	}
	stop := provider.StopOther
	switch s.finish {
	case "stop", "":
		stop = provider.StopEnd
	case "tool_calls", "function_call":
		stop = provider.StopToolUse
	case "length":
		stop = provider.StopMaxTokens
	case "content_filter":
		stop = provider.StopRefusal
	}
	if len(msg.ToolCalls) > 0 && stop == provider.StopEnd {
		stop = provider.StopToolUse // Ollama says stop with tool calls
	}
	if s.refuse {
		stop = provider.StopRefusal
	}
	s.queue = append(s.queue, provider.Event{Kind: provider.EventDone, Stop: stop, Usage: s.usage, Message: msg,
		Model: s.model})
}

func (s *stream) Event() provider.Event { return s.cur }

func (s *stream) Err() error {
	if s.err == nil {
		return nil
	}
	var pe *provider.Error
	if errors.As(s.err, &pe) {
		return pe
	}
	return s.err
}

func (s *stream) Close() error {
	s.ended = true
	return s.body.Close()
}
