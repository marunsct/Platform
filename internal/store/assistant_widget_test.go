// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// TestAssistantWidgetUpdate (docs/review/2026-11-30-assistant-ux.md §12.3): a task form's state is written into its
// own widget, sealed again under the same id; only the person's own widget, of the same type, and no update is lost
// when two run at once.
func TestAssistantWidgetUpdate(t *testing.T) {
	k := newKeyed(t)
	c := newConversation(t, k, k.a, k.owner, "")
	formID, userMsg := uuid.New(), uuid.New()
	if _, err := k.st.AppendAssistantMessages(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, assistantKeep, "",
		[]store.NewAssistantMessage{
			{Role: store.AssistantRoleUser, ID: userMsg, Content: "Invite someone", Origin: store.AssistantOriginTyped},
			{Role: store.AssistantRoleWidget, ID: formID, Widget: json.RawMessage(`{"type":"form","state":"open","n":0,"label":"canary-form"}`)},
		}); err != nil {
		t.Fatal(err)
	}
	sealed := func() []byte {
		var raw []byte
		if err := operatorRow(k.pool, `SELECT content_sealed FROM assistant_message WHERE id = '`+formID.String()+`'`, &raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := sealed()
	type form struct {
		Type  string `json:"type"`
		State string `json:"state"`
		N     int    `json:"n"`
		Label string `json:"label"`
	}
	bump := func(old json.RawMessage) (json.RawMessage, error) {
		var f form
		if err := json.Unmarshal(old, &f); err != nil {
			return nil, err
		}
		f.N++
		f.State = "proposed"
		return json.Marshal(f)
	}
	got, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, formID, bump)
	if err != nil || !bytes.Contains(got, []byte(`"state":"proposed"`)) {
		t.Fatalf("update: %s %v", got, err)
	}
	after := sealed()
	if bytes.Equal(before, after) || bytes.Contains(after, []byte("canary-form")) || after[0] != secrets.TenantVersion {
		t.Fatal("the widget was not sealed again under the tenant key")
	}
	th, err := k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID)
	if err != nil || !bytes.Contains(th.Messages[1].Widget, []byte(`"n":1`)) {
		t.Fatalf("read back: %s %v", th.Messages[1].Widget, err)
	}

	// only the person's own widget, in that conversation
	other := user(t, k.st, "x@acme.test")
	if _, err := k.st.AddMember(ctx, store.Scope{UserID: k.owner}, k.a, other, "admin"); err != nil {
		t.Fatal(err)
	}
	for name, try := range map[string]func() error{
		"another member": func() error {
			_, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, other, c.ID, formID, bump)
			return err
		},
		"another organisation": func() error {
			_, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.b, k.owner, c.ID, formID, bump)
			return err
		},
		"another conversation": func() error {
			_, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, k.owner, uuid.New(), formID, bump)
			return err
		},
		"not a widget": func() error {
			_, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, userMsg, bump)
			return err
		},
	} {
		if err := try(); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a widget keeps its type, and an error of change writes nothing
	if _, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, formID,
		func(json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`{"type":"ask"}`), nil }); !errors.As(err, new(*store.InvalidError)) {
		t.Errorf("type change: %v", err)
	}
	closed := errors.New("closed")
	if _, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, formID,
		func(json.RawMessage) (json.RawMessage, error) { return nil, closed }); !errors.Is(err, closed) {
		t.Errorf("change's error: %v", err)
	}
	if !bytes.Equal(sealed(), after) {
		t.Error("a refused change was written")
	}

	// at once: every update that succeeds is kept
	const n = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 1 // the first bump
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := k.st.UpdateAssistantWidget(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID, formID, bump)
			switch {
			case err == nil:
				mu.Lock()
				ok++
				mu.Unlock()
			case !errors.Is(err, store.ErrConflict):
				t.Errorf("concurrent update: %v", err)
			}
		}()
	}
	wg.Wait()
	th, err = k.st.AssistantThread(ctx, store.Scope{}, k.ring, k.a, k.owner, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	var f form
	if err := json.Unmarshal(th.Messages[1].Widget, &f); err != nil || f.N != ok {
		t.Fatalf("n = %d after %d successful updates (%v)", f.N, ok, err)
	}
}
