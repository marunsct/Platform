// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

// ssoOrg is an organisation that may connect its identity provider, and the request that does.
func ssoOrg(t *testing.T, alice client, dns *fakeDNS, imports func(map[string]string)) (base string, body map[string]any) {
	t.Helper()
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	verifyDomain(t, alice, dns, tid, "acme.test")
	imports(map[string]string{"issuer": "https://login.acme.test/", "tokenUrl": "https://login.acme.test/token",
		"jwksUrl": "https://login.acme.test/jwks"})
	return "/v1/tenants/" + tid + "/sso", map[string]any{"protocol": "oidc", "discovery_url": "https://login.acme.test/",
		"client_id": "matura", "client_secret": "s3cret-value"}
}

// TestTwoSSOConnectionsAtOnce: of two requests that connect the same organisation at once, one connects it and the
// other is told so; the identity provider at Keycloak is the connected one's. The two meet for certain: Keycloak
// answers neither's discovery until both have asked, which is after both saw that nothing is connected.
func TestTwoSSOConnectionsAtOnce(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	base, body := ssoOrg(t, alice, dns, func(m map[string]string) {
		fake.Lock()
		fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = m
		fake.Unlock()
	})
	var both sync.WaitGroup
	both.Add(2)
	keycloak := fake.Config.Handler
	fake.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/import-config") {
			both.Done()
			both.Wait()
		}
		keycloak.ServeHTTP(w, r)
	})
	codes := make(chan int, 2)
	for range 2 {
		go func() { code, _ := alice.do("POST", base, body); codes <- code }()
	}
	a, b := <-codes, <-codes
	if min(a, b) != http.StatusCreated || max(a, b) != http.StatusConflict {
		t.Fatalf("answers %d and %d, want one 201 and one 409", a, b)
	}
	alice.must(http.StatusOK, "GET", base, nil)
	fake.Lock()
	defer fake.Unlock()
	if fake.IdPs["t-acme"] == nil || len(fake.Mappers["t-acme"]) != 3 {
		t.Fatalf("the connected identity provider at Keycloak: %v, %d mappers", fake.IdPs["t-acme"], len(fake.Mappers["t-acme"]))
	}
}

// TestSSOConnectionAfterAnInterruptedOne: an identity provider left at Keycloak by a request that never finished does
// not keep an owner from connecting.
func TestSSOConnectionAfterAnInterruptedOne(t *testing.T) {
	srv, fake, dns := setupIdentity(t)
	alice := client{t: t, srv: srv, user: ids.New()}
	base, body := ssoOrg(t, alice, dns, func(m map[string]string) {
		fake.Lock()
		fake.Imports["https://login.acme.test/.well-known/openid-configuration"] = m
		fake.IdPs["t-acme"] = map[string]any{"alias": "t-acme", "config": map[string]any{"clientId": "old"}}
		fake.Unlock()
	})
	alice.must(http.StatusCreated, "POST", base, body)
	fake.Lock()
	defer fake.Unlock()
	if cfg := fake.IdPs["t-acme"]["config"].(map[string]any); cfg["clientId"] != "matura" || len(fake.Mappers["t-acme"]) != 3 {
		t.Fatalf("keycloak: %v, %d mappers", cfg, len(fake.Mappers["t-acme"]))
	}
}

// failingDNS answers every lookup as Go's resolver does when a server refuses it.
type failingDNS struct{ err net.DNSError }

func (d failingDNS) LookupTXT(context.Context, string) ([]string, error) { return nil, &d.err }

// TestDomainCheckSaysWhatFailed: a failed lookup is told by its kind, without the resolver that was asked.
func TestDomainCheckSaysWhatFailed(t *testing.T) {
	for want, e := range map[string]net.DNSError{
		"no such name":                {Err: "no such host", IsNotFound: true},
		"timed out":                   {Err: "i/o timeout", IsTimeout: true},
		"the resolver did not answer": {Err: "server misbehaving", IsTemporary: true},
	} {
		e.Server = "10.96.0.10:53"
		srv, _, _, _ := setupPool(t, func(s *api.Server) { s.SetResolver(failingDNS{e}) })
		alice := client{t: t, srv: srv, user: ids.New()}
		tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
		alice.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/domains", map[string]any{"domain": "acme.test"})
		detail := alice.must(http.StatusUnprocessableEntity, "POST", "/v1/tenants/"+tid+"/domains/acme.test:verify", nil)["detail"].(string)
		stored := alice.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/domains", nil)["items"].([]any)[0].(map[string]any)["last_error"]
		if !strings.HasSuffix(detail, ": "+want) || stored != detail || strings.Contains(detail, "10.96") {
			t.Errorf("%s: %q, stored %q", want, detail, stored)
		}
	}
}

// TestSignupLinkTakesItsPeople: a link lets as many people join in a row as it has uses, and one person who repeats
// the call holds nobody else back.
func TestSignupLinkTakesItsPeople(t *testing.T) {
	srv := setup(t)
	o := newSignupOrg(t, srv)
	join := func(c client, code string) (int, map[string]any) {
		return c.do("POST", "/v1/signup:join", map[string]any{"code": code})
	}
	crowd := o.link(o.owner, map[string]any{"label": "Everyone", "max_uses": 100})
	if crowd["joins_per_hour"] != 100.0 {
		t.Errorf("a new link's joins_per_hour: %v", crowd["joins_per_hour"])
	}
	for i := range 100 {
		if got, out := join(client{t: t, srv: srv, user: ids.New()}, codeOf(t, crowd)); got != http.StatusOK {
			t.Fatalf("person %d: %d %v", i+1, got, out)
		}
	}

	pair := codeOf(t, o.link(o.owner, map[string]any{"label": "Two", "max_uses": 2}))
	eager, other := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	statuses := map[int]int{}
	for range 30 {
		got, _ := join(eager, pair)
		statuses[got]++
	}
	if statuses[http.StatusOK] != 11 || statuses[http.StatusTooManyRequests] != 19 { // the join and ten repeats
		t.Errorf("one person's 30 calls: %v", statuses)
	}
	if got, out := join(other, pair); got != http.StatusOK {
		t.Errorf("the other person: %d %v", got, out)
	}
	for _, it := range o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)["items"].([]any) {
		if it := it.(map[string]any); it["joins_per_hour"] != max(30.0, it["max_uses"].(float64)) {
			t.Errorf("%v: joins_per_hour %v of %v uses", it["label"], it["joins_per_hour"], it["max_uses"])
		}
	}
}

// TestRequestBodies: a body over the limit is 413 and names the limit, more than one JSON value is 400, and an import
// takes more than other calls, with an Idempotency-Key too.
func TestRequestBodies(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	post := func(path, key, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Matura-Dev-User", op.user.String())
		req.Header.Set("X-Matura-Dev-Operator", "true")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		buf := make([]byte, 4096)
		n, _ := res.Body.Read(buf)
		return res.StatusCode, string(buf[:n])
	}
	long := func(n int) string { return `{"slug":"acme","name":"` + strings.Repeat("x", n) + `"}` }
	for _, key := range []string{"", "k1"} {
		if code, out := post("/v1/tenants", key, long(1_100_000)); code != http.StatusRequestEntityTooLarge ||
			!strings.Contains(out, "problem:too-large") || !strings.Contains(out, "1 MiB") {
			t.Errorf("1.1 MB, key %q: %d %s", key, code, out)
		}
	}
	for _, more := range []string{`{}`, `}`, `x`} {
		if code, out := post("/v1/tenants", "", `{"slug":"acme","name":"Acme"}`+more); code != http.StatusBadRequest {
			t.Errorf("trailing %q: %d %s", more, code, out)
		}
	}
	if code, out := post("/v1/tenants", "", `{"slug":"acme","name":"Acme"}`+" \r\n\t"); code != http.StatusCreated {
		t.Errorf("trailing white space: %d %s", code, out)
	}

	// people without an address are answered one by one, without a call to Keycloak
	srv, _, _ = setupIdentity(t)
	people := func(n int) string {
		return `{"users":[` + strings.Repeat(`{"email":"","external_id":"`+strings.Repeat("x", 9_900)+`"},`, n-1) + `{"email":""}]}`
	}
	for key, want := range map[string]int{"": http.StatusOK, "k2": http.StatusOK} {
		if code, out := post("/admin/v1/users:import", key, people(400)); code != want {
			t.Errorf("a 4 MB import, key %q: %d %.300s", key, code, out)
		}
	}
	for _, key := range []string{"", "k3"} {
		if code, out := post("/admin/v1/users:import", key, people(900)); code != http.StatusRequestEntityTooLarge ||
			!strings.Contains(out, "8 MiB") {
			t.Errorf("a 9 MB import, key %q: %d %.300s", key, code, out)
		}
	}
}
