// SPDX-License-Identifier: Apache-2.0

// Package fake is a scripted model for tests and development (MATURA_ENV=development only): it replays one reply
// per request, in order, and records the requests it got. It makes no connection.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

// Provider replays a script.
type Provider struct {
	mu       sync.Mutex
	replies  []provider.Reply
	next     int
	requests []provider.Request
	// Respond, when set, answers instead of the script, for tests whose answer depends on the request (a model that
	// obeys text planted in a tool result, section 13).
	Respond func(provider.Request) provider.Reply
}

// New returns a provider that answers with replies, in order.
func New(replies ...provider.Reply) *Provider { return &Provider{replies: replies} }

// FromScript returns a provider for a Config's script.
func FromScript(s *provider.Script) *Provider {
	if s == nil {
		return New()
	}
	return New(s.Replies...)
}

// ParseScript reads a script: {"replies": [{"text": "…"}, {"tool_calls": [{"id": "1", "name": "search_docs",
// "input": {"query": "…"}}]}]}.
func ParseScript(raw []byte) (*provider.Script, error) {
	var s provider.Script
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("fake provider script: %w", err)
	}
	return &s, nil
}

// Requests returns the requests received so far.
func (p *Provider) Requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

func (p *Provider) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, provider.Transport(err, provider.Secret{})
	}
	p.mu.Lock()
	p.requests = append(p.requests, req)
	var r provider.Reply
	switch {
	case p.Respond != nil:
		r = p.Respond(req)
	case p.next < len(p.replies):
		r = p.replies[p.next]
		p.next++
	default:
		p.mu.Unlock()
		return nil, &provider.Error{Code: provider.CodeServer, Message: "the fake provider's script has no more replies"}
	}
	p.mu.Unlock()
	if r.Error != nil {
		return nil, r.Error
	}
	return newStream(ctx, r), nil
}

type stream struct {
	ctx    context.Context
	events []provider.Event
	i      int
	cur    provider.Event
	err    error
}

func newStream(ctx context.Context, r provider.Reply) *stream {
	var evs []provider.Event
	msg := &provider.Message{Role: provider.Assistant, Text: r.Text, ToolCalls: r.ToolCalls}
	// text arrives in pieces, as from a real model
	for _, w := range splitKeep(r.Text) {
		evs = append(evs, provider.Event{Kind: provider.EventText, Text: w})
	}
	for i := range r.ToolCalls {
		tc := r.ToolCalls[i]
		if tc.ID == "" {
			tc.ID = fmt.Sprintf("call_%d", i+1)
			msg.ToolCalls[i].ID = tc.ID
		}
		if len(tc.Input) == 0 {
			tc.Input = json.RawMessage(`{}`)
			msg.ToolCalls[i].Input = tc.Input
		}
		evs = append(evs, provider.Event{Kind: provider.EventToolCall, ToolCall: &tc})
	}
	stop := r.Stop
	if stop == "" {
		stop = provider.StopEnd
		if len(r.ToolCalls) > 0 {
			stop = provider.StopToolUse
		}
	}
	msg.Native = "fake"
	evs = append(evs, provider.Event{Kind: provider.EventDone, Stop: stop, Message: msg, Model: "fake",
		Usage: provider.Usage{InputTokens: 1, OutputTokens: len(r.Text)/4 + 1}})
	return &stream{ctx: ctx, events: evs}
}

func splitKeep(s string) []string {
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s[min(1, len(s)):], ' ')
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+1:]
	}
	return out
}

func (s *stream) Next() bool {
	if s.err != nil || s.i >= len(s.events) {
		return false
	}
	if err := s.ctx.Err(); err != nil {
		s.err = provider.Transport(err, provider.Secret{})
		return false
	}
	s.cur = s.events[s.i]
	s.i++
	return true
}

func (s *stream) Event() provider.Event { return s.cur }
func (s *stream) Err() error            { return s.err }
func (s *stream) Close() error          { s.i = len(s.events); return nil }
