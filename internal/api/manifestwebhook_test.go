// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// hookManifest is a manifest that declares where the app's events go and how it joins Matura.
func hookManifest(url string) map[string]any {
	m := map[string]any{
		"slug": "hooked", "name": "Hooked",
		"auth":         map[string]any{"redirect_uris": []string{"http://localhost:9100/cb"}, "public_client": true},
		"roles":        []map[string]any{{"name": "user", "permissions": []string{"note.read"}}},
		"default_role": "user",
		"integration":  map[string]any{"profile": "oidc"},
	}
	if url != "" {
		m["events"] = map[string]any{"webhook_url": url}
	}
	return m
}

func webhooksOf(op client, slug string) []any {
	return op.must(http.StatusOK, "GET", "/admin/v1/apps/"+slug+"/webhooks", nil)["items"].([]any)
}

// TestManifestMakesTheWebhookEndpoint: applying makes it and tells its secret once; applying again changes nothing; a
// new address changes the endpoint in place; leaving the address out deletes nothing; rotation still works.
func TestManifestMakesTheWebhookEndpoint(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	const first, second = "https://hooked.example.test/events", "https://hooked.example.test/v2/events"

	// the dry run says what would happen, makes nothing, tells no secret
	dry := op.must(http.StatusOK, "PUT", "/admin/v1/apps/hooked?dry_run=true", hookManifest(first))
	hook := dry["webhook"].(map[string]any)
	if hook["state"] != "created" || hook["url"] != first || hook["secret"] != nil || hook["id"] != nil {
		t.Fatalf("dry run of a new app: %v", hook)
	}
	var effects []string
	for _, c := range dry["changes"].([]any) {
		m := c.(map[string]any)
		if e, _ := m["effect"].(string); e != "" {
			effects = append(effects, m["path"].(string)+":"+e)
		}
	}
	if strings.Join(effects, " ") != "events.webhook_url:webhook integration.profile:integration" {
		t.Fatalf("the preview marks %v", effects)
	}
	if n := len(webhooksOf(op, "hooked")); n != 0 {
		t.Fatalf("%d endpoints", n)
	}

	// the apply makes the endpoint and tells the secret, in a response that is not kept
	body, _ := json.Marshal(hookManifest(first))
	req, _ := http.NewRequest("PUT", srv.URL+"/admin/v1/apps/hooked", bytes.NewReader(body))
	req.Header.Set("X-Matura-Dev-User", op.user.String())
	req.Header.Set("X-Matura-Dev-Email", "op@example.test")
	req.Header.Set("X-Matura-Dev-Operator", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	code, hdr := res.StatusCode, res.Header
	if code != http.StatusOK || !strings.Contains(hdr.Get("Cache-Control"), "no-store") {
		t.Fatalf("apply: %d %v %s", code, hdr, raw)
	}
	var applied map[string]any
	_ = json.Unmarshal(raw, &applied)
	hook = applied["webhook"].(map[string]any)
	secret, _ := hook["secret"].(string)
	if hook["state"] != "created" || !strings.HasPrefix(secret, "whsec_") || hook["url"] != first {
		t.Fatalf("apply: %v", hook)
	}
	list := webhooksOf(op, "hooked")
	if len(list) != 1 || list[0].(map[string]any)["url"] != first || list[0].(map[string]any)["id"] != hook["id"] ||
		list[0].(map[string]any)["secret"] != nil {
		t.Fatalf("endpoints: %v", list)
	}

	// again: no change, no secret, still one endpoint
	again := op.must(http.StatusOK, "PUT", "/admin/v1/apps/hooked", hookManifest(first))
	if h := again["webhook"].(map[string]any); again["changed"] != false || h["state"] != "unchanged" || h["secret"] != nil || h["id"] != hook["id"] {
		t.Fatalf("again: %v", again)
	}
	if len(webhooksOf(op, "hooked")) != 1 {
		t.Fatal("applying again made another endpoint")
	}

	// a new address: the same endpoint, the same secret, and the preview says so
	dry = op.must(http.StatusOK, "PUT", "/admin/v1/apps/hooked?dry_run=true", hookManifest(second))
	if h := dry["webhook"].(map[string]any); h["state"] != "updated" || h["previous_url"] != first || h["url"] != second {
		t.Fatalf("dry run of a change: %v", h)
	}
	if webhooksOf(op, "hooked")[0].(map[string]any)["url"] != first {
		t.Fatal("a dry run changed the endpoint")
	}
	changed := op.must(http.StatusOK, "PUT", "/admin/v1/apps/hooked", hookManifest(second))
	if h := changed["webhook"].(map[string]any); h["state"] != "updated" || h["id"] != hook["id"] || h["secret"] != nil {
		t.Fatalf("change: %v", h)
	}
	list = webhooksOf(op, "hooked")
	if len(list) != 1 || list[0].(map[string]any)["url"] != second || list[0].(map[string]any)["id"] != hook["id"] {
		t.Fatalf("endpoints after a change: %v", list)
	}

	// leaving the address out deletes nothing, and the preview and the apply say so once
	for _, path := range []string{"/admin/v1/apps/hooked?dry_run=true", "/admin/v1/apps/hooked"} {
		out := op.must(http.StatusOK, "PUT", path, hookManifest(""))
		if h := out["webhook"].(map[string]any); h["state"] != "kept" || h["id"] != hook["id"] || h["detail"] == "" {
			t.Fatalf("%s: %v", path, h)
		}
	}
	if len(webhooksOf(op, "hooked")) != 1 {
		t.Fatal("leaving the address out deleted the endpoint")
	}
	if out := op.must(http.StatusOK, "PUT", "/admin/v1/apps/hooked", hookManifest("")); out["webhook"] != nil {
		t.Fatalf("a manifest that never names an address after that one says nothing: %v", out["webhook"])
	}

	// the secret is rotated the way it always was, and shown once again
	rot := op.must(http.StatusOK, "POST", "/admin/v1/apps/hooked/webhooks/"+hook["id"].(string)+":rotate-secret", map[string]any{})
	if s, _ := rot["secret"].(string); !strings.HasPrefix(s, "whsec_") || s == secret {
		t.Fatalf("rotation: %v", rot)
	}

	// the audit log names the endpoint and the manifest as the source, and never a secret
	audit, _ := json.Marshal(op.must(http.StatusOK, "GET", "/admin/v1/audit?action=app.webhook.", nil))
	if !strings.Contains(string(audit), `"source":"manifest"`) || !strings.Contains(string(audit), "app.webhook.created") ||
		!strings.Contains(string(audit), "app.webhook.updated") || strings.Contains(string(audit), secret) {
		t.Fatalf("audit: %s", audit)
	}
}

// TestManifestWebhookRefusals: an address the endpoint rules refuse, or a profile that is not one, is a 422 on the dry
// run and on the apply, and nothing is stored.
func TestManifestWebhookRefusals(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	for name, mutate := range map[string]func(m map[string]any){
		"http address": func(m map[string]any) { m["events"] = map[string]any{"webhook_url": "http://hooked.example.test/e"} },
		"credentials": func(m map[string]any) {
			m["events"] = map[string]any{"webhook_url": "https://a:b@hooked.example.test/e"}
		},
		"unknown profile": func(m map[string]any) { m["integration"] = map[string]any{"profile": "proxy"} },
		"unknown field":   func(m map[string]any) { m["integration"] = map[string]any{"profile": "oidc", "level": 2} },
	} {
		m := hookManifest("")
		mutate(m)
		for _, path := range []string{"/admin/v1/apps/hooked?dry_run=true", "/admin/v1/apps/hooked"} {
			code, _ := op.do("PUT", path, m)
			if code != http.StatusUnprocessableEntity && !(name == "unknown field" && code == http.StatusBadRequest) {
				t.Errorf("%s %s: status %d", name, path, code)
			}
		}
	}
	if n := len(webhooksOf(op, "hooked")); n != 0 {
		t.Fatalf("%d endpoints", n)
	}
}

// TestOrganisationSeesTheDeclaredProfile: the organisation's page of an app says what the app declares, in words, and
// the isolation level is not changed by it.
func TestOrganisationSeesTheDeclaredProfile(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/hooked", hookManifest(""))
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/hooked", nil)
	data := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/hooked/data", nil)
	in, _ := data["integration"].(map[string]any)
	if in["profile"] != "oidc" || in["door_only"] != true || !strings.Contains(in["caveat"].(string), "door only") ||
		in["line"] == "" || in["needs"] == "" {
		t.Fatalf("integration: %v", data)
	}
	if iso, _ := data["isolation"].(map[string]any); iso != nil && iso["level"] != "not_declared" && iso["level"] != "door_only" {
		t.Fatalf("a declared profile changed the isolation level: %v", iso)
	}
	// an app that declares none shows none
	plain := hookManifest("")
	delete(plain, "integration")
	plain["slug"], plain["name"] = "plain", "Plain"
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/plain", plain)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/plain", nil)
	if d := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/apps/plain/data", nil); d["integration"] != nil {
		t.Fatalf("an undeclared profile is shown: %v", d)
	}
}
