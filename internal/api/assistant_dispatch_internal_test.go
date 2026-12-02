// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant"
	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

type outerKey struct{}

func testDispatcher(t *testing.T, auth Authenticator, h http.Handler) (*dispatcher, *http.Request) {
	t.Helper()
	cat, err := catalogue.Default()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{auth: auth, assistant: &assistantState{cat: cat}}
	s.dispatchTo.Store(&handlerBox{h})
	outer := httptest.NewRequest("POST", "/v1/tenants/x/assistant/conversations/y/turns", nil)
	outer = outer.WithContext(context.WithValue(outer.Context(), outerKey{}, "outer"))
	outer.RemoteAddr = "192.0.2.7:4242"
	outer.Header.Set("Authorization", "Bearer the-token")
	outer.Header.Set("X-Matura-Dev-User", "d0c5d0c5-0000-4000-8000-000000000001")
	outer.Header.Set("X-Request-Id", "req_outer")
	outer.Header.Set("User-Agent", "portal/1")
	outer.Header.Set("Cookie", "session=nope")
	return s.dispatcher(outer), outer
}

// TestDispatcherRefuses: whatever the orchestrator asks, the dispatcher never calls outside the API, the assistant's
// own routes, a path in any but its plain form, an operation other than the one named, or one the catalogue does not
// allow for its method; and it never makes a change that is not a confirmed proposal.
func TestDispatcherRefuses(t *testing.T) {
	called := false
	d, _ := testDispatcher(t, DevAuthenticator{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	tid, uid, action := ids.New().String(), ids.New().String(), ids.New()
	cases := map[string]assistant.Call{
		"internal":          {OperationID: "getTokenContext", Method: "POST", Path: "/internal/v1/token-context", ActionID: action},
		"scim":              {OperationID: "scimListUsers", Method: "GET", Path: "/scim/v2/tenants/" + tid + "/Users"},
		"portal":            {OperationID: "portalConfig", Method: "GET", Path: "/portal/config.json"},
		"assistant":         {OperationID: "listAssistantConversations", Method: "GET", Path: "/v1/tenants/" + tid + "/assistant/conversations"},
		"assistant admin":   {OperationID: "getAssistantSettings", Method: "GET", Path: "/admin/v1/assistant"},
		"assistant case":    {OperationID: "getAssistant", Method: "GET", Path: "/v1/Assistant"},
		"dot dot":           {OperationID: "listMembers", Method: "GET", Path: "/v1/tenants/" + tid + "/../" + tid + "/members"},
		"double slash":      {OperationID: "listMembers", Method: "GET", Path: "/v1/tenants//" + tid + "/members"},
		"query in path":     {OperationID: "listMembers", Method: "GET", Path: "/v1/tenants/" + tid + "/members?x=1"},
		"escaped":           {OperationID: "listMembers", Method: "GET", Path: "/v1/tenants/" + tid + "%2Fmembers"},
		"other operation":   {OperationID: "listMembers", Method: "GET", Path: "/v1/tenants/" + tid + "/workspaces"},
		"never":             {OperationID: "listTenants", Method: "GET", Path: "/v1/tenants"},
		"read as change":    {OperationID: "listMembers", Method: "POST", Path: "/v1/tenants/" + tid + "/members", ActionID: action},
		"handoff":           {OperationID: "deleteTenant", Method: "DELETE", Path: "/v1/tenants/" + tid, ActionID: action},
		"unconfirmed":       {OperationID: "removeMember", Method: "DELETE", Path: "/v1/tenants/" + tid + "/members/" + uid},
		"method":            {OperationID: "listMembers", Method: "HEAD", Path: "/v1/tenants/" + tid + "/members"},
		"handoff by body":   {OperationID: "createInvitation", Method: "POST", Path: "/v1/tenants/" + tid + "/invitations", ActionID: action, Body: []byte(`{"email":"a@b.example","delivery":"temp_password"}`)},
		"not a JSON object": {OperationID: "createWorkspace", Method: "POST", Path: "/v1/tenants/" + tid + "/workspaces", ActionID: action, Body: []byte(`[1]`)},
	}
	for name, c := range cases {
		if _, err := d.Do(context.Background(), c); !errors.Is(err, errDispatch) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	if called {
		t.Fatal("a refused call reached the handler")
	}
}

// TestDispatcherCall: an allowed call reaches the handler with the person's credentials, a request id of its own,
// the client's address, the idempotency key and the via mark, and none of the outer request's context values or
// other headers.
func TestDispatcherCall(t *testing.T) {
	var got *http.Request
	var body string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("X-Request-Id", r.Header.Get("X-Request-Id"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"w1"}`))
	})
	d, _ := testDispatcher(t, DevAuthenticator{}, h)
	tid, conv, action := ids.New(), ids.New(), ids.New()
	res, err := d.Do(context.Background(), assistant.Call{OperationID: "createWorkspace", Method: "POST",
		Path: "/v1/tenants/" + tid.String() + "/workspaces", Body: []byte(`{"name":"Marketing"}`),
		IdempotencyKey: action.String(), ConversationID: conv, ActionID: action})
	if err != nil || res.Status != http.StatusCreated || string(res.Body) != `{"id":"w1"}` || res.RequestID != "req_outer.a1" {
		t.Fatalf("response: %+v %v", res, err)
	}
	h2 := got.Header
	switch {
	case h2.Get("Authorization") != "Bearer the-token", h2.Get("X-Matura-Dev-User") == "",
		h2.Get("Idempotency-Key") != action.String(), h2.Get("Content-Type") != "application/json",
		h2.Get("User-Agent") != "portal/1", h2.Get("Cookie") != "", got.RemoteAddr != "192.0.2.7:4242", body != `{"name":"Marketing"}`:
		t.Fatalf("request: %v %s %q", h2, got.RemoteAddr, body)
	}
	if got.Context().Value(outerKey{}) != nil {
		t.Fatal("the outer request's context values reached the call")
	}
	via := viaFrom(got.Context())
	if via == nil || *via != (store.Via{Kind: store.ViaAssistant, Conversation: conv.String(), Action: action.String()}) {
		t.Fatalf("via: %+v", via)
	}
	// a read: no idempotency key, no body, its own request id, and no action in the mark
	res, err = d.Do(context.Background(), assistant.Call{OperationID: "listMembers", Method: "GET",
		Path: "/v1/tenants/" + tid.String() + "/members", ConversationID: conv})
	if err != nil || res.RequestID != "req_outer.a2" || got.Header.Get("Idempotency-Key") != "" || got.Header.Get("Content-Type") != "" {
		t.Fatalf("read: %+v %v %v", res, err, got.Header)
	}
	if v := viaFrom(got.Context()); v == nil || v.Action != "" || v.Conversation != conv.String() {
		t.Fatalf("read via: %+v", v)
	}
	// development headers only with development sign-in
	d, _ = testDispatcher(t, JWTAuthenticator{}, h)
	if _, err := d.Do(context.Background(), assistant.Call{OperationID: "listMembers", Method: "GET",
		Path: "/v1/tenants/" + tid.String() + "/members", ConversationID: conv}); err != nil || got.Header.Get("X-Matura-Dev-User") != "" {
		t.Fatalf("development headers sent to a JWT server: %v %v", err, got.Header)
	}
}

// TestViaOnlyFromTheDispatcher: an ordinary request's context never carries the mark, whatever it sends.
func TestViaOnlyFromTheDispatcher(t *testing.T) {
	r := httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Via", "assistant")
	r.Header.Set("X-Matura-Via", "assistant")
	if viaFrom(r.Context()) != nil {
		t.Fatal("a request from outside carries the via mark")
	}
	if !assistantTurnPath("/v1/tenants/"+uuid.NewString()+"/assistant/conversations/"+uuid.NewString()+"/turns") ||
		assistantTurnPath("/v1/tenants/x/assistant/conversations") || assistantTurnPath("/v1/tenants/x/members/y/z/turns") {
		t.Fatal("assistantTurnPath")
	}
	if !strings.HasPrefix(assistantTurnPattern, "POST ") {
		t.Fatal("assistantTurnPattern")
	}
}
