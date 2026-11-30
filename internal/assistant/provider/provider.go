// SPDX-License-Identifier: Apache-2.0

// Package provider is how the in-product assistant talks to a model (docs/review/2026-11-29-assistant.md §11):
// one interface, a provider-neutral request and stream of events, the configuration an operator sets on the model
// configuration page (§11.4), the rules for the address a model is reached at, a dedicated HTTP client that keeps
// to those rules, a breaker, a runtime switch that changes provider without a restart, and the connection test.
//
// The adapters live in subpackages (openai for OpenAI and OpenAI-compatible servers such as Ollama, anthropic for
// the Messages API through the official SDK, fake for tests), and package providers builds one from a Config.
//
// Nothing here logs a prompt, a model's output or a key. A Config's key is a Secret, which prints as [redacted] in
// every format and in slog.
package provider

import (
	"context"
	"encoding/json"
)

// Provider sends one model request and streams the answer.
type Provider interface {
	// Stream sends req and returns the stream of the model's answer. An error here is an *Error; errors met while
	// reading the stream come from Stream.Err.
	Stream(ctx context.Context, req Request) (Stream, error)
}

// Stream is one model answer as it arrives. Next blocks until the next event; after it returns false, Err says why
// (nil after EventDone). Close releases the connection; it may be called at any time, more than once.
type Stream interface {
	Next() bool
	Event() Event
	Err() error
	Close() error
}

// Request is one model request in a provider-neutral form.
type Request struct {
	// System is the fixed part of the instructions: the rules, the product map. It is the same for everyone and is
	// sent first, with the tools, so that providers that cache prefixes cache it (no tenant data, §7).
	System string
	// Context is the part of the instructions that varies per request (the page the user is on); it is sent after
	// the cached prefix.
	Context string
	// Tools the model may call. Their order must not change between requests, or the cached prefix breaks.
	Tools []Tool
	// Messages so far: the conversation's history as text, then this turn's messages with tool calls and results.
	Messages []Message
	// MaxOutputTokens caps the answer; 0 is the configuration's default.
	MaxOutputTokens int
}

// Tool is one tool the model may call. Schema is a JSON Schema object for the arguments; adapters send it as is.
// Schemas should set additionalProperties: false and list required fields, because strict tool use needs that.
type Tool struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// Role is who wrote a message.
type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Message is one message of the conversation.
type Message struct {
	Role Role
	// Text is what the user typed, or what the model said.
	Text string
	// ToolCalls are the model's calls in an assistant message.
	ToolCalls []ToolCall
	// ToolResults answer the tool calls of the assistant message before; all results of one model message go in
	// one user message.
	ToolResults []ToolResult
	// Native is the provider's own form of an assistant message, set by the adapter on EventDone. Within one turn
	// the orchestrator passes the message back unchanged and the adapter that made it sends Native, so that
	// provider-specific blocks (Anthropic's thinking blocks) are replayed exactly. Other adapters ignore it. It is
	// never stored: history across turns is plain text and tool summaries.
	Native any
}

// ToolCall is the model's request to run a tool.
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"` // a JSON object; the orchestrator validates it against the tool's schema before use
}

// ToolResult is the answer to one tool call.
type ToolResult struct {
	CallID  string
	Content string // JSON or text, as the orchestrator built it
	IsError bool
}

// EventKind is what an Event carries.
type EventKind int

const (
	// EventText is a piece of the model's text.
	EventText EventKind = iota + 1
	// EventToolCall is one complete tool call. Adapters send tool calls once the model's message is complete, so
	// that a call is never acted on from a partial message.
	EventToolCall
	// EventDone ends the stream: the stop reason, usage and the whole message.
	EventDone
)

// StopReason is why the model stopped.
type StopReason string

const (
	StopEnd       StopReason = "end"        // the model finished
	StopToolUse   StopReason = "tool_use"   // the model waits for tool results
	StopMaxTokens StopReason = "max_tokens" // the answer was cut at MaxOutputTokens
	// StopRefusal: the model or the provider's safety system declined (Anthropic's refusal, OpenAI's
	// content_filter). The orchestrator tells the user the model declined; partial text is discarded.
	StopRefusal StopReason = "refusal"
	StopOther   StopReason = "other"
)

// Usage is what the provider reports a request used. Providers that report nothing leave it zero; the orchestrator
// then estimates four characters a token.
type Usage struct {
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
}

// Event is one event of a Stream.
type Event struct {
	Kind     EventKind
	Text     string     // EventText
	ToolCall *ToolCall  // EventToolCall
	Stop     StopReason // EventDone
	Usage    Usage      // EventDone
	// Message is the whole assistant message (EventDone), with Native set, to append to this turn's messages.
	Message *Message
	// Model is the model that answered, as the provider names it (EventDone), which a fallback may change.
	Model string
}
