// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/anthropic"
)

// The limits of one request to Claude 5.5 and earlier, the smaller ones
// (https://platform.claude.com/docs/en/build-with-claude/structured-outputs/earlier-models).
const (
	maxStrictTools = 20
	maxUnions      = 16
)

// strictProblems walks a schema and lists what strict tool use does not accept, and counts the union types
// (https://platform.claude.com/docs/en/build-with-claude/structured-outputs/schema-rules).
func strictProblems(at string, s map[string]any, unions *int) []string {
	var out []string
	bad := func(format string, a ...any) { out = append(out, at+": "+fmt.Sprintf(format, a...)) }
	types, isList := s["type"].([]any)
	if isList || s["anyOf"] != nil {
		*unions++
	}
	if s["enum"] != nil && isList {
		bad("enum beside a list of types")
	}
	if s["anyOf"] != nil && (s["type"] != nil || s["properties"] != nil) {
		bad("anyOf beside type or properties")
	}
	if s["type"] == "object" || slices.Contains(types, any("object")) {
		props, _ := s["properties"].(map[string]any)
		req, _ := s["required"].([]any)
		if s["additionalProperties"] != false {
			bad("additionalProperties is not false")
		}
		if len(req) != len(props) {
			bad("%d of %d properties required", len(req), len(props))
		}
	}
	for k, v := range s {
		switch k {
		case "type", "description", "required", "additionalProperties":
		case "enum":
			for _, x := range v.([]any) {
				switch x.(type) {
				case map[string]any, []any:
					bad("an enum value that is not simple")
				}
			}
		case "minItems":
			if v != 0.0 && v != 1.0 {
				bad("minItems %v", v)
			}
		case "properties":
			for name, p := range v.(map[string]any) {
				out = append(out, strictProblems(at+"."+name, p.(map[string]any), unions)...)
			}
		case "items":
			out = append(out, strictProblems(at+"[]", v.(map[string]any), unions)...)
		case "anyOf":
			for i, p := range v.([]any) {
				out = append(out, strictProblems(fmt.Sprintf("%s|%d", at, i), p.(map[string]any), unions)...)
			}
		default:
			bad("keyword %s", k)
		}
	}
	return out
}

// TestToolSchemasAreStrict: every tool, as the Anthropic adapter sends it, uses only what strict tool use accepts,
// at every level and in the connection test, within the limits of one request.
func TestToolSchemasAreStrict(t *testing.T) {
	e := newTaskEnv(t, "owner")
	var body struct {
		Tools []struct {
			Name        string         `json:"name"`
			Strict      bool           `json:"strict"`
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body.Tools = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	p := anthropic.New(provider.Config{Kind: provider.Anthropic, BaseURL: srv.URL, APIKey: provider.NewSecret("sk-test")}, srv.Client())
	for _, level := range []string{"answers", "read", "all"} {
		t.Run(level, func(t *testing.T) {
			tools := e.s.ProviderTools(provider.Settings{Level: level})
			provider.Test(context.Background(), p, 0, tools...)
			if len(body.Tools) != len(tools)+1 { // and the test's own
				t.Fatalf("%d tools sent, want %d", len(body.Tools), len(tools)+1)
			}
			strict, unions := 0, 0
			for _, tl := range body.Tools {
				n := 0
				for _, p := range strictProblems(tl.Name, tl.InputSchema, &n) {
					t.Error(p)
				}
				if tl.Strict {
					strict++
					unions += n
				}
			}
			if strict > maxStrictTools || unions > maxUnions {
				t.Errorf("%d strict tools (at most %d), %d union types (at most %d)", strict, maxStrictTools, unions, maxUnions)
			}
		})
	}
}
