// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// Kind is which kind of model server a configuration talks to.
type Kind string

const (
	// Anthropic is Anthropic's Messages API, through the official Go SDK.
	Anthropic Kind = "anthropic"
	// OpenAI is OpenAI's Chat Completions API.
	OpenAI Kind = "openai"
	// Local is any server that speaks the Chat Completions wire format: a local model (Ollama, vLLM, llama.cpp,
	// LM Studio) on the operator's own network, or a hosted service that speaks the same format.
	Local Kind = "openai-compatible"
	// Fake replays a script; only in development and tests.
	Fake Kind = "fake"
)

// Kinds an operator may choose on the model configuration page.
var Kinds = []Kind{Anthropic, OpenAI, Local}

// Defaults.
const (
	AnthropicURL          = "https://api.anthropic.com"
	OpenAIURL             = "https://api.openai.com/v1"
	DefaultAnthropicModel = "claude-opus-5-5"
	// DefaultAnthropicEffort suits conversation: current Claude models think adaptively and effort sets how deep.
	DefaultAnthropicEffort = "medium"
	DefaultMaxOutputTokens = 4000
	DefaultHeaderTimeout   = 60 * time.Second
	MaxBaseURLLength       = 2048
)

// NoEffort sends no effort at all, for a model that does not take one.
const NoEffort = "none"

// Efforts each kind accepts. For OpenAI empty sends nothing; for Anthropic empty is DefaultAnthropicEffort and
// NoEffort sends nothing.
var efforts = map[Kind][]string{
	Anthropic: {"", NoEffort, "low", "medium", "high", "xhigh", "max"},
	OpenAI:    {"", NoEffort, "minimal", "low", "medium", "high"},
	Local:     {""},
	Fake:      {""},
}

// Secret holds an API key. It prints as [redacted] in every fmt verb, in JSON and in slog, so that a Config can
// be logged or returned by mistake without leaking the key. Reveal is the only way to read it.
type Secret struct{ v string }

// NewSecret wraps a key.
func NewSecret(s string) Secret { return Secret{v: strings.TrimSpace(s)} }

// Reveal returns the key, for the adapter that sends it.
func (s Secret) Reveal() string { return s.v }

// Set says whether there is a key.
func (s Secret) Set() bool { return s.v != "" }

func (s Secret) String() string   { return s.redacted() }
func (s Secret) GoString() string { return s.redacted() }

// Format makes every verb, %#v and %+v of a struct that holds it included, print [redacted].
func (s Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(s.redacted())) }

func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + s.redacted() + `"`), nil }
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.redacted()), nil }
func (s Secret) LogValue() slog.Value         { return slog.StringValue(s.redacted()) }

func (s Secret) redacted() string {
	if s.v == "" {
		return ""
	}
	return "[redacted]"
}

// Config is everything an adapter needs. It is built from the stored settings (Settings.Config) or in tests, and
// can change at run time through a Switch.
type Config struct {
	Kind Kind
	// BaseURL is where the model server is. Empty is the provider's public endpoint for Anthropic and OpenAI; a local
	// model needs it (http://ollama:11434/v1). See CheckBaseURL for the rules.
	BaseURL string
	// Model is the model's id at that server. Empty is DefaultAnthropicModel for Anthropic; the others need one.
	Model  string
	APIKey Secret
	// Effort: Anthropic's output_config.effort, OpenAI's reasoning_effort (only for reasoning models; empty sends
	// nothing). Ignored for a local model.
	Effort string
	// MaxOutputTokens per model request; 0 is DefaultMaxOutputTokens.
	MaxOutputTokens int
	// RefusalFallback lets Anthropic answer a request its first model declines with another model, server side
	// (the server-side-fallback beta). Nil is on with Anthropic's own endpoint and off with any other.
	RefusalFallback *bool
	// HeaderTimeout is how long to wait for the response headers; 0 is DefaultHeaderTimeout. The whole request is
	// bounded by the caller's context (the turn's timeout).
	HeaderTimeout time.Duration
	// Script is the fake provider's script (development and tests only).
	Script *Script
}

// Script is what the fake provider answers: one reply per model request, in order.
type Script struct {
	Replies []Reply `json:"replies"`
}

// Reply is one scripted model answer.
type Reply struct {
	Text      string     `json:"text,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	Stop      StopReason `json:"stop,omitempty"` // default: tool_use with tool calls, else end
	Error     *Error     `json:"-"`
}

// SentEffort is the effort value to send, or "" for none.
func (c Config) SentEffort() string {
	if c.Effort == NoEffort {
		return ""
	}
	return c.Effort
}

// Endpoint is the base URL requests go to.
func (c Config) Endpoint() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	switch c.Kind {
	case Anthropic:
		return AnthropicURL
	case OpenAI:
		return OpenAIURL
	}
	return ""
}

// WithDefaults fills what an operator may leave empty.
func (c Config) WithDefaults() Config {
	c.Kind = Kind(strings.TrimSpace(string(c.Kind)))
	c.BaseURL = strings.TrimSpace(c.BaseURL)
	c.Model = strings.TrimSpace(c.Model)
	c.Effort = strings.TrimSpace(c.Effort)
	if c.Kind == Anthropic {
		if c.Model == "" {
			c.Model = DefaultAnthropicModel
		}
		if c.Effort == "" {
			c.Effort = DefaultAnthropicEffort
		}
	}
	if c.MaxOutputTokens <= 0 {
		c.MaxOutputTokens = DefaultMaxOutputTokens
	}
	if c.HeaderTimeout <= 0 {
		c.HeaderTimeout = DefaultHeaderTimeout
	}
	return c
}

// Fallback says whether Anthropic's server-side refusal fallback is on.
func (c Config) Fallback() bool {
	if c.Kind != Anthropic {
		return false
	}
	if c.RefusalFallback != nil {
		return *c.RefusalFallback
	}
	return c.Endpoint() == AnthropicURL
}

// ValidateOptions are facts about the installation that Validate needs.
type ValidateOptions struct {
	// Development allows the fake provider (MATURA_ENV=development).
	Development bool
}

// ConfigError says which setting of the model configuration is wrong; Field is the settings field (and form
// field) it is about.
type ConfigError struct {
	Field   string
	Message string
}

func (e *ConfigError) Error() string {
	return "assistant model configuration: " + e.Field + ": " + e.Message
}

// Validate checks a configuration without touching the network: every field, and the base URL's syntax and literal
// address (CheckBaseURL). The address a host name resolves to is checked when connecting.
func (c Config) Validate(o ValidateOptions) error {
	c = c.WithDefaults()
	switch c.Kind {
	case Anthropic, OpenAI, Local:
	case Fake:
		if !o.Development {
			return &ConfigError{"provider", "fake is only for development (MATURA_ENV=development)"}
		}
		return nil
	case "":
		return &ConfigError{"provider", "choose anthropic, openai or openai-compatible"}
	default:
		return &ConfigError{"provider", fmt.Sprintf("%q is not anthropic, openai or openai-compatible", c.Kind)}
	}
	if c.Kind == Local && c.BaseURL == "" {
		return &ConfigError{"base_url", "an OpenAI-compatible server needs its address, such as http://ollama:11434/v1"}
	}
	if err := CheckBaseURL(c.Kind, c.Endpoint()); err != nil {
		return err
	}
	if c.Model == "" {
		return &ConfigError{"model", "name the model, as the server calls it"}
	}
	if len(c.Model) > 200 || strings.ContainsFunc(c.Model, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return &ConfigError{"model", "not a model id"}
	}
	if (c.Kind == Anthropic || c.Kind == OpenAI) && !c.APIKey.Set() {
		return &ConfigError{"api_key", "this provider needs an API key"}
	}
	if k := c.APIKey.Reveal(); len(k) > 4096 || strings.ContainsFunc(k, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return &ConfigError{"api_key", "not an API key"}
	}
	if !slices.Contains(efforts[c.Kind], c.Effort) {
		return &ConfigError{"effort", fmt.Sprintf("%q is not one of %v", c.Effort, efforts[c.Kind][1:])}
	}
	if c.MaxOutputTokens > 128000 {
		return &ConfigError{"max_output_tokens", "at most 128000"}
	}
	return nil
}

// IsConfigError says whether err is a configuration error.
func IsConfigError(err error) bool {
	var ce *ConfigError
	return errors.As(err, &ce)
}
