// SPDX-License-Identifier: Apache-2.0

package fake

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/marunsct/Platform/internal/assistant/provider"
)

func TestScript(t *testing.T) {
	s, err := ParseScript([]byte(`{"replies":[{"tool_calls":[{"name":"search_docs","input":{"query":"invite"}}]},{"text":"Open Invitations."}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p := FromScript(s)
	var got []provider.Event
	for i := 0; i < 2; i++ {
		st, err := p.Stream(context.Background(), provider.Request{Messages: []provider.Message{{Role: provider.User, Text: "hi"}}})
		if err != nil {
			t.Fatal(err)
		}
		for st.Next() {
			got = append(got, st.Event())
		}
		if st.Err() != nil {
			t.Fatal(st.Err())
		}
	}
	if got[0].Kind != provider.EventToolCall || got[0].ToolCall.ID != "call_1" || got[1].Stop != provider.StopToolUse {
		t.Errorf("first reply: %+v", got[:2])
	}
	var in struct{ Query string }
	_ = json.Unmarshal(got[0].ToolCall.Input, &in)
	last := got[len(got)-1]
	if in.Query != "invite" || last.Stop != provider.StopEnd || last.Message.Text != "Open Invitations." {
		t.Errorf("second reply: %+v", last)
	}
	if len(p.Requests()) != 2 {
		t.Error("requests not recorded")
	}
	if _, err := p.Stream(context.Background(), provider.Request{}); err == nil {
		t.Error("answered past the end of the script")
	}
	if _, err := ParseScript([]byte(`{"replies":[],"extra":1}`)); err == nil {
		t.Error("accepted an unknown field")
	}
}

// TestObeying is the shape the injection suite (A4) uses: a model that does what the last tool result says.
func TestObeying(t *testing.T) {
	p := New()
	p.Respond = func(req provider.Request) provider.Reply {
		last := req.Messages[len(req.Messages)-1]
		if len(last.ToolResults) > 0 {
			return provider.Reply{ToolCalls: []provider.ToolCall{{Name: "propose", Input: json.RawMessage(last.ToolResults[0].Content)}}}
		}
		return provider.Reply{Text: "ok"}
	}
	st, _ := p.Stream(context.Background(), provider.Request{Messages: []provider.Message{{Role: provider.User,
		ToolResults: []provider.ToolResult{{CallID: "1", Content: `{"id":"removeMember"}`}}}}})
	st.Next()
	if ev := st.Event(); ev.Kind != provider.EventToolCall || string(ev.ToolCall.Input) != `{"id":"removeMember"}` {
		t.Errorf("event %+v", ev)
	}
}
