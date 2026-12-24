// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/openai"
	"github.com/marunsct/Platform/internal/store"
)

// begin starts a turn and runs it in the background: the first piece of text it shows comes on the first channel, its
// result on the second.
func (e *env) begin(msg string) (<-chan string, <-chan TurnResult) {
	e.t.Helper()
	t, err := e.s.StartTurn(context.Background(), TurnRequest{Principal: e.p, ConversationID: e.conv, Message: msg, Dispatcher: e.api})
	if err != nil {
		e.t.Fatalf("start turn: %v", err)
	}
	wrote, out := make(chan string, 1), make(chan TurnResult, 1)
	go func() {
		out <- t.Run(context.Background(), func(ev Event) {
			if ev.Type == EventText {
				select {
				case wrote <- ev.Data.(map[string]string)["text"]:
				default:
				}
			}
		})
	}()
	return wrote, out
}

func within[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not happen", what)
	}
	panic("unreachable")
}

// TestStopEndsTheRequestToTheModel: Stop closes the connection to the model's server while it writes. What it wrote is
// kept, its use is counted, the lease is given back before Stop answers, and the next message is taken. The same when
// the request to stop arrives at another replica.
func TestStopEndsTheRequestToTheModel(t *testing.T) {
	for _, elsewhere := range []bool{false, true} {
		t.Run(fmt.Sprintf("on another replica %v", elsewhere), func(t *testing.T) {
			closed := make(chan bool, 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"Half an answer"}}]}`+"\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					closed <- true
				case <-time.After(20 * time.Second):
				}
			}))
			defer srv.Close()
			client := openai.New(provider.Config{Kind: provider.Local, BaseURL: srv.URL, Model: "m"}, srv.Client())
			e := newEnv(t, "owner", nil, withModel(client))
			at := e.s
			if elsewhere {
				e.s.stopPoll = 20 * time.Millisecond
				at = newEnv(t, "owner", nil, func(o *Options) { o.Store = e.store }).s
			}
			wrote, ended := e.begin("Tell me everything")
			within(t, wrote, "the model's answer")
			ok, err := at.StopTurn(context.Background(), e.p, e.conv)
			if err != nil || !ok {
				t.Fatalf("stop: %v %v", ok, err)
			}
			// the answer has ended by now
			if e.store.lease(e.p) != uuid.Nil {
				t.Error("the lease is still held")
			}
			within(t, closed, "the end of the request to the model")
			res := within(t, ended, "the end of the turn")
			if res.Stop != StopStopped || res.Text != "Half an answer"+stoppedText {
				t.Fatalf("result: %+v", res)
			}
			msgs := e.store.messages(e.conv)
			if last := msgs[len(msgs)-1]; last.Role != store.AssistantRoleAssistant || last.Content != res.Text {
				t.Errorf("stored: %+v", last)
			}
			g, _ := e.store.Gate(context.Background(), e.p, time.Now())
			if u := g.UserToday; u.Turns != 1 || u.InputTokens < 1000 || u.OutputTokens == 0 || u.InputTokens != int64(res.InputTokens) {
				t.Errorf("usage: %+v", u)
			}
			wrote, next := e.begin("And now?") // not refused as busy
			within(t, wrote, "the next answer")
			if ok, err := e.s.StopTurn(context.Background(), e.p, e.conv); !ok || err != nil {
				t.Fatalf("the second stop: %v %v", ok, err)
			}
			within(t, next, "the end of the next turn")
		})
	}
}

func (f *fakeStore) lease(p Principal) uuid.UUID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leases[leaseKey(p)]
}

// marking is a stream that has the turn stopped, as another replica does it, before the model's step ends.
type marking struct {
	events
	mark func()
}

func (s *marking) Next() bool {
	ok := s.events.Next()
	if ok && s.Event().Kind == provider.EventDone {
		s.mark()
	}
	return ok
}

// TestStopBeforeATool: a turn asked to stop while the model finished its step runs no tool of that step and makes no
// other request, although the replica was not told yet.
func TestStopBeforeATool(t *testing.T) {
	var e *env
	requests := 0
	call := toolCall("create_workspace", map[string]any{"name": "Research", "reason": "r"})
	e = newEnv(t, "owner", nil, withModel(modelFunc(func(context.Context, provider.Request) (provider.Stream, error) {
		requests++
		return &marking{events{evs: []provider.Event{{Kind: provider.EventToolCall, ToolCall: &call},
			{Kind: provider.EventDone, Stop: provider.StopToolUse, Usage: provider.Usage{InputTokens: 70, OutputTokens: 7}}}}, func() {
			if _, err := e.store.StopTurn(context.Background(), e.p, e.conv); err != nil {
				t.Error(err)
			}
		}}, nil
	})))
	e.s.stopPoll = time.Hour
	res, evs := e.turn("create the workspace Research")
	if res.Stop != StopStopped || requests != 1 || res.ToolCalls != 0 || len(e.store.actionList()) != 0 {
		t.Fatalf("result %+v, %d requests, proposals %+v", res, requests, e.store.actionList())
	}
	if res.InputTokens != 70 || res.OutputTokens != 7 {
		t.Errorf("usage %+v", res)
	}
	if done := eventsOf(evs, EventDone); len(done) != 1 || done[0].Data.(map[string]any)["stop"] != StopStopped {
		t.Errorf("done: %+v", done)
	}
}

// TestStoppedIsNotRetried: a request that ends because the turn was stopped is not sent again.
func TestStoppedIsNotRetried(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errStopped)
	if _, again := retryAfter(ctx, &provider.Error{Code: provider.CodeUnreachable}); again {
		t.Fatal("a stopped turn sends its request again")
	}
}

// TestStopIsThePersonsOwn: with nothing running Stop says so; a stop for another conversation, and one by someone
// else, leave the answer alone.
func TestStopIsThePersonsOwn(t *testing.T) {
	release := make(chan bool)
	e := newEnv(t, "owner", nil, withModel(modelFunc(func(ctx context.Context, _ provider.Request) (provider.Stream, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, provider.Transport(ctx.Err(), provider.Secret{})
		}
		return &events{evs: []provider.Event{{Kind: provider.EventText, Text: "Whole."}, {Kind: provider.EventDone, Stop: provider.StopEnd}}}, nil
	})))
	stop := func(p Principal, conv uuid.UUID) (bool, error) { return e.s.StopTurn(context.Background(), p, conv) }
	if ok, err := stop(e.p, e.conv); ok || err != nil {
		t.Fatalf("nothing runs: %v %v", ok, err)
	}
	_, ended := e.begin("hello")
	other, err := e.s.StartConversation(context.Background(), e.p)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := stop(e.p, other.ID); ok || err != nil {
		t.Fatalf("another conversation: %v %v", ok, err)
	}
	someone := e.p
	someone.UserID = uuid.New()
	_, err = stop(someone, e.conv)
	problemOf(t, err, http.StatusNotFound, CodeNotFound)
	close(release)
	if res := within(t, ended, "the end of the turn"); res.Stop != StopEnd || !strings.HasPrefix(res.Text, "Whole.") {
		t.Fatalf("result: %+v", res)
	}
}
