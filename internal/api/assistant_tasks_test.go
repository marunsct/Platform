// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The task form routes (docs/review/2026-11-30-assistant-ux.md §5.3, §12.3): a form started from the panel, its
// submit and cancel, through the real middleware, store and API. No model is involved.

func TestAssistantTaskForms(t *testing.T) {
	e := newAssistantEnv(t)
	conv := e.conversation(e.owner)
	tasks := e.base() + "/conversations/" + conv + "/tasks"

	// a member is not offered a form, and an unknown task is not found
	mconv := e.conversation(e.member)
	e.member.must(http.StatusForbidden, "POST", e.base()+"/conversations/"+mconv+"/tasks", map[string]any{"task": "invite_member"})
	e.owner.must(http.StatusNotFound, "POST", tasks, map[string]any{"task": "make_coffee"})

	form := e.owner.must(http.StatusCreated, "POST", tasks, map[string]any{"task": "create_workspace"})
	fid := form["id"].(string)
	if form["type"] != "form" || form["state"] != "open" || form["origin"] != "person" {
		t.Fatalf("form = %v", form)
	}
	// stored in the conversation as a widget
	th := e.owner.must(http.StatusOK, "GET", e.base()+"/conversations/"+conv, nil)
	msgs := th["messages"].([]any)
	if w := msgs[len(msgs)-1].(map[string]any); w["role"] != "widget" || w["widget"].(map[string]any)["id"] != fid {
		t.Fatalf("last message %v", w)
	}

	// errors land at their fields
	code, body := e.owner.do("POST", tasks+"/"+fid+":submit", map[string]any{"values": map[string]any{"name": ""}})
	if code != http.StatusUnprocessableEntity || body["fields"].(map[string]any)["name"] == nil {
		t.Fatalf("empty name: %d %v", code, body)
	}
	// another person cannot submit it, even with the conversation's id
	e.member.must(http.StatusNotFound, "POST", tasks+"/"+fid+":submit", map[string]any{"values": map[string]any{"name": "X"}})

	res := e.owner.must(http.StatusCreated, "POST", tasks+"/"+fid+":submit", map[string]any{"values": map[string]any{"name": "Research"}})
	action := res["action"].(map[string]any)
	card := action["card"].(map[string]any)
	if action["state"] != "proposed" || card["form_id"] != fid || card["task"] != "create_workspace" ||
		res["form"].(map[string]any)["state"] != "proposed" {
		t.Fatalf("submit: %v", res)
	}
	names := func() string {
		var out []string
		for _, w := range e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/workspaces", nil)["items"].([]any) {
			out = append(out, w.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	if strings.Contains(names(), "Research") {
		t.Fatal("submitting a form made the change")
	}
	out := e.owner.must(http.StatusOK, "POST", e.base()+"/actions/"+action["id"].(string)+":confirm", nil)
	if out["status"] != float64(http.StatusCreated) || !strings.Contains(names(), "Research") {
		t.Fatalf("confirm: %v", out)
	}
	var next []string
	for _, n := range out["next"].([]any) {
		next = append(next, n.(map[string]any)["id"].(string))
	}
	if !slices.Equal(next, []string{"grant_app_role"}) {
		t.Errorf("next after the form's change: %v", next)
	}
	// its change made, the form is closed
	e.owner.must(http.StatusConflict, "POST", tasks+"/"+fid+":submit", map[string]any{"values": map[string]any{"name": "Again"}})
	e.owner.must(http.StatusConflict, "POST", tasks+"/"+fid+":cancel", nil)

	// an invitation: the request is the one the portal's dialog sends, and cancelling closes the form and its card
	inv := e.owner.must(http.StatusCreated, "POST", tasks, map[string]any{"task": "invite_member"})
	iid := inv["id"].(string)
	res = e.owner.must(http.StatusCreated, "POST", tasks+"/"+iid+":submit", map[string]any{"values": map[string]any{
		"email": "zoe@example.test", "tenant_role": "member"}})
	action = res["action"].(map[string]any)
	raw, _ := json.Marshal(action["card"].(map[string]any)["body"])
	if want := `{"app_roles":[],"email":"zoe@example.test","tenant_role":"member"}`; string(raw) != want {
		t.Errorf("the invitation's request\n got %s\nwant %s", raw, want)
	}
	cancelled := e.owner.must(http.StatusOK, "POST", tasks+"/"+iid+":cancel", nil)
	if cancelled["state"] != "cancelled" {
		t.Fatalf("cancel: %v", cancelled)
	}
	e.owner.must(http.StatusConflict, "POST", e.base()+"/actions/"+action["id"].(string)+":confirm", nil)
	e.owner.must(http.StatusConflict, "POST", tasks+"/"+iid+":submit", map[string]any{"values": map[string]any{
		"email": "zoe@example.test", "tenant_role": "member"}})
	for _, i := range e.owner.must(http.StatusOK, "GET", "/v1/tenants/"+e.tid+"/invitations", nil)["items"].([]any) {
		if i.(map[string]any)["email"] == "zoe@example.test" {
			t.Error("a cancelled form's invitation was sent")
		}
	}
	// no route of a form is reachable through the assistant's own dispatcher, and none is a model's
	e.owner.must(http.StatusNotFound, "POST", tasks+"/"+iid+":approve", nil)
}
