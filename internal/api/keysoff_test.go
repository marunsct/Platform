// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// TestTurningTenantKeysOff: MATURA_TENANT_KEYS=off stops new use of tenant keys but everything sealed while they
// were on still opens, app data keys included (technical specification §9.2).
func TestTurningTenantKeysOff(t *testing.T) {
	srv, _, _, pool := setupKeys(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	notes := appClient{t: t, srv: srv, clientID: "notes", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	code, dk := notes.post("/v1/apps/notes/tenants/"+aid+"/data-keys", nil)
	if code != http.StatusCreated {
		t.Fatalf("data key: %d %v", code, dk)
	}
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/audit/sinks", map[string]any{"url": "https://siem.example.test/hook"})
	var sinkID string
	var sealed []byte
	asOperator(t, pool, `SELECT id::text, secret FROM audit_sink WHERE tenant_id = $1`, []any{aid}, &sinkID, &sealed)

	// the same installation, restarted with tenant keys off
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ring := secrets.NewRing(local)
	offStore := store.New(pool)
	server := api.New(offStore, api.DevAuthenticator{}, ring, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.OpenTenantKeys(ring, nil)
	off := httptest.NewServer(server.Handler())
	t.Cleanup(off.Close)
	notes.srv, alice.srv = off, off

	if _, err := ring.Open(sealed, "audit_sink:"+sinkID); err != nil {
		t.Fatalf("a secret sealed while tenant keys were on: %v", err)
	}
	if code, out := notes.post("/v1/apps/notes/tenants/"+aid+"/data-keys:unwrap", map[string]any{"wrapped": dk["wrapped"]}); code != http.StatusOK || out["plaintext"] != dk["plaintext"] {
		t.Fatalf("unwrap: %d %v", code, out)
	}
	// every key operation answers 501 with that one document, and does none of its work
	keys := func() (state string) {
		asOperator(t, pool, `SELECT coalesce((SELECT string_agg(version || ' ' || status || ' ' || sealed_by || ' ' ||
				md5(coalesce(wrapped, ''::bytea)), ';' ORDER BY version) FROM tenant_key WHERE tenant_id = $1), '') || '|' ||
			(SELECT count(*) FROM tenant_key_provider WHERE tenant_id = $1)`, []any{aid}, &state)
		return state
	}
	before := keys()
	for _, c := range []struct {
		method, path, body string
		app                bool
	}{
		{"GET", "/v1/tenants/" + aid + "/keys", "", false},
		{"POST", "/v1/tenants/" + aid + "/keys:rotate", "", false},
		{"PUT", "/v1/tenants/" + aid + "/keys/provider", `{"provider":"transit","config":{"name":"mine"}}`, false},
		{"DELETE", "/v1/tenants/" + aid + "/keys/provider", "", false},
		{"POST", "/v1/apps/notes/tenants/" + aid + "/data-keys", "", true},
	} {
		req, _ := http.NewRequest(c.method, off.URL+c.path, strings.NewReader(c.body))
		if c.app {
			req.SetBasicAuth(notes.clientID, notes.pass)
		} else {
			req.Header.Set("X-Matura-Dev-User", alice.user.String())
			req.Header.Set("X-Matura-Dev-Email", emailOf(alice))
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var doc map[string]any
		if res.StatusCode != http.StatusNotImplemented || json.Unmarshal(body, &doc) != nil ||
			doc["type"] != "https://matura.dev/problems/tenant-keys-off" || doc["plaintext"] != nil {
			t.Errorf("%s %s with tenant keys off: %d %s", c.method, c.path, res.StatusCode, body)
		}
	}
	if after := keys(); after != before {
		t.Fatalf("the tenant's keys changed: %s, then %s", before, after)
	}
	// and the store refuses on its own, whoever calls it
	tid, tk := uuid.MustParse(aid), offStore.TenantKeys()
	owner := store.Scope{UserID: alice.user}
	_, rotate := tk.Rotate(context.Background(), owner, tid)
	_, dataKey := tk.NewDataKey(context.Background(), store.App{ID: ids.New()}, tid)
	for what, err := range map[string]error{"rotate": rotate, "new data key": dataKey,
		"set provider":   tk.SetProvider(context.Background(), owner, tid, "transit", "x", nil),
		"clear provider": tk.ClearProvider(context.Background(), owner, tid)} {
		if !errors.Is(err, store.ErrTenantKeysOff) {
			t.Errorf("%s: %v", what, err)
		}
	}
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/audit/sinks", map[string]any{"url": "https://other.example.test/hook"})
	var fresh []byte
	asOperator(t, pool, `SELECT secret FROM audit_sink WHERE tenant_id = $1 AND id <> $2`, []any{aid, sinkID}, &fresh)
	if _, _, byTenant := store.TenantOf(fresh); byTenant {
		t.Fatal("a new secret was sealed under the tenant key")
	}
}
