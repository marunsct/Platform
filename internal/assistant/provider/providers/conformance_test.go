// SPDX-License-Identifier: Apache-2.0

package providers_test

// The conformance test of docs/review/2026-11-29-assistant.md §14 (A2): both adapters, against recorded exchanges,
// must give the same events for the same answer: text, one tool call, parallel tool calls, a refusal, an error in
// the middle of a stream, a timeout and a refused key.
//
// testdata/<provider>/<case>.sse is the body a model server streams for one request, in that provider's documented
// wire format (Anthropic's Messages API events, OpenAI's Chat Completions chunks). They were written from the
// providers' API references, not captured, because tests never call a real provider. When a provider changes its
// format, record a real exchange with a throwaway key and nothing about any user, and replace the file.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/anthropic"
	"github.com/marunsct/Platform/internal/assistant/provider/openai"
	"github.com/marunsct/Platform/internal/assistant/provider/providers"
)

const key = "sk-conformance-0123456789abcdefABCDEF0123456789"

// server serves one recorded exchange, or stalls, or refuses the key, and records each request.
type server struct {
	t       *testing.T
	kind    provider.Kind
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
	fixture string // file name in testdata/<kind>/, or "stall" or "401"
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	s.bodies = append(s.bodies, body)
	s.headers = append(s.headers, r.Header.Clone())
	fixture := s.fixture
	s.mu.Unlock()
	want := "/v1/chat/completions"
	if s.kind == provider.Anthropic {
		want = "/v1/messages"
	}
	if r.URL.Path != want || r.Method != http.MethodPost {
		s.t.Errorf("%s %s, want POST %s", r.Method, r.URL.Path, want)
	}
	switch fixture {
	case "stall":
		<-r.Context().Done()
		return
	case "429":
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	case "401":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		if s.kind == provider.Anthropic {
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key ` + key + `"}}`))
		} else {
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ` + key + `.","type":"invalid_request_error"}}`))
		}
		return
	}
	dir := "anthropic"
	if s.kind != provider.Anthropic {
		dir = "openai"
	}
	raw, err := os.ReadFile("testdata/" + dir + "/" + fixture + ".sse")
	if err != nil {
		s.t.Fatal(err)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, part := range strings.SplitAfter(string(raw), "\n\n") {
		_, _ = w.Write([]byte(part))
		w.(http.Flusher).Flush()
	}
}

type adapter struct {
	name string
	kind provider.Kind
	new  func(srv *httptest.Server, s *server, fallback *bool) provider.Provider
}

var adapters = []adapter{
	{"anthropic", provider.Anthropic, func(srv *httptest.Server, s *server, fallback *bool) provider.Provider {
		cfg := provider.Config{Kind: provider.Anthropic, BaseURL: srv.URL, APIKey: provider.NewSecret(key), RefusalFallback: fallback}
		return anthropic.New(cfg, srv.Client())
	}},
	{"openai-compatible", provider.Local, func(srv *httptest.Server, s *server, _ *bool) provider.Provider {
		cfg := provider.Config{Kind: provider.Local, BaseURL: srv.URL + "/v1", Model: "llama3.1:8b", APIKey: provider.NewSecret(key)}
		return openai.New(cfg, srv.Client())
	}},
}

func start(t *testing.T, a adapter, fixture string) (*server, *httptest.Server) {
	s := &server{t: t, kind: a.kind, fixture: fixture}
	var srv *httptest.Server
	if a.kind == provider.Anthropic {
		srv = httptest.NewTLSServer(s) // the Anthropic kind is https only
	} else {
		srv = httptest.NewServer(s)
	}
	t.Cleanup(srv.Close)
	return s, srv
}

var request = provider.Request{
	System:  "You are Matura's assistant. Answer from the documentation.",
	Context: "The user is on /t/acme/members.",
	Tools: []provider.Tool{{Name: "search_docs", Description: "Search the product documentation.",
		Schema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)}},
	Messages: []provider.Message{{Role: provider.User, Text: "How do I invite someone?"}},
}

type outcome struct {
	text  string
	calls []provider.ToolCall
	done  *provider.Event
	err   error
}

func run(t *testing.T, p provider.Provider, req provider.Request, timeout time.Duration) outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var o outcome
	s, err := p.Stream(ctx, req)
	if err != nil {
		o.err = err
		return o
	}
	defer s.Close()
	for s.Next() {
		ev := s.Event()
		switch ev.Kind {
		case provider.EventText:
			if o.done != nil {
				t.Error("text after the end")
			}
			o.text += ev.Text
		case provider.EventToolCall:
			o.calls = append(o.calls, *ev.ToolCall)
		case provider.EventDone:
			e := ev
			o.done = &e
		}
	}
	o.err = s.Err()
	return o
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

type call struct{ id, name, input string }

func TestConformance(t *testing.T) {
	cases := []struct {
		fixture   string
		text      string
		calls     []call
		stop      provider.StopReason
		retryable bool // the stream ends with a retryable error
	}{
		{fixture: "text", text: "Open **Invitations** and click **Invite people**.", stop: provider.StopEnd},
		{fixture: "tool_call", text: "Let me check the guide.", stop: provider.StopToolUse,
			calls: []call{{"toolu_01Search", "search_docs", `{"query":"invite people"}`}}},
		{fixture: "parallel_tool_calls", stop: provider.StopToolUse,
			calls: []call{{"toolu_01Members", "list_members", `{}`}, {"toolu_01Apps", "list_apps", `{"enabled":true}`}}},
		{fixture: "refusal", text: "I can", stop: provider.StopRefusal},
		{fixture: "mid_stream_error", text: "Open ", retryable: true},
	}
	for _, a := range adapters {
		for _, tc := range cases {
			t.Run(a.name+"/"+tc.fixture, func(t *testing.T) {
				_, srv := start(t, a, tc.fixture)
				o := run(t, a.new(srv, nil, nil), request, 10*time.Second)
				if o.text != tc.text {
					t.Errorf("text %q, want %q", o.text, tc.text)
				}
				if len(o.calls) != len(tc.calls) {
					t.Fatalf("calls %+v, want %+v", o.calls, tc.calls)
				}
				for i, c := range tc.calls {
					got := o.calls[i]
					if got.ID != c.id || got.Name != c.name || !sameJSON(got.Input, json.RawMessage(c.input)) {
						t.Errorf("call %d = %s %s %s, want %+v", i, got.ID, got.Name, got.Input, c)
					}
				}
				if tc.retryable {
					var pe *provider.Error
					if !errors.As(o.err, &pe) || !pe.Retryable() || o.done != nil {
						t.Fatalf("err %v done %v, want a retryable error and no end", o.err, o.done)
					}
					return
				}
				if o.err != nil || o.done == nil {
					t.Fatalf("err %v, done %v", o.err, o.done)
				}
				if o.done.Stop != tc.stop {
					t.Errorf("stop %s, want %s", o.done.Stop, tc.stop)
				}
				m := o.done.Message
				if m == nil || m.Role != provider.Assistant || m.Text != tc.text || len(m.ToolCalls) != len(tc.calls) {
					t.Errorf("message %+v", m)
				}
				if tc.fixture == "text" {
					// all the input, whatever part of it a cache held: Anthropic reports the parts, OpenAI the total
					u := o.done.Usage
					if u.InputTokens != 2105 || u.OutputTokens != 14 || u.CacheReadTokens != 2048 || o.done.Model == "" {
						t.Errorf("usage %+v model %q", u, o.done.Model)
					}
				}
			})
		}
		t.Run(a.name+"/timeout", func(t *testing.T) {
			_, srv := start(t, a, "stall")
			o := run(t, a.new(srv, nil, nil), request, 300*time.Millisecond)
			var pe *provider.Error
			if !errors.As(o.err, &pe) || pe.Code != provider.CodeTimeout {
				t.Errorf("err %v, want a timeout", o.err)
			}
		})
		t.Run(a.name+"/rate_limited", func(t *testing.T) {
			_, srv := start(t, a, "429")
			o := run(t, a.new(srv, nil, nil), request, 10*time.Second)
			var pe *provider.Error
			if !errors.As(o.err, &pe) || pe.Code != provider.CodeRateLimited || pe.RetryAfter != 7*time.Second {
				t.Errorf("err %+v, want rate_limited for 7 seconds", pe)
			}
		})
		t.Run(a.name+"/refused_key", func(t *testing.T) {
			_, srv := start(t, a, "401")
			o := run(t, a.new(srv, nil, nil), request, 10*time.Second)
			var pe *provider.Error
			if !errors.As(o.err, &pe) || pe.Code != provider.CodeAuth || pe.Status != 401 || pe.Retryable() {
				t.Fatalf("err %v, want auth 401", o.err)
			}
			if strings.Contains(o.err.Error(), key) || strings.Contains(pe.Message, "0123456789abcdef") {
				t.Errorf("the key is in the error: %v", o.err)
			}
		})
	}
}

// TestAnthropicRequest checks what the Anthropic adapter sends: streaming, no sampling parameters and no thinking
// budget, strict tools, the cache marker on the fixed prefix only, effort, and the key in its header only.
func TestAnthropicRequest(t *testing.T) {
	a := adapters[0]
	s, srv := start(t, a, "text")
	if o := run(t, a.new(srv, s, nil), request, 10*time.Second); o.err != nil {
		t.Fatal(o.err)
	}
	b, h := s.bodies[0], s.headers[0]
	if b["stream"] != true || b["model"] != provider.DefaultAnthropicModel {
		t.Errorf("stream %v model %v", b["stream"], b["model"])
	}
	for _, k := range []string{"temperature", "top_p", "top_k", "thinking", "tool_choice", "fallbacks"} {
		if _, ok := b[k]; ok {
			t.Errorf("sent %s", k)
		}
	}
	if oc, _ := b["output_config"].(map[string]any); oc["effort"] != provider.DefaultAnthropicEffort {
		t.Errorf("output_config %v", b["output_config"])
	}
	tools, _ := b["tools"].([]any)
	t0, _ := tools[0].(map[string]any)
	schema, _ := t0["input_schema"].(map[string]any)
	if t0["strict"] != true || schema["additionalProperties"] != false || t0["name"] != "search_docs" {
		t.Errorf("tool %v", t0)
	}
	system, _ := b["system"].([]any)
	if len(system) != 2 {
		t.Fatalf("system %v", system)
	}
	s0, _ := system[0].(map[string]any)
	s1, _ := system[1].(map[string]any)
	if s0["cache_control"] == nil || s1["cache_control"] != nil || s1["text"] != request.Context {
		t.Errorf("system %v", system)
	}
	// the key goes in one authentication header (the SDK chooses which) and nowhere else
	auth := 0
	for name, vals := range h {
		for _, v := range vals {
			if strings.Contains(v, key) {
				if name != "X-Api-Key" && !(name == "Authorization" && v == "Bearer "+key) {
					t.Errorf("the key is in header %s", name)
				}
				auth++
			}
		}
	}
	if auth != 1 || strings.Contains(h.Get("Anthropic-Beta"), "fallback") {
		t.Errorf("headers %v", h)
	}
	raw, _ := json.Marshal(b)
	if strings.Count(string(raw), key) != 0 {
		t.Error("the key is in the body")
	}

	// the refusal fallback, when on
	on := true
	s, srv = start(t, a, "text")
	if o := run(t, a.new(srv, s, &on), request, 10*time.Second); o.err != nil {
		t.Fatal(o.err)
	}
	if !strings.Contains(s.headers[0].Get("Anthropic-Beta"), string(anthropic.FallbackBeta)) || s.bodies[0]["fallbacks"] == nil {
		t.Errorf("fallback: headers %v body fallbacks %v", s.headers[0], s.bodies[0]["fallbacks"])
	}
}

// TestAnthropicReplay checks that within a turn the model's message goes back unchanged, its thinking block with
// its signature included, and that the tool results go in one user message.
func TestAnthropicReplay(t *testing.T) {
	a := adapters[0]
	s, srv := start(t, a, "tool_call")
	p := a.new(srv, s, nil)
	o := run(t, p, request, 10*time.Second)
	if o.err != nil || o.done == nil {
		t.Fatal(o.err)
	}
	s.mu.Lock()
	s.fixture = "text"
	s.mu.Unlock()
	next := request
	next.Messages = append(append([]provider.Message{}, request.Messages...), *o.done.Message,
		provider.Message{Role: provider.User, ToolResults: []provider.ToolResult{{CallID: "toolu_01Search", Content: `{"hits":[]}`}}})
	if o2 := run(t, p, next, 10*time.Second); o2.err != nil {
		t.Fatal(o2.err)
	}
	msgs, _ := s.bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages %v", msgs)
	}
	asst, _ := msgs[1].(map[string]any)
	content, _ := asst["content"].([]any)
	first, _ := content[0].(map[string]any)
	if asst["role"] != "assistant" || first["type"] != "thinking" || first["signature"] != "EqQBCkYIARgCKkBthinkingsignature" || len(content) != 3 {
		t.Errorf("assistant message not replayed as it was: %v", asst)
	}
	user, _ := msgs[2].(map[string]any)
	results, _ := user["content"].([]any)
	r0, _ := results[0].(map[string]any)
	if user["role"] != "user" || len(results) != 1 || r0["type"] != "tool_result" || r0["tool_use_id"] != "toolu_01Search" {
		t.Errorf("tool results: %v", user)
	}
}

// TestOpenAIRequest checks the Chat Completions request and the replay of a tool round.
func TestOpenAIRequest(t *testing.T) {
	a := adapters[1]
	s, srv := start(t, a, "tool_call")
	p := a.new(srv, s, nil)
	o := run(t, p, request, 10*time.Second)
	if o.err != nil || o.done == nil {
		t.Fatal(o.err)
	}
	b := s.bodies[0]
	so, _ := b["stream_options"].(map[string]any)
	if b["stream"] != true || so["include_usage"] != true || b["max_tokens"] == nil || b["max_completion_tokens"] != nil {
		t.Errorf("body %v", b)
	}
	for _, k := range []string{"temperature", "top_p", "reasoning_effort"} {
		if _, ok := b[k]; ok {
			t.Errorf("sent %s", k)
		}
	}
	msgs, _ := b["messages"].([]any)
	m0, _ := msgs[0].(map[string]any)
	m1, _ := msgs[1].(map[string]any)
	if m0["role"] != "system" || m0["content"] != request.System || m1["content"] != request.Context {
		t.Errorf("messages %v", msgs)
	}
	if s.headers[0].Get("Authorization") != "Bearer "+key {
		t.Error("no bearer key")
	}
	s.mu.Lock()
	s.fixture = "text"
	s.mu.Unlock()
	next := request
	next.Messages = append(append([]provider.Message{}, request.Messages...), *o.done.Message,
		provider.Message{Role: provider.User, ToolResults: []provider.ToolResult{{CallID: "toolu_01Search", Content: `{"hits":[]}`}}})
	if o2 := run(t, p, next, 10*time.Second); o2.err != nil {
		t.Fatal(o2.err)
	}
	msgs, _ = s.bodies[1]["messages"].([]any)
	asst, _ := msgs[3].(map[string]any)
	tool, _ := msgs[4].(map[string]any)
	calls, _ := asst["tool_calls"].([]any)
	if asst["role"] != "assistant" || len(calls) != 1 || tool["role"] != "tool" || tool["tool_call_id"] != "toolu_01Search" {
		t.Errorf("replay: %v", msgs)
	}

	// OpenAI itself: max_completion_tokens, and effort only when set
	srv2 := httptest.NewServer(s)
	t.Cleanup(srv2.Close)
	s.mu.Lock()
	s.fixture, s.bodies = "text", nil
	s.mu.Unlock()
	cfg := provider.Config{Kind: provider.OpenAI, BaseURL: srv2.URL + "/v1", Model: "gpt-5", APIKey: provider.NewSecret(key), Effort: "low"}
	if o := run(t, openai.New(cfg, srv2.Client()), request, 10*time.Second); o.err != nil {
		t.Fatal(o.err)
	}
	if s.bodies[0]["max_completion_tokens"] == nil || s.bodies[0]["max_tokens"] != nil || s.bodies[0]["reasoning_effort"] != "low" {
		t.Errorf("openai body %v", s.bodies[0])
	}
}

// TestToolArgumentsThatAreNotJSON checks that a call whose arguments are not JSON reaches the orchestrator as the model
// wrote it, and goes back as an empty object, because servers parse the arguments they are sent.
func TestToolArgumentsThatAreNotJSON(t *testing.T) {
	a := adapters[1]
	s, srv := start(t, a, "malformed_arguments")
	p := a.new(srv, s, nil)
	o := run(t, p, request, 10*time.Second)
	if o.err != nil || o.done == nil || o.done.Stop != provider.StopToolUse || len(o.calls) != 1 ||
		string(o.calls[0].Input) != `{"query": invite people` {
		t.Fatalf("err %v, calls %+v, done %+v", o.err, o.calls, o.done)
	}
	s.mu.Lock()
	s.fixture = "text"
	s.mu.Unlock()
	next := request
	next.Messages = append(append([]provider.Message{}, request.Messages...), *o.done.Message,
		provider.Message{Role: provider.User, ToolResults: []provider.ToolResult{{CallID: "call_1", Content: "the input is not JSON", IsError: true}}})
	if o := run(t, p, next, 10*time.Second); o.err != nil {
		t.Fatal(o.err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs, _ := s.bodies[1]["messages"].([]any)
	asst, _ := msgs[3].(map[string]any)
	calls, _ := asst["tool_calls"].([]any)
	if len(calls) != 1 || calls[0].(map[string]any)["function"].(map[string]any)["arguments"] != "{}" {
		t.Errorf("replayed as %v", asst)
	}
}

// TestNoEnvironment checks that the Anthropic adapter uses the operator's configuration only: not the SDK's
// environment variables, which could point it at another address or another key.
func TestNoEnvironment(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the adapter followed ANTHROPIC_BASE_URL")
	}))
	defer other.Close()
	t.Setenv("ANTHROPIC_BASE_URL", other.URL)
	t.Setenv("ANTHROPIC_API_KEY", "sk-from-the-environment-0000000000")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "token-from-the-environment")
	a := adapters[0]
	s, srv := start(t, a, "text")
	if o := run(t, a.new(srv, s, nil), request, 10*time.Second); o.err != nil {
		t.Fatal(o.err)
	}
	for _, vals := range s.headers[0] {
		for _, v := range vals {
			if strings.Contains(v, "environment") {
				t.Errorf("a credential from the environment was sent: %s", v)
			}
		}
	}
}

// TestNew checks the factory: it builds without connecting, and refuses what the address rules refuse.
func TestNew(t *testing.T) {
	for _, c := range []provider.Config{
		{Kind: provider.Anthropic, APIKey: provider.NewSecret(key)},
		{Kind: provider.OpenAI, Model: "gpt-5", APIKey: provider.NewSecret(key)},
		{Kind: provider.Local, BaseURL: "http://ollama:11434/v1", Model: "llama3.1"},
		{Kind: provider.Fake},
	} {
		if p, err := providers.New(c); err != nil || p == nil {
			t.Errorf("%s: %v", c.Kind, err)
		}
	}
	if _, err := providers.New(provider.Config{Kind: provider.Local, BaseURL: "http://169.254.169.254/v1", Model: "m"}); err == nil {
		t.Error("built a provider for a metadata address")
	}
}
