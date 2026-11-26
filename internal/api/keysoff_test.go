// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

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
	server := api.New(store.New(pool), api.DevAuthenticator{}, ring, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	if code, _ := notes.post("/v1/apps/notes/tenants/"+aid+"/data-keys", nil); code != http.StatusNotImplemented {
		t.Fatalf("a new data key with tenant keys off: %d", code)
	}
	if code, _ := alice.do("POST", "/v1/tenants/"+aid+"/keys:rotate", nil); code != http.StatusNotImplemented {
		t.Fatalf("rotation with tenant keys off: %d", code)
	}
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/audit/sinks", map[string]any{"url": "https://other.example.test/hook"})
	var fresh []byte
	asOperator(t, pool, `SELECT secret FROM audit_sink WHERE tenant_id = $1 AND id <> $2`, []any{aid, sinkID}, &fresh)
	if _, _, byTenant := store.TenantOf(fresh); byTenant {
		t.Fatal("a new secret was sealed under the tenant key")
	}
}
