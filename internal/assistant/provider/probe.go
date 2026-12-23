// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// ProbeTool is the tool the connection test asks the model to call.
const ProbeTool = "matura_probe"

// TestResult is what the connection test reports: whether the server answered, whether the model can call tools,
// and a code when something failed. It never holds the model's text or a response body.
type TestResult struct {
	Reachable   bool          `json:"reachable"`    // the server answered at all, even with an error
	OK          bool          `json:"ok"`           // the model answered
	ToolCalling bool          `json:"tool_calling"` // the model called the probe tool as asked
	Code        Code          `json:"code,omitempty"`
	Status      int           `json:"status,omitempty"`
	Message     string        `json:"message,omitempty"` // the provider's own error message, cleaned
	Model       string        `json:"model,omitempty"`
	Latency     time.Duration `json:"latency_ns"`
	// Advice is one sentence for the operator.
	Advice string `json:"advice,omitempty"`
}

// Test sends one small request with one tool and checks that the model calls it (§11.2's "Test connection"). A model
// that answers without calling the tool can still be used with level answers. tools are the tools of the configured
// level, sent before the test's own as in a real request, so that a server that refuses one of them fails the test.
func Test(ctx context.Context, p Provider, timeout time.Duration, tools ...Tool) TestResult {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	req := Request{
		System: "This is a connection test from Matura. Call the tool " + ProbeTool + " with ok set to true, and write nothing else.",
		Tools: append(slices.Clone(tools), Tool{Name: ProbeTool, Description: "Reports that the connection test reached the model.",
			Schema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`)}),
		Messages:        []Message{{Role: User, Text: "Run the connection test."}},
		MaxOutputTokens: 1024,
	}
	var res TestResult
	fail := func(err error) TestResult {
		res.Latency = time.Since(start)
		var pe *Error
		if !errors.As(err, &pe) {
			pe = Transport(err, Secret{})
		}
		res.Code, res.Status, res.Message = pe.Code, pe.Status, pe.Message
		res.Reachable = pe.Status != 0
		res.Advice = advice(pe.Code)
		return res
	}
	s, err := p.Stream(ctx, req)
	if err != nil {
		return fail(err)
	}
	defer s.Close()
	for s.Next() {
		ev := s.Event()
		switch ev.Kind {
		case EventToolCall:
			if ev.ToolCall.Name == ProbeTool {
				var in struct{ OK bool }
				res.ToolCalling = json.Unmarshal(ev.ToolCall.Input, &in) == nil && in.OK
			}
		case EventDone:
			res.Model = ev.Model
			res.OK = ev.Stop != StopRefusal
			if ev.Stop == StopRefusal {
				res.Code = CodeBadRequest
				res.Message = "the model declined the test request"
			}
		}
	}
	if err := s.Err(); err != nil {
		return fail(err)
	}
	res.Reachable = true
	res.Latency = time.Since(start)
	switch {
	case !res.OK:
	case !res.ToolCalling:
		res.Advice = "The model answered but did not call the test tool: it cannot read or propose anything. Use level answers, or choose a model that supports tool calling."
	default:
		res.Advice = "The model answered and called the test tool."
	}
	return res
}

func advice(c Code) string {
	switch c {
	case CodeAuth:
		return "The server refused the API key. Enter the key again."
	case CodePermission:
		return "The key may not use this model. Check the key's permissions or choose another model."
	case CodeNotFound:
		return "The server does not know this model or address. Check the model id and the base URL (an OpenAI-compatible server's ends in /v1)."
	case CodeRateLimited, CodeOverloaded:
		return "The server is busy or the key's limit is reached. Try again later."
	case CodeTimeout:
		return "The server did not answer in time. Check that it runs and that maturad can reach it."
	case CodeUnreachable:
		return "maturad cannot connect to the server. Check the address, DNS and network rules."
	case CodeTLS:
		return "The server's certificate was not accepted."
	case CodeRefusedAddr:
		return "This address is refused for model servers. See the rules for the base URL."
	case CodeProtocol:
		return "The server did not answer like a model server; redirects are not followed. Check the base URL."
	case CodeConfig:
		return "The configuration is incomplete."
	}
	return "The model server failed. Try again, or check its logs."
}
