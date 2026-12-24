// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	prov "github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/fake"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The assistant's API (docs/review/2026-11-29-assistant.md §13, work package A5): the off state, the model
// configuration, streaming through the real middleware, confirmation, the dispatcher's via mark and isolation. The
// model is always a test double: no test reaches a model prov.

// modelBox is the provider the switch builds: whatever the test puts in it. It counts the builds.
type modelBox struct {
	mu     sync.Mutex
	p      prov.Provider
	builds atomic.Int32
	// forbid fails the test if anything builds a provider or sends it a request
	forbid *testing.T
}

func (b *modelBox) set(p prov.Provider) {
	b.mu.Lock()
	b.p = p
	b.mu.Unlock()
}

func (b *modelBox) build(c prov.Config) (prov.Provider, error) {
	b.builds.Add(1)
	if b.forbid != nil {
		b.forbid.Errorf("a provider was built while the assistant is off: %s", c.Kind)
	}
	return b, nil
}

func (b *modelBox) Stream(ctx context.Context, req prov.Request) (prov.Stream, error) {
	if b.forbid != nil {
		b.forbid.Error("a model was called while the assistant is off")
	}
	b.mu.Lock()
	p := b.p
	b.mu.Unlock()
	if p == nil {
		return nil, &prov.Error{Code: prov.CodeServer, Message: "no model in the box"}
	}
	return p.Stream(ctx, req)
}

type assistantEnv struct {
	t      *testing.T
	srv    *httptest.Server
	st     *store.Store
	model  *modelBox
	op     client
	owner  client
	member client
	tid    string
}

// assistantServer starts maturad's handler with the assistant (unless off) behind a server with short read and write
// timeouts, so that a stream that outlives them shows it is not cut by them.
func assistantServer(t *testing.T, off bool, box *modelBox) (*httptest.Server, *store.Store) {
	t.Helper()
	pool := testdb.New(t)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	keys := secrets.NewRing(local)
	st := store.New(pool)
	var logs io.Writer = io.Discard
	if os.Getenv("MATURA_TEST_LOG") != "" {
		logs = os.Stderr
	}
	server := api.New(st, api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(logs, nil)))
	server.EnableTenantKeys(keys, nil)
	server.EnableInternal(internalToken)
	server.SetInvitations(api.Invitations{PublicURL: "http://matura.test", Issuer: "http://keycloak.test/realms/matura",
		ClientID: "matura-console"})
	if !off {
		if err := server.EnableAssistant(context.Background(), api.AssistantConfig{Development: true, Build: box.build,
			KeepAlive: 100 * time.Millisecond, Poll: 50 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go server.RunAssistant(ctx)
	}
	srv := httptest.NewUnstartedServer(server.Handler())
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = time.Second, time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, st
}

// newAssistantEnv has an operator who turned the assistant on with the fake provider, and an organisation with an
// owner and a member.
func newAssistantEnv(t *testing.T) *assistantEnv {
	box := &modelBox{}
	srv, st := assistantServer(t, false, box)
	e := &assistantEnv{t: t, srv: srv, st: st, model: box,
		op:    client{t: t, srv: srv, user: ids.New(), op: true},
		owner: client{t: t, srv: srv, user: ids.New()}, member: client{t: t, srv: srv, user: ids.New()}}
	e.op.must(http.StatusOK, "PATCH", "/admin/v1/assistant", map[string]any{"enabled": true, "provider": "fake",
		"label": "Model: a test double", "tenant_default": "on"})
	e.member.must(http.StatusOK, "GET", "/v1/me", nil)
	e.tid = e.owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	e.owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members",
		map[string]any{"user_id": e.member.user, "tenant_role": "member"})
	return e
}

func (e *assistantEnv) base() string { return "/v1/tenants/" + e.tid + "/assistant" }

func (e *assistantEnv) conversation(c client) string {
	return c.must(http.StatusCreated, "POST", e.base()+"/conversations", nil)["id"].(string)
}

// request is client.do's request, unsent.
func (c client) request(method, path string, body any) *http.Request {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, r)
	if c.user != uuid.Nil {
		req.Header.Set("X-Matura-Dev-User", c.user.String())
		req.Header.Set("X-Matura-Dev-Email", emailOf(c))
	}
	if c.op {
		req.Header.Set("X-Matura-Dev-Operator", "true")
	}
	return req
}

type sse struct {
	Type string
	Data json.RawMessage
}

// readEvents reads server-sent events until the stream ends, sending each on out (if not nil) as it arrives.
func readEvents(t *testing.T, body io.Reader, out chan<- sse) (events []sse, comments int) {
	t.Helper()
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var cur sse
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, ":"):
			comments++
		case strings.HasPrefix(line, "event: "):
			cur.Type = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.Data = json.RawMessage(strings.TrimPrefix(line, "data: "))
		case line == "" && cur.Type != "":
			events = append(events, cur)
			if out != nil {
				out <- cur
			}
			cur = sse{}
		}
	}
	return events, comments
}

// turn sends a message and reads the whole answer.
func (e *assistantEnv) turn(c client, conv, msg string) []sse {
	e.t.Helper()
	res, err := http.DefaultClient.Do(c.request("POST", e.base()+"/conversations/"+conv+"/turns", map[string]any{"message": msg}))
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		b, _ := io.ReadAll(res.Body)
		e.t.Fatalf("turn: %d %s", res.StatusCode, b)
	}
	evs, _ := readEvents(e.t, res.Body, nil)
	if len(evs) == 0 || evs[len(evs)-1].Type != "done" {
		e.t.Fatalf("the stream did not end with done: %+v", evs)
	}
	return evs
}

func ofType(evs []sse, typ string) []sse {
	var out []sse
	for _, ev := range evs {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

func call(name string, input any) prov.Reply {
	raw, _ := json.Marshal(input)
	return prov.Reply{ToolCalls: []prov.ToolCall{{ID: "c-" + name, Name: name, Input: raw}}}
}

func say(text string) prov.Reply { return prov.Reply{Text: text} }

// proposal runs a turn whose model proposes one change with tool and input, and returns the action's id.
func (e *assistantEnv) proposal(c client, conv, tool string, input any, words ...string) string {
	e.t.Helper()
	model := fake.New(call(tool, input), say("Confirm the card to go ahead."))
	e.model.set(model)
	evs := e.turn(c, conv, "please do it "+strings.Join(words, " "))
	acts := ofType(evs, "action")
	if len(acts) != 1 {
		reqs := model.Requests()
		e.t.Fatalf("no proposal of %s: %+v", tool, reqs[len(reqs)-1].Messages[len(reqs[len(reqs)-1].Messages)-1].ToolResults)
	}
	var a struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(acts[0].Data, &a); err != nil || a.State != "proposed" {
		e.t.Fatalf("action event: %s", acts[0].Data)
	}
	return a.ID
}

// TestAssistantOffMeansOff: with MATURA_ASSISTANT=off only GET /v1/assistant exists, answering that it is off, and no
// provider is built or called; with the routes on but the configuration not turned on, they answer 404 and nothing
// is built either (§11.3).
func TestAssistantOffMeansOff(t *testing.T) {
	for _, off := range []bool{true, false} {
		box := &modelBox{forbid: t}
		srv, _ := assistantServer(t, off, box)
		op := client{t: t, srv: srv, user: ids.New(), op: true}
		owner := client{t: t, srv: srv, user: ids.New()}
		tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
		if got := owner.must(http.StatusOK, "GET", "/v1/assistant?tenant="+tid, nil); got["enabled"] != false ||
			got["reason"] != "installation" || got["label"] != nil || got["organisation"] != nil {
			t.Fatalf("off %v: GET /v1/assistant = %v", off, got)
		}
		base := "/v1/tenants/" + tid + "/assistant"
		for _, r := range []struct {
			method, path string
			body         any
		}{
			{"GET", base + "/conversations", nil}, {"POST", base + "/conversations", nil},
			{"GET", base + "/conversations/" + ids.New().String(), nil},
			{"POST", base + "/conversations/" + ids.New().String() + "/turns", map[string]any{"message": "hello"}},
			{"POST", base + "/actions/" + ids.New().String() + ":confirm", nil},
		} {
			code, body := owner.do(r.method, r.path, r.body)
			if code != http.StatusNotFound {
				t.Errorf("off %v: %s %s = %d %v", off, r.method, r.path, code, body)
			}
		}
		code, body := op.do("GET", "/admin/v1/assistant", nil)
		if off && code != http.StatusNotFound || !off && (code != http.StatusOK || body["status"] != "off" || body["enabled"] != false) {
			t.Errorf("off %v: GET /admin/v1/assistant = %d %v", off, code, body)
		}
		if n := box.builds.Load(); n != 0 {
			t.Errorf("off %v: %d providers built", off, n)
		}
	}
}

// TestAssistantSettingsAPI: the operator's model configuration. The key is write-only: never in a response, the
// audit log or the problem documents; changing the address without a new key drops it; If-Match is honoured; a bad
// configuration names its field; the connection test reports without a body and is rate limited.
func TestAssistantSettingsAPI(t *testing.T) {
	box := &modelBox{}
	srv, _ := assistantServer(t, false, box)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	member := client{t: t, srv: srv, user: ids.New()}
	member.must(http.StatusForbidden, "GET", "/admin/v1/assistant", nil)

	const key = "sk-test-0123456789abcdefghijklmnopqrstuv"
	got := op.must(http.StatusOK, "PATCH", "/admin/v1/assistant", map[string]any{"provider": "openai-compatible",
		"base_url": "http://10.1.2.3:11434/v1", "model": "llama3.1", "api_key": key, "label": "Model: Llama, here"})
	if got["api_key_set"] != true || got["key_fingerprint"] == "" || got["enabled"] != false || got["status"] != "off" ||
		got["version"] != float64(1) {
		t.Fatalf("after setting a key: %v", got)
	}
	// this server runs without MATURA_ASSISTANT_DAILY_TOKEN_BUDGET
	if w, _ := got["warnings"].([]any); len(w) != 1 || w[0] != "no daily budget is set" {
		t.Fatalf("warnings: %v", got["warnings"])
	}
	everything := func() string {
		_, a := op.do("GET", "/admin/v1/assistant", nil)
		_, b := op.do("GET", "/admin/v1/audit?tenant=installation&action=assistant.", nil)
		raw, _ := json.Marshal([]any{a, b})
		return string(raw)
	}
	all := everything()
	if strings.Contains(all, key) || strings.Contains(all, "key_sealed") || strings.Contains(all, "key_origin") {
		t.Fatalf("the key, or where it is kept, came back: %s", all)
	}
	if !strings.Contains(all, `"assistant.settings.updated"`) || !strings.Contains(all, `"key":"set"`) {
		t.Fatalf("no audit event of the change: %s", all)
	}

	// a stale version is refused
	req := op.request("PATCH", "/admin/v1/assistant", map[string]any{"model": "other"})
	req.Header.Set("If-Match", `"99"`)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("stale If-Match: %v %v", res, err)
	}
	// turning on without what it needs names the field
	code, prob := op.do("PATCH", "/admin/v1/assistant", map[string]any{"enabled": true, "label": ""})
	if code != http.StatusBadRequest || prob["field"] != "label" || strings.Contains(prob["type"].(string), "internal") {
		t.Fatalf("incomplete: %d %v", code, prob)
	}
	code, prob = op.do("PATCH", "/admin/v1/assistant", map[string]any{"base_url": "http://169.254.169.254/v1"})
	if code != http.StatusBadRequest || prob["field"] != "base_url" {
		t.Fatalf("metadata address: %d %v", code, prob)
	}
	// another address drops the key it was entered for
	got = op.must(http.StatusOK, "PATCH", "/admin/v1/assistant", map[string]any{"base_url": "http://10.9.9.9:11434/v1"})
	if got["api_key_set"] != false {
		t.Fatalf("the key went to another address: %v", got)
	}
	if !strings.Contains(everything(), `"key":"dropped"`) {
		t.Fatal("dropping the key was not audited")
	}

	// turned on: this replica builds the provider
	got = op.must(http.StatusOK, "PATCH", "/admin/v1/assistant", map[string]any{"enabled": true, "provider": "fake",
		"base_url": ""})
	if got["status"] != "on" || box.builds.Load() != 1 {
		t.Fatalf("turned on: %v (builds %d)", got, box.builds.Load())
	}
	if a := member.must(http.StatusOK, "GET", "/v1/assistant", nil); a["enabled"] != true || a["label"] != "Model: Llama, here" {
		t.Fatalf("availability: %v", a)
	}

	// the connection test: the stored configuration, then a candidate, without a body or the model's words
	probed := fake.New(call(prov.ProbeTool, map[string]any{"ok": true}), say("secret model words"))
	box.set(probed)
	res := op.must(http.StatusOK, "POST", "/admin/v1/assistant:test", nil)
	// with the tools of the configured level, so that a server that refuses one fails the test
	if tools := probed.Requests()[0].Tools; len(tools) < 2 || tools[0].Name != "search_docs" || tools[len(tools)-1].Name != prov.ProbeTool {
		t.Fatalf("the test sent the tools %+v", tools)
	}
	if res["reachable"] != true || res["ok"] != true || res["tool_calling"] != true {
		t.Fatalf("test: %v", res)
	}
	box.set(fake.New(say("I cannot call tools")))
	res = op.must(http.StatusOK, "POST", "/admin/v1/assistant:test", map[string]any{"model": "small"})
	if res["ok"] != true || res["tool_calling"] != false || !strings.Contains(res["advice"].(string), "level answers") {
		t.Fatalf("candidate test: %v", res)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "cannot call tools") {
		t.Fatalf("the model's words came back: %s", raw)
	}
	code, prob = op.do("POST", "/admin/v1/assistant:test", map[string]any{"provider": "anthropic"})
	if code != http.StatusBadRequest || prob["field"] != "api_key" {
		t.Fatalf("candidate without a key: %d %v", code, prob)
	}
	limited := false
	for i := 0; i < 8 && !limited; i++ {
		code, _ := op.do("POST", "/admin/v1/assistant:test", map[string]any{"provider": "anthropic"})
		limited = code == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("the connection test is not rate limited")
	}
	// the stored model was not changed by testing a candidate
	if got := op.must(http.StatusOK, "GET", "/admin/v1/assistant", nil); got["model"] != "llama3.1" || got["provider"] != "fake" {
		t.Fatalf("testing changed the configuration: %v", got)
	}
}

// gatedProvider answers "Hello", then waits for release, then " world".
type gatedProvider struct{ release chan struct{} }

func (g *gatedProvider) Stream(ctx context.Context, _ prov.Request) (prov.Stream, error) {
	return &gatedStream{ctx: ctx, release: g.release}, nil
}

type gatedStream struct {
	ctx     context.Context
	release chan struct{}
	i       int
	cur     prov.Event
}

func (s *gatedStream) Next() bool {
	s.i++
	switch s.i {
	case 1:
		s.cur = prov.Event{Kind: prov.EventText, Text: "Hello"}
	case 2:
		select {
		case <-s.release:
		case <-s.ctx.Done():
			return false
		}
		s.cur = prov.Event{Kind: prov.EventText, Text: " world"}
	case 3:
		s.cur = prov.Event{Kind: prov.EventDone, Stop: prov.StopEnd, Usage: prov.Usage{InputTokens: 10, OutputTokens: 2}}
	default:
		return false
	}
	return true
}

func (s *gatedStream) Event() prov.Event { return s.cur }
func (s *gatedStream) Err() error        { return s.ctx.Err() }
func (s *gatedStream) Close() error      { return nil }

// TestAssistantTurnStreams: through the whole middleware chain (an Idempotency-Key sent by mistake included) the
// answer arrives as it is written, comment lines keep a quiet stream open, and a turn longer than the server's write
// timeout is not cut.
func TestAssistantTurnStreams(t *testing.T) {
	e := newAssistantEnv(t)
	g := &gatedProvider{release: make(chan struct{})}
	e.model.set(g)
	conv := e.conversation(e.member)
	req := e.member.request("POST", e.base()+"/conversations/"+conv+"/turns", map[string]any{"message": "hello",
		"page": "/t/acme/members"})
	req.Header.Set("Idempotency-Key", "turn-1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("turn: %d %v", res.StatusCode, res.Header)
	}
	arrived := make(chan sse, 32)
	type result struct {
		evs      []sse
		comments int
	}
	done := make(chan result, 1)
	go func() {
		evs, comments := readEvents(t, res.Body, arrived)
		done <- result{evs, comments}
	}()
	select {
	case ev := <-arrived:
		if ev.Type != "text" || !strings.Contains(string(ev.Data), "Hello") {
			t.Fatalf("first event: %+v", ev)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first piece of the answer did not arrive before the answer was finished")
	}
	time.Sleep(1500 * time.Millisecond) // past the server's write and read timeouts (1 s)
	close(g.release)
	var r result
	select {
	case r = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the stream did not end")
	}
	if len(r.evs) == 0 || r.evs[len(r.evs)-1].Type != "done" {
		t.Fatalf("the stream was cut: %+v", r.evs)
	}
	if r.comments == 0 {
		t.Fatal("no keep-alive comment on a quiet stream")
	}
	text := ""
	for _, ev := range ofType(r.evs, "text") {
		var d struct{ Text string }
		_ = json.Unmarshal(ev.Data, &d)
		text += d.Text
	}
	if text != "Hello world" {
		t.Fatalf("text: %q", text)
	}
	th := e.member.must(http.StatusOK, "GET", e.base()+"/conversations/"+conv, nil)
	msgs := th["messages"].([]any)
	if len(msgs) != 2 || msgs[1].(map[string]any)["content"] != "Hello world" || th["conversation"].(map[string]any)["title"] != "hello" {
		t.Fatalf("stored: %v", th)
	}

	// refusals come before the stream, as problems
	code, prob := e.member.do("POST", e.base()+"/conversations/"+conv+"/turns", map[string]any{"message": "my key is " +
		"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----"})
	if code != http.StatusUnprocessableEntity || !strings.HasSuffix(prob["type"].(string), ":secret-in-message") {
		t.Fatalf("a secret in the message: %d %v", code, prob)
	}
	code, prob = e.member.do("POST", e.base()+"/conversations/"+ids.New().String()+"/turns", map[string]any{"message": "hi"})
	if code != http.StatusNotFound {
		t.Fatalf("no such conversation: %d %v", code, prob)
	}
}

// TestAssistantStopAndSearch: Stop over HTTP ends the answer and its stream; the conversation holds what there was and
// takes the next message. Only the person stops theirs. The options route searches the members beyond the form's first
// page and is the person's own.
func TestAssistantStopAndSearch(t *testing.T) {
	e := newAssistantEnv(t)
	g := &gatedProvider{release: make(chan struct{})} // never released
	e.model.set(g)
	conv := e.conversation(e.member)
	stop := e.base() + "/conversations/" + conv + "/turn:stop"
	if got := e.member.must(http.StatusOK, "POST", stop, nil); got["stopped"] != false {
		t.Fatalf("nothing runs: %v", got)
	}
	res, err := http.DefaultClient.Do(e.member.request("POST", e.base()+"/conversations/"+conv+"/turns", map[string]any{"message": "hello"}))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	arrived, all := make(chan sse, 32), make(chan []sse, 1)
	go func() {
		evs, _ := readEvents(t, res.Body, arrived)
		all <- evs
	}()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
	e.owner.must(http.StatusNotFound, "POST", stop, nil)
	if got := e.member.must(http.StatusOK, "POST", stop, nil); got["stopped"] != true {
		t.Fatalf("stop: %v", got)
	}
	select {
	case evs := <-all:
		if last := evs[len(evs)-1]; last.Type != "done" || !strings.Contains(string(last.Data), `"stop":"stopped"`) {
			t.Fatalf("the stream ended with %+v", last)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end")
	}
	msgs := e.member.must(http.StatusOK, "GET", e.base()+"/conversations/"+conv, nil)["messages"].([]any)
	if c := msgs[len(msgs)-1].(map[string]any)["content"].(string); !strings.HasPrefix(c, "Hello") || !strings.Contains(c, "stopped") {
		t.Fatalf("stored: %q", c)
	}
	e.model.set(fake.New(say("Hello again.")))
	e.turn(e.member, conv, "and now?")

	mine := e.conversation(e.owner)
	options := e.base() + "/conversations/" + mine + "/options"
	got := e.owner.must(http.StatusOK, "GET", options+"?source=members&q="+e.member.user.String()[24:], nil)
	items := got["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["value"] != e.member.user.String() || got["more"] != false {
		t.Fatalf("search: %v", got)
	}
	if got = e.owner.must(http.StatusOK, "GET", options+"?source=members&q=nobody-by-this-name", nil); len(got["items"].([]any)) != 0 {
		t.Fatalf("no match: %v", got)
	}
	e.owner.must(http.StatusBadRequest, "GET", options+"?source=secrets", nil)
	e.member.must(http.StatusNotFound, "GET", options+"?source=members", nil)
}

// TestAssistantConfirmation: a turn executes nothing; Confirm runs the stored call once, as the person, marked as made
// through the assistant in the audit log; a retried or concurrent confirmation does not run twice; another person
// cannot confirm; a sensitive proposal needs the typed word; a member's proposal of an admin's change gets the API's
// 403 and changes nothing.
func TestAssistantConfirmation(t *testing.T) {
	e := newAssistantEnv(t)
	conv := e.conversation(e.owner)
	id := e.proposal(e.owner, conv, "create_workspace", map[string]any{"name": "Marketing", "reason": "asked"})
	workspaces := func() []string {
		var out []string
		for _, w := range e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/workspaces", nil)["items"].([]any) {
			out = append(out, w.(map[string]any)["name"].(string))
		}
		return out
	}
	if ws := workspaces(); strings.Contains(strings.Join(ws, ","), "Marketing") {
		t.Fatalf("a turn made the change: %v", ws)
	}
	// someone else cannot confirm it, not even an owner of the organisation
	other := e.member
	other.must(http.StatusNotFound, "POST", e.base()+"/actions/"+id+":confirm", nil)

	const n = 5
	codes := make(chan int, n)
	outcomes := make(chan map[string]any, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, body := e.owner.do("POST", e.base()+"/actions/"+id+":confirm", nil)
			codes <- code
			if code == http.StatusOK {
				outcomes <- body
			}
		}()
	}
	wg.Wait()
	close(codes)
	close(outcomes)
	ok := 0
	for c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Errorf("concurrent confirm: %d", c)
		}
	}
	if ok != 1 {
		t.Fatalf("%d confirmations ran", ok)
	}
	out := <-outcomes
	if out["status"] != float64(http.StatusCreated) || out["action"].(map[string]any)["state"] != "done" ||
		out["body"].(map[string]any)["name"] != "Marketing" {
		t.Fatalf("outcome: %v", out)
	}
	if ws := workspaces(); strings.Count(strings.Join(ws, ","), "Marketing") != 1 {
		t.Fatalf("workspaces: %v", ws)
	}
	// the audit event says it came through the assistant, and the filter finds it
	page := e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit?via=assistant", nil)["items"].([]any)
	found := false
	for _, it := range page {
		ev := it.(map[string]any)
		via, _ := ev["actor"].(map[string]any)["via"].(map[string]any)
		if via["kind"] != "assistant" {
			t.Fatalf("the via filter let through %v", ev)
		}
		if ev["action"] == "workspace.created" && via["conversation"] == conv && via["action"] == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("no workspace.created event via the assistant: %v", page)
	}
	all := e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit", nil)["items"].([]any)
	if len(all) <= len(page) {
		t.Fatal("the via filter returned everything")
	}
	e.owner.must(http.StatusBadRequest, "GET", "/v1/tenants/"+e.tid+"/audit?via=portal", nil)
	if v := e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit:verify", nil); v["ok"] != true {
		t.Fatalf("the chain with a via event does not verify: %v", v)
	}

	// sensitive: the typed word. The conversation read the organisation's own text (the workspace's name in the
	// outcome), so the person names the member in their own words.
	id = e.proposal(e.owner, conv, "remove_member", map[string]any{"user_id": e.member.user.String(), "reason": "asked"},
		"remove", emailOf(e.member))
	code, prob := e.owner.do("POST", e.base()+"/actions/"+id+":confirm", map[string]any{"typed": "yes"})
	if code != http.StatusUnprocessableEntity || !strings.HasSuffix(prob["type"].(string), ":confirmation-mismatch") {
		t.Fatalf("wrong word: %d %v", code, prob)
	}
	out = e.owner.must(http.StatusOK, "POST", e.base()+"/actions/"+id+":confirm", map[string]any{"typed": emailOf(e.member)})
	if out["status"] != float64(http.StatusNoContent) {
		t.Fatalf("remove: %v", out)
	}
	e.member.must(http.StatusNotFound, "GET", "/v1/tenants/"+e.tid, nil)

	// cancel: nothing is done
	id = e.proposal(e.owner, conv, "create_workspace", map[string]any{"name": "Sales", "reason": "asked"})
	if a := e.owner.must(http.StatusOK, "POST", e.base()+"/actions/"+id+":cancel", nil); a["state"] != "cancelled" {
		t.Fatalf("cancel: %v", a)
	}
	e.owner.must(http.StatusConflict, "POST", e.base()+"/actions/"+id+":confirm", nil)
	if ws := workspaces(); strings.Contains(strings.Join(ws, ","), "Sales") {
		t.Fatal("a cancelled proposal ran")
	}

	// a member proposing what needs an admin: the API's own 403, and nothing changes
	e.owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+e.tid+"/members",
		map[string]any{"user_id": e.member.user, "tenant_role": "member"})
	mconv := e.conversation(e.member)
	id = e.proposal(e.member, mconv, "create_workspace", map[string]any{"name": "Shadow", "reason": "asked"})
	out = e.member.must(http.StatusOK, "POST", e.base()+"/actions/"+id+":confirm", nil)
	if out["status"] != float64(http.StatusForbidden) || out["problem"] == nil || out["action"].(map[string]any)["state"] != "failed" {
		t.Fatalf("member's admin change: %v", out)
	}
	if ws := workspaces(); strings.Contains(strings.Join(ws, ","), "Shadow") {
		t.Fatal("a member's proposal of an admin change ran")
	}

	// a batch of change proposals of one turn, in a conversation that has read nothing of the organisation's
	conv = e.conversation(e.owner)
	e.model.set(fake.New(prov.Reply{ToolCalls: []prov.ToolCall{
		{ID: "1", Name: "create_workspace", Input: json.RawMessage(`{"name":"North","reason":"r"}`)},
		{ID: "2", Name: "create_workspace", Input: json.RawMessage(`{"name":"South","reason":"r"}`)}}}, say("Two cards.")))
	var batch []string
	for _, ev := range ofType(e.turn(e.owner, conv, "two workspaces"), "action") {
		var a struct{ ID string }
		_ = json.Unmarshal(ev.Data, &a)
		batch = append(batch, a.ID)
	}
	if len(batch) != 2 {
		t.Fatalf("batch proposals: %v", batch)
	}
	res := e.owner.must(http.StatusOK, "POST", e.base()+"/actions:confirm", map[string]any{"ids": batch})
	if rs := res["results"].([]any); len(rs) != 2 || res["complete"] != true ||
		rs[0].(map[string]any)["status"] != float64(http.StatusCreated) || rs[1].(map[string]any)["status"] != float64(http.StatusCreated) {
		t.Fatalf("batch: %v", res)
	}
}

// TestAssistantSecretGoesToTheScreenOnly: a confirmed invitation's link is in the confirm response (no-store) and
// nowhere the model or the conversation can see it.
func TestAssistantSecretGoesToTheScreenOnly(t *testing.T) {
	e := newAssistantEnv(t)
	conv := e.conversation(e.owner)
	id := e.proposal(e.owner, conv, "invite_member", map[string]any{"email": "ben@example.test", "tenant_role": "member",
		"reason": "asked"})
	req := e.owner.request("POST", e.base()+"/actions/"+id+":confirm", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("confirm: %d %v", res.StatusCode, res.Header)
	}
	link, _ := out["body"].(map[string]any)["accept_url"].(string)
	if out["status"] != float64(http.StatusCreated) || link == "" {
		t.Fatalf("outcome: %v", out)
	}
	token := link[strings.LastIndexAny(link, "=/")+1:]
	model := fake.New(say("It is sent."))
	e.model.set(model)
	e.turn(e.owner, conv, "is it done?")
	th := e.owner.must(http.StatusOK, "GET", e.base()+"/conversations/"+conv, nil)
	raw, _ := json.Marshal(th)
	reqs, _ := json.Marshal(model.Requests())
	if len(token) < 16 || strings.Contains(string(raw), token) || strings.Contains(string(reqs), token) {
		t.Fatalf("the one-time link reached the conversation or the model (token %q)", token)
	}
	if !strings.Contains(string(reqs), "ben@example.test") {
		t.Fatal("the outcome's safe fields did not reach the model")
	}
}

// TestAssistantIsolation: conversations are private to their person, whatever their role, and concurrent turns in two
// organisations never see each other's data.
func TestAssistantIsolation(t *testing.T) {
	e := newAssistantEnv(t)
	conv := e.conversation(e.member)
	// the organisation's owner, an operator, and the member through another organisation's path see nothing
	e.owner.must(http.StatusNotFound, "GET", e.base()+"/conversations/"+conv, nil)
	e.owner.must(http.StatusNotFound, "DELETE", e.base()+"/conversations/"+conv, nil)
	// an operator who is no member needs support access, which is read-only, and then sees only their own
	e.op.must(http.StatusForbidden, "GET", e.base()+"/conversations/"+conv, nil)
	if items := e.owner.must(http.StatusOK, "GET", e.base()+"/conversations", nil)["items"].([]any); len(items) != 0 {
		t.Fatalf("the owner lists the member's conversations: %v", items)
	}
	globex := e.op.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	e.member.must(http.StatusNotFound, "GET", "/v1/tenants/"+globex+"/assistant/conversations/"+conv, nil)
	if items := e.member.must(http.StatusOK, "GET", e.base()+"/conversations", nil)["items"].([]any); len(items) != 1 {
		t.Fatalf("the member's own list: %v", items)
	}

	// two organisations, turns at once: each read sees its own members only
	other := client{t: t, srv: e.srv, user: ids.New()}
	otid := other.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "initech", "name": "Initech"})["id"].(string)
	var mu sync.Mutex
	seen := map[string][]string{} // tenant id -> tool results
	model := fake.New()
	model.Respond = func(req prov.Request) prov.Reply {
		last := req.Messages[len(req.Messages)-1]
		if len(last.ToolResults) == 0 {
			return call("list_members", map[string]any{})
		}
		mu.Lock()
		defer mu.Unlock()
		for _, tid := range []string{e.tid, otid} {
			if strings.Contains(req.Context, tid) {
				seen[tid] = append(seen[tid], last.ToolResults[0].Content)
			}
		}
		return say("done")
	}
	e.model.set(model)
	oconv := other.must(http.StatusCreated, "POST", "/v1/tenants/"+otid+"/assistant/conversations", nil)["id"].(string)
	var wg sync.WaitGroup
	for _, x := range []struct {
		c    client
		base string
		conv string
	}{{e.owner, e.base(), e.conversation(e.owner)}, {other, "/v1/tenants/" + otid + "/assistant", oconv}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 3 {
				res, err := http.DefaultClient.Do(x.c.request("POST", x.base+"/conversations/"+x.conv+"/turns",
					map[string]any{"message": "who is here?"}))
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, res.Body)
				res.Body.Close()
			}
		}()
	}
	wg.Wait()
	if len(seen[e.tid]) != 3 || len(seen[otid]) != 3 {
		t.Fatalf("turns: %d and %d", len(seen[e.tid]), len(seen[otid]))
	}
	for _, r := range seen[e.tid] {
		if !strings.Contains(r, e.owner.user.String()) || strings.Contains(r, other.user.String()) {
			t.Fatalf("acme's read: %s", r)
		}
	}
	for _, r := range seen[otid] {
		if !strings.Contains(r, other.user.String()) || strings.Contains(r, e.owner.user.String()) ||
			strings.Contains(r, e.member.user.String()) {
			t.Fatalf("initech's read: %s", r)
		}
	}
}

// TestAssistantOrganisationSetting: owners turn the assistant off and on for their organisation; others may not; the
// availability says why; owners and admins see the setting.
func TestAssistantOrganisationSetting(t *testing.T) {
	e := newAssistantEnv(t)
	if a := e.owner.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != true ||
		a["organisation"].(map[string]any)["setting"] != "default" || a["organisation"].(map[string]any)["can_change"] != true {
		t.Fatalf("owner's view: %v", a)
	}
	if a := e.member.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != true || a["organisation"] != nil {
		t.Fatalf("member's view: %v", a)
	}
	e.member.must(http.StatusForbidden, "PATCH", "/v1/tenants/"+e.tid, map[string]any{"assistant": "off"})
	e.owner.must(http.StatusUnprocessableEntity, "PATCH", "/v1/tenants/"+e.tid, map[string]any{"assistant": "maybe"})
	e.owner.must(http.StatusOK, "PATCH", "/v1/tenants/"+e.tid, map[string]any{"assistant": "off"})
	if a := e.member.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != false || a["reason"] != "organisation" {
		t.Fatalf("turned off: %v", a)
	}
	code, prob := e.member.do("POST", e.base()+"/conversations", nil)
	if code != http.StatusForbidden || !strings.HasSuffix(prob["type"].(string), ":assistant-organisation") {
		t.Fatalf("a conversation while off: %d %v", code, prob)
	}
	audit := e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/audit?action=tenant.assistant", nil)["items"].([]any)
	if len(audit) != 1 {
		t.Fatalf("audit: %v", audit)
	}
	e.owner.must(http.StatusOK, "PATCH", "/v1/tenants/"+e.tid, map[string]any{"assistant": "default"})
	if a := e.member.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != true {
		t.Fatalf("back to the default: %v", a)
	}
	// a suspended organisation has no assistant, which its members are told rather than refused
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":suspend", map[string]any{"reason": "unpaid"})
	if a := e.member.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != false ||
		a["reason"] != "inactive" || a["organisation"] != nil {
		t.Fatalf("suspended: %v", a)
	}
	e.member.must(http.StatusForbidden, "POST", e.base()+"/conversations", nil)
	e.op.must(http.StatusOK, "POST", "/admin/v1/tenants/"+e.tid+":resume", nil)
	if a := e.member.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != true {
		t.Fatalf("resumed: %v", a)
	}
	// someone else's organisation is not found
	stranger := client{t: t, srv: e.srv, user: ids.New()}
	stranger.must(http.StatusNotFound, "GET", "/v1/assistant?tenant="+e.tid, nil)
}

// TestAssistantSettingsReachEveryReplica: a change stored by one replica is applied by another within its poll.
func TestAssistantSettingsReachEveryReplica(t *testing.T) {
	e := newAssistantEnv(t)
	// a second replica on the same database
	box := &modelBox{}
	local, _ := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	keys := secrets.NewRing(local)
	second := api.New(e.st, api.DevAuthenticator{}, keys, nil)
	second.EnableTenantKeys(keys, nil)
	if err := second.EnableAssistant(context.Background(), api.AssistantConfig{Development: true, Build: box.build,
		Poll: 50 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go second.RunAssistant(ctx)
	srv2 := httptest.NewServer(second.Handler())
	defer srv2.Close()
	member2 := client{t: t, srv: srv2, user: e.member.user}
	if a := member2.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil); a["enabled"] != true {
		t.Fatalf("second replica at start: %v", a)
	}
	e.op.must(http.StatusOK, "PATCH", "/admin/v1/assistant", map[string]any{"enabled": false})
	deadline := time.Now().Add(5 * time.Second)
	for {
		a := member2.must(http.StatusOK, "GET", "/v1/assistant?tenant="+e.tid, nil)
		if a["enabled"] == false && a["reason"] == "installation" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second replica did not follow: %v", a)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// turnWith sends a turn's body (message, answer or repeat) and reads the whole answer.
func (e *assistantEnv) turnWith(c client, conv string, body map[string]any) []sse {
	e.t.Helper()
	res, err := http.DefaultClient.Do(c.request("POST", e.base()+"/conversations/"+conv+"/turns", body))
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		e.t.Fatalf("turn: %d %s", res.StatusCode, b)
	}
	evs, _ := readEvents(e.t, res.Body, nil)
	return evs
}

// TestAssistantAnswerAndRepeat (docs/review/2026-11-30-assistant-ux.md §5): a question's options come from the
// organisation, the answer is posted by value and written into the conversation by the server, widgets and steps come
// back with the conversation, a confirmation says what comes next, and Propose it again is asked for by the
// proposal's id.
func TestAssistantAnswerAndRepeat(t *testing.T) {
	e := newAssistantEnv(t)
	conv := e.conversation(e.owner)
	e.model.set(fake.New(
		call("ask", map[string]any{"questions": []any{
			map[string]any{"header": "Member", "question": "Who?", "kind": "one", "options": nil, "source": "members", "source_arg": nil, "format": nil},
			map[string]any{"header": "Role", "question": "Which role?", "kind": "one", "options": nil, "source": "tenant_roles", "source_arg": nil, "format": nil},
		}}),
		say("Choose above."),
		say("Thanks."),
	))
	evs := e.turn(e.owner, conv, "change someone's role")
	asks := ofType(evs, "ask")
	if len(asks) != 1 {
		t.Fatalf("events: %+v", evs)
	}
	var ask struct {
		ID        string `json:"id"`
		Type      string `json:"type"`
		Questions []struct {
			Options []struct{ Value, Label string } `json:"options"`
		} `json:"questions"`
		Choices []string `json:"choices"`
	}
	if err := json.Unmarshal(asks[0].Data, &ask); err != nil || ask.Type != "ask" || len(ask.Questions) != 2 || len(ask.Choices) != 2 {
		t.Fatalf("ask: %s", asks[0].Data)
	}
	member := ""
	for _, o := range ask.Questions[0].Options {
		if o.Value == e.member.user.String() {
			member = o.Value
		}
	}
	if member == "" {
		t.Fatalf("the member is not among the options: %s", asks[0].Data)
	}
	turns := e.base() + "/conversations/" + conv + "/turns"
	// one of message, answer and repeat; values among the options
	e.owner.must(http.StatusBadRequest, "POST", turns, map[string]any{"message": "x", "answer": map[string]any{"ask_id": ask.ID, "values": [][]string{{member}, {"admin"}}}})
	e.owner.must(http.StatusBadRequest, "POST", turns, map[string]any{"answer": map[string]any{"values": [][]string{}}})
	if _, out := e.owner.do("POST", turns, map[string]any{"answer": map[string]any{"ask_id": ask.ID, "values": [][]string{{"someone"}, {"admin"}}}}); out["status"] != float64(http.StatusUnprocessableEntity) {
		t.Fatalf("a value outside the options: %v", out)
	}
	e.turnWith(e.owner, conv, map[string]any{"answer": map[string]any{"ask_id": ask.ID, "values": [][]string{{member}, {"admin"}}, "other": nil}})
	if code, out := e.owner.do("POST", turns, map[string]any{"answer": map[string]any{"ask_id": ask.ID, "values": [][]string{{member}, {"admin"}}}}); code != http.StatusConflict || !strings.HasSuffix(fmt.Sprint(out["type"]), ":question-answered") {
		t.Fatalf("answered twice: %d %v", code, out)
	}
	th := e.owner.must(http.StatusOK, "GET", e.base()+"/conversations/"+conv, nil)
	var kinds []string
	for _, raw := range th["messages"].([]any) {
		m := raw.(map[string]any)
		k := m["role"].(string)
		if w, ok := m["widget"].(map[string]any); ok {
			k += ":" + w["type"].(string)
		}
		if o, ok := m["origin"].(string); ok {
			k += ":" + o
		}
		kinds = append(kinds, k)
	}
	if got := strings.Join(kinds, ","); got != "user:typed,tool,assistant,widget:ask,user:choice,assistant" {
		t.Fatalf("messages: %s", got)
	}
	if first := th["messages"].([]any)[2].(map[string]any); first["steps"] == nil {
		t.Fatalf("the answer has no steps: %v", first)
	}

	// a confirmation carries its next steps (the task of the catalogue's next: createGrant), and the decided proposal
	// can be repeated
	id := e.proposal(e.owner, conv, "create_workspace", map[string]any{"name": "Marketing", "reason": "asked"})
	out := e.owner.must(http.StatusOK, "POST", e.base()+"/actions/"+id+":confirm", nil)
	if next, ok := out["next"].([]any); !ok || len(next) != 1 || next[0].(map[string]any)["id"] != "grant_app_role" {
		t.Fatalf("outcome: %v", out)
	}
	card := out["action"].(map[string]any)["card"].(map[string]any)
	if card["action"] != "Create workspace" || card["page_title"] != "Workspaces" || card["facts"] == nil {
		t.Fatalf("card: %v", card)
	}
	e.model.set(fake.New(say("Proposing it again.")))
	e.turnWith(e.owner, conv, map[string]any{"repeat": map[string]any{"action_id": id}})
	msgs := e.owner.must(http.StatusOK, "GET", e.base()+"/conversations/"+conv, nil)["messages"].([]any)
	var last map[string]any
	for _, raw := range msgs {
		if m := raw.(map[string]any); m["role"] == "user" {
			last = m
		}
	}
	if last["origin"] != "quoted" || last["content"] != "Please propose this again: Create the workspace Marketing" {
		t.Fatalf("the repeat: %v", last)
	}
	e.owner.must(http.StatusNotFound, "POST", turns, map[string]any{"repeat": map[string]any{"action_id": ids.New()}})
}
