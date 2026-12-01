// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/audit"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// tenantHeaders records the Matura-Audit-Tenant header of each batch a receiver takes.
type tenantHeaders struct {
	mu   sync.Mutex
	seen []string
	next http.Handler
}

func (h *tenantHeaders) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.seen = append(h.seen, r.Header.Get("Matura-Audit-Tenant"))
	h.mu.Unlock()
	h.next.ServeHTTP(w, r)
}

// TestInstallationAuditSinks (E6): an operator streams the installation log to a destination of its own: operators'
// events arrive, signed and in order, tenants' events do not; a tenant's owner can neither see nor make one, and a
// tenant's destinations never get installation events.
func TestInstallationAuditSinks(t *testing.T) {
	srv, st, keys := setupFull(t)
	allowHTTPSinks(t)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	acme := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)

	installation := &sinkReceiver{}
	headers := &tenantHeaders{next: installation}
	instSrv := httptest.NewServer(headers)
	t.Cleanup(instSrv.Close)
	tenant := &sinkReceiver{}
	tenSrv := httptest.NewServer(tenant)
	t.Cleanup(tenSrv.Close)

	// not for a tenant's owner, and not under a tenant's path
	alice.must(http.StatusForbidden, "GET", "/admin/v1/audit/sinks", nil)
	alice.must(http.StatusForbidden, "POST", "/admin/v1/audit/sinks", map[string]any{"url": instSrv.URL})
	op.must(http.StatusUnprocessableEntity, "POST", "/admin/v1/audit/sinks", map[string]any{"url": "ftp://siem.test"})
	op.must(http.StatusUnprocessableEntity, "POST", "/admin/v1/audit/sinks", map[string]any{"url": instSrv.URL,
		"kind": "syslog"})
	made := op.must(http.StatusCreated, "POST", "/admin/v1/audit/sinks", map[string]any{"url": instSrv.URL,
		"backfill": true})
	if made["tenant_id"] != nil || made["secret"] == nil {
		t.Fatalf("made: %v", made)
	}
	installation.secret = []byte(made["secret"].(string))
	sid := made["id"].(string)
	ts := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/audit/sinks", map[string]any{"url": tenSrv.URL,
		"backfill": true})
	tenant.secret = []byte(ts["secret"].(string))
	if items := alice.must(http.StatusOK, "GET", "/v1/tenants/"+acme+"/audit/sinks", nil)["items"].([]any); len(items) != 1 ||
		items[0].(map[string]any)["id"] != ts["id"] {
		t.Fatalf("the tenant's destinations: %v", items)
	}
	alice.must(http.StatusNotFound, "DELETE", "/v1/tenants/"+acme+"/audit/sinks/"+sid, nil)
	items := op.must(http.StatusOK, "GET", "/admin/v1/audit/sinks", nil)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != sid || items[0].(map[string]any)["secret"] != nil {
		t.Fatalf("the installation's destinations: %v", items)
	}

	// an operator's action, which is in the installation log, and a tenant's own change, which is not
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice.must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/workspaces", map[string]any{"name": "Ops"})

	streamer := &audit.Streamer{Store: st, Keys: keys, Client: allowing(t, "127.0.0.1").Client(10 * time.Second)}
	for range 5 {
		if err := streamer.Round(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if installation.bad != 0 || tenant.bad != 0 || len(installation.got) == 0 || len(tenant.got) == 0 {
		t.Fatalf("installation got %d (%d bad), tenant got %d (%d bad)", len(installation.got), installation.bad,
			len(tenant.got), tenant.bad)
	}
	actions := map[string]bool{}
	for i, e := range installation.got {
		if e.TenantID != nil {
			t.Errorf("a tenant's event reached the installation's destination: %s %v", e.Action, e.TenantID)
		}
		if i > 0 && e.Seq != installation.got[i-1].Seq+1 {
			t.Errorf("out of order: %d after %d", e.Seq, installation.got[i-1].Seq)
		}
		actions[e.Action] = true
	}
	if !actions["audit.sink.created"] || !actions["app.manifest.updated"] || actions["workspace.created"] {
		t.Errorf("installation events received: %v", actions)
	}
	for _, e := range tenant.got {
		if e.TenantID == nil || e.TenantID.String() != acme {
			t.Errorf("the tenant's destination got %s of %v", e.Action, e.TenantID)
		}
	}
	for _, h := range headers.seen {
		if h != "" {
			t.Errorf("an installation batch named a tenant: %q", h)
		}
	}

	// changed and removed by operators, recorded in the installation log
	if out := op.must(http.StatusOK, "PATCH", "/admin/v1/audit/sinks/"+sid, map[string]any{"status": "disabled"}); out["status"] != "disabled" {
		t.Errorf("patch: %v", out)
	}
	op.must(http.StatusNotFound, "PATCH", "/admin/v1/audit/sinks/"+ts["id"].(string), map[string]any{"status": "disabled"})
	op.must(http.StatusNoContent, "DELETE", "/admin/v1/audit/sinks/"+sid, nil)
	op.must(http.StatusNotFound, "DELETE", "/admin/v1/audit/sinks/"+sid, nil)
	var got []string
	for _, e := range op.must(http.StatusOK, "GET", "/admin/v1/audit?tenant=installation&action=audit.sink.", nil)["items"].([]any) {
		got = append(got, e.(map[string]any)["action"].(string))
	}
	if strings.Join(got, " ") != "audit.sink.deleted audit.sink.updated audit.sink.created" {
		t.Errorf("recorded: %v", got)
	}
}

// TestInstallationAuditExport (E6): the installation log is exported as NDJSON, oldest first, with no tenant's events,
// and the export is recorded; it is for operators only.
func TestInstallationAuditExport(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	alice := client{t: t, srv: srv, user: ids.New()}
	alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	alice.must(http.StatusForbidden, "GET", "/admin/v1/audit/export", nil)

	req, _ := http.NewRequest("GET", srv.URL+"/admin/v1/audit/export", nil)
	req.Header.Set("X-Matura-Dev-User", op.user.String())
	req.Header.Set("X-Matura-Dev-Operator", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("export: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var events []store.AuditEvent
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		var e store.AuditEvent
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if len(events) < 2 {
		t.Fatalf("%d events", len(events))
	}
	for i, e := range events {
		if e.TenantID != nil {
			t.Errorf("a tenant's event in the installation export: %s", e.Action)
		}
		if i > 0 && e.PrevHash != events[i-1].Hash {
			t.Errorf("seq %d does not link to the one before", e.Seq)
		}
		if h, err := e.ComputeHash(); err != nil || h != e.Hash {
			t.Errorf("seq %d does not verify: %v", e.Seq, err)
		}
	}
	if items := op.must(http.StatusOK, "GET", "/admin/v1/audit?tenant=installation&action=audit.exported", nil)["items"].([]any); len(items) != 1 ||
		items[0].(map[string]any)["target"] != "installation/audit" {
		t.Errorf("the export was not recorded: %v", items)
	}
}
