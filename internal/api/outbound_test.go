// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/marunsct/Platform/internal/audit"
	"github.com/marunsct/Platform/internal/ids"
)

// countingListener accepts and drops TCP connections, so a test sees whether anything dialled it.
func countingListener(t *testing.T) (port string, accepted *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted = new(atomic.Int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close()
		}
	}()
	_, port, _ = net.SplitHostPort(ln.Addr().String())
	return port, accepted
}

// TestAuditSinkCannotReachPrivateAddresses (S5): a sink on a loopback or link-local address is never dialled, and
// the tenant sees only that it was unreachable.
func TestAuditSinkCannotReachPrivateAddresses(t *testing.T) {
	srv, st, keys := setupFull(t)
	port, accepted := countingListener(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + aid + "/audit/sinks"
	for _, u := range []string{
		"https://127.0.0.1:" + port + "/hook",
		"https://localhost:" + port + "/hook",
		"https://[::ffff:127.0.0.1]:" + port + "/hook",
		"https://0.0.0.0:" + port + "/hook",
		"https://169.254.169.254/latest/meta-data/",
	} {
		alice.must(http.StatusCreated, "POST", base, map[string]any{"url": u, "backfill": true})
	}
	streamer := &audit.Streamer{Store: st, Keys: keys}
	if err := streamer.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := accepted.Load(); n != 0 {
		t.Fatalf("a private address was dialled %d times", n)
	}
	for _, it := range alice.must(http.StatusOK, "GET", base, nil)["items"].([]any) {
		s := it.(map[string]any)
		if s["last_error"] != "unreachable" || s["last_status"] != nil || s["status"] != "failing" {
			t.Errorf("%v: status %v, last_status %v, last_error %v", s["url"], s["status"], s["last_status"], s["last_error"])
		}
	}
}

// TestSSOURLsCannotReachPrivateAddresses (S5): Keycloak is not asked to read a discovery document or metadata from
// a private address, nor to keep endpoints on one.
func TestSSOURLsCannotReachPrivateAddresses(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	d := alice.must(http.StatusCreated, "POST", "/v1/tenants/"+aid+"/domains", map[string]any{"domain": "acme.test"})
	dns.set("_matura-challenge.acme.test", d["record_value"].(string))
	alice.must(http.StatusOK, "POST", "/v1/tenants/"+aid+"/domains/acme.test:verify", nil)

	for _, u := range []string{"https://127.0.0.1/", "https://169.254.169.254/", "https://[::1]/", "https://10.0.0.8/",
		"https://localhost/"} {
		// Keycloak would answer: only maturad's check can refuse it
		fake.Lock()
		fake.Imports[u+".well-known/openid-configuration"] = map[string]string{"issuer": u, "tokenUrl": u + "token"}
		fake.Unlock()
		alice.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants/"+aid+"/sso", map[string]any{"protocol": "oidc",
			"discovery_url": u, "client_id": "m", "client_secret": "s"})
	}
	// a public discovery document that points Keycloak's server-side calls inwards
	fake.Lock()
	fake.Imports["https://93.184.215.14/.well-known/openid-configuration"] = map[string]string{
		"issuer": "https://93.184.215.14/", "tokenUrl": "http://169.254.169.254/token"}
	fake.Unlock()
	alice.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants/"+aid+"/sso", map[string]any{"protocol": "oidc",
		"discovery_url": "https://93.184.215.14/", "client_id": "m", "client_secret": "s"})
	fake.Lock()
	defer fake.Unlock()
	if len(fake.IdPs) != 0 {
		t.Fatalf("identity providers created: %v", fake.IdPs)
	}
}
