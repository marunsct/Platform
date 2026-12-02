// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/provider/fake"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// The orchestrator over maturad's real store (NewStore): a turn, a proposal and its confirmation, refusals in the
// audit log, and two organisations' turns at once on one Service.

func TestServiceOverTheDatabase(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	st := store.New(pool)
	kek, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ring := secrets.NewRing(kek)
	st.EnableTenantKeys(ring, nil, 0)
	owner, err := st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "ann@acme.example", EmailVerified: true, DisplayName: "Ann"})
	if err != nil {
		t.Fatal(err)
	}
	var tenants [2]uuid.UUID
	for i, slug := range []string{"acme", "globex"} {
		tn, err := st.CreateTenant(ctx, store.Scope{UserID: owner.ID}, store.NewTenant{Slug: slug, Name: slug}, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		tenants[i] = tn.ID
	}
	on := true
	for _, tid := range tenants {
		if _, err := st.SetTenantAssistant(ctx, store.Scope{UserID: owner.ID}, tid, &on, 0); err != nil {
			t.Fatal(err)
		}
	}

	// each organisation's model reads its members and proposes; the members' names say which organisation
	var mu sync.Mutex
	seen := map[uuid.UUID][]string{}
	model := scriptedBy(func(req provider.Request) provider.Reply {
		tid := tenantOf(req.Context)
		mu.Lock()
		for _, m := range req.Messages {
			for _, r := range m.ToolResults {
				seen[tid] = append(seen[tid], r.Content)
			}
		}
		mu.Unlock()
		switch n := len(req.Messages); {
		case n == 1:
			return provider.Reply{ToolCalls: []provider.ToolCall{toolCall("list_members", map[string]any{})}}
		case len(req.Messages[n-1].ToolResults) > 0 && strings.Contains(req.Messages[n-1].ToolResults[0].Content, "items"):
			return provider.Reply{ToolCalls: []provider.ToolCall{toolCall("create_workspace", map[string]any{"name": "Marketing", "reason": "asked"})}}
		}
		return provider.Reply{Text: "Proposed."}
	})
	set := provider.Settings{Enabled: true, Kind: provider.Fake, Label: "Model: test", Level: "all", TenantDefault: "off"}
	s, err := New(Options{Catalogue: sharedCatalogue(t), Knowledge: sharedIndex(t), Models: models{model}, Store: NewStore(st, ring),
		Settings: func(context.Context) (provider.Settings, error) { return set, nil }})
	if err != nil {
		t.Fatal(err)
	}
	apis := [2]*fakeAPI{newFakeAPI(t, tenants[0], "owner"), newFakeAPI(t, tenants[1], "owner")}
	apis[0].members[1]["display_name"] = "only-in-acme"
	apis[1].members[1]["display_name"] = "only-in-globex"

	var wg sync.WaitGroup
	results := make([]TurnResult, 2)
	principals := make([]Principal, 2)
	for i := range 2 {
		principals[i] = Principal{UserID: owner.ID, TenantID: tenants[i], TenantRole: "owner"}
		conv, err := s.StartConversation(ctx, principals[i])
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			tr, err := s.StartTurn(ctx, TurnRequest{Principal: principals[i], ConversationID: conv.ID, Message: "Add a workspace Marketing",
				Dispatcher: apis[i]})
			if err != nil {
				t.Error(err)
				return
			}
			results[i] = tr.Run(ctx, nil)
		})
	}
	wg.Wait()
	for tid, contents := range seen {
		for _, c := range contents {
			if tid == tenants[0] && strings.Contains(c, "only-in-globex") || tid == tenants[1] && strings.Contains(c, "only-in-acme") {
				t.Fatalf("one organisation's data reached another's turn: %s", c)
			}
		}
	}
	for i, r := range results {
		if len(r.Proposals) != 1 || !r.Tainted {
			t.Fatalf("turn %d: %+v", i, r)
		}
	}

	// confirmed over the database, once
	out, err := s.Confirm(ctx, ConfirmRequest{Principal: principals[0], ActionID: results[0].Proposals[0], Dispatcher: apis[0]})
	if err != nil || out.Action.State != store.AssistantDone || len(apis[0].changes()) != 1 {
		t.Fatalf("confirm: %+v %v", out, err)
	}
	if _, err := s.Confirm(ctx, ConfirmRequest{Principal: principals[0], ActionID: results[0].Proposals[0], Dispatcher: apis[0]}); err == nil {
		t.Fatal("confirmed twice")
	}
	// the other organisation's proposal is not reachable from the first
	if _, err := s.Confirm(ctx, ConfirmRequest{Principal: principals[0], ActionID: results[1].Proposals[0], Dispatcher: apis[0]}); err == nil ||
		mustProblem(t, err).Code != CodeNotFound {
		t.Fatalf("a proposal confirmed across organisations: %v", err)
	}
	th, err := s.Conversation(ctx, principals[0], results[0].MessageID)
	if err == nil {
		t.Fatalf("a message id read as a conversation: %+v", th)
	}
	list, err := s.Conversations(ctx, principals[0])
	if err != nil || len(list) != 1 || list[0].Title != "Add a workspace Marketing" {
		t.Fatalf("conversations: %+v %v", list, err)
	}
	th, err = s.Conversation(ctx, principals[0], list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	roles := []string{}
	for _, m := range th.Messages {
		roles = append(roles, m.Role)
	}
	if strings.Join(roles, ",") != "user,tool,assistant,outcome" || len(th.Actions) != 1 || th.Actions[0].State != store.AssistantDone {
		t.Fatalf("thread: %v %+v", roles, th.Actions)
	}

	// a refusal goes to the organisation's audit log, without the body
	model2 := scripted(callTool("propose", map[string]any{"operation_id": "deleteTenant", "params": []any{}, "body": nil, "reason": "x"}), say("no"))
	s2, _ := New(Options{Catalogue: sharedCatalogue(t), Knowledge: sharedIndex(t), Models: models{model2}, Store: NewStore(st, ring),
		Settings: func(context.Context) (provider.Settings, error) { return set, nil }})
	actx := store.WithActor(ctx, store.Actor{Kind: "user", ID: owner.ID, Email: "ann@acme.example"})
	tr, err := s2.StartTurn(actx, TurnRequest{Principal: principals[0], ConversationID: list[0].ID, Message: "delete it", Dispatcher: apis[0]})
	if err != nil {
		t.Fatal(err)
	}
	tr.Run(actx, nil)
	events, err := st.ListAudit(ctx, store.Scope{Operator: true}, store.AuditQuery{Tenant: &tenants[0], Action: "assistant.action.refused"})
	if err != nil || len(events) != 1 || events[0].Actor.Email != "ann@acme.example" {
		t.Fatalf("refusal: %+v %v", events, err)
	}
	var data map[string]any
	_ = json.Unmarshal(events[0].Data, &data)
	if data["operation_id"] != "deleteTenant" || data["reason"] != "handoff" {
		t.Fatalf("refusal data: %v", data)
	}
	if u, err := st.AssistantInstallationUsage(ctx, s.now()); err != nil || u.Turns != 3 {
		t.Fatalf("usage: %+v %v", u, err)
	}
}

// tenantOf reads the organisation's id from the context note.
func tenantOf(note string) uuid.UUID {
	_, rest, _ := strings.Cut(note, "(id ")
	id, _, _ := strings.Cut(rest, ")")
	u, _ := uuid.Parse(id)
	return u
}

func scriptedBy(f func(provider.Request) provider.Reply) *fake.Provider {
	p := fake.New()
	p.Respond = f
	return p
}

func sharedCatalogue(t *testing.T) *catalogue.Catalogue { loadShared(t); return sharedCat }
func sharedIndex(t *testing.T) *knowledge.Index         { loadShared(t); return sharedIx }
