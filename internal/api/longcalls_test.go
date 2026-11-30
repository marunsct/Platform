// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/keycloak/keycloaktest"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// writeTimeout stands for the 30 s of maturad's listeners (cmd/maturad/serve.go).
const writeTimeout = time.Second

// serveBriefly serves h as maturad does, with short timeouts.
func serveBriefly(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = writeTimeout, writeTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// slowKey is a key service that takes its time.
type slowKey struct {
	secrets.Wrapper
	delay *atomic.Int64
}

func (k slowKey) Wrap(ctx context.Context, key, aad []byte) ([]byte, error) {
	time.Sleep(time.Duration(k.delay.Load()))
	return k.Wrapper.Wrap(ctx, key, aad)
}

// TestLongCallsOutliveTheWriteTimeout: an import and a rewrap that take longer than the server's write timeout still
// answer with what they did, and their statements may take longer than an ordinary request's (technical
// specification §2).
func TestLongCallsOutliveTheWriteTimeout(t *testing.T) {
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(context.Background(), urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	fake := keycloaktest.New(t)
	var delay atomic.Int64
	target, _ := url.Parse(fake.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Duration(delay.Load()))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(slow.Close)
	kc, err := keycloak.New(keycloak.Config{BaseURL: slow.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	var logs io.Writer = io.Discard
	if os.Getenv("MATURA_TEST_LOG") != "" {
		logs = os.Stderr
	}
	kek := func(b byte) *secrets.Local {
		k, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	st := store.New(pool)
	st.SetDatabaseLimits(250*time.Millisecond, time.Second)
	serve := func(keys *secrets.Ring) *httptest.Server {
		server := api.New(st, api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(logs, nil)))
		server.SetKeycloak(kc, "https://id.example.test/realms/matura")
		server.SetOutbound(allowing(t, "*.test"))
		return serveBriefly(t, server.Handler())
	}
	old := kek(7)
	srv := serve(secrets.NewRing(old))
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	for _, name := range []string{"a", "b", "c", "d"} {
		op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/webhooks",
			map[string]any{"url": "https://" + name + ".example.test/hook"})
	}

	// a database that takes longer over a new person than a statement of an ordinary request may
	su, err := pgx.Connect(context.Background(), urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	defer su.Close(context.Background())
	for _, q := range []string{
		`CREATE FUNCTION test_slow() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(0.4); RETURN NEW; END'`,
		`CREATE TRIGGER slow BEFORE INSERT ON app_user FOR EACH ROW EXECUTE FUNCTION test_slow()`,
	} {
		if _, err := su.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := (client{t: t, srv: srv, user: ids.New()}).do("GET", "/v1/me", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("an ordinary request over the statement limit: %d %v", code, out)
	}

	delay.Store(int64(200 * time.Millisecond))
	var people []any
	for i := range 4 {
		people = append(people, map[string]any{"email": "p" + strconv.Itoa(i) + "@acme.test"})
	}
	start := time.Now()
	out := op.must(http.StatusOK, "POST", "/admin/v1/users:import", map[string]any{"users": people})
	if took := time.Since(start); took < 2*writeTimeout || out["created"] != 4.0 || out["failed"] != 0.0 {
		t.Fatalf("import after %v: %v", took, out)
	}

	var keyDelay atomic.Int64
	keyDelay.Store(int64(500 * time.Millisecond))
	rotated := serve(secrets.NewRing(slowKey{kek(9), &keyDelay}, old))
	start = time.Now()
	res := client{t: t, srv: rotated, user: op.user, op: true}.must(http.StatusOK, "POST", "/admin/v1/keys:rewrap", nil)
	if took := time.Since(start); took < 2*writeTimeout || res["rewrapped"].(float64) < 4 {
		t.Fatalf("rewrap after %v: %v", took, res)
	}
}

// TestSCIMBulkAnswersInTime: a bulk request stops starting operations when its time is up and answers for every one,
// so the identity provider knows which to send again (technical specification §19.6).
func TestSCIMBulkAnswersInTime(t *testing.T) {
	pool := testdb.New(t)
	fake := keycloaktest.New(t)
	var delay atomic.Int64
	target, _ := url.Parse(fake.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Duration(delay.Load()))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(slow.Close)
	kc, err := keycloak.New(keycloak.Config{BaseURL: slow.URL, Realm: keycloaktest.Realm,
		ClientID: keycloaktest.ClientID, ClientSecret: keycloaktest.ClientSecret})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	dns := &fakeDNS{txt: map[string][]string{}}
	server := api.New(store.New(pool), api.DevAuthenticator{}, keys, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.SetKeycloak(kc, "https://id.example.test/realms/matura")
	server.SetResolver(dns)
	srv := serveBriefly(t, server.Handler())
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	verifyDomain(t, owner, dns, tid, "acme.test")
	tok := owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/scim/tokens", map[string]any{"name": "idp"})
	scim := scimClient{t: t, base: tok["scim_base_url"].(string), token: tok["token"].(string)}

	if b := scim.must(http.StatusOK, "GET", "/ServiceProviderConfig", nil)["bulk"].(map[string]any); b["maxOperations"] != 100.0 {
		t.Fatalf("advertised: %v", b)
	}
	const bulkURN = "urn:ietf:params:scim:api:messages:2.0:BulkRequest"
	var ops []any
	for i := range 101 {
		ops = append(ops, map[string]any{"method": "DELETE", "path": "/Users/" + strconv.Itoa(i)})
	}
	scim.must(http.StatusRequestEntityTooLarge, "POST", "/Bulk", map[string]any{"schemas": []string{bulkURN}, "Operations": ops})

	const sent = 10
	ops = nil
	for i := range sent {
		email := "u" + strconv.Itoa(i) + "@acme.test"
		ops = append(ops, map[string]any{"method": "POST", "path": "/Users", "bulkId": "b" + strconv.Itoa(i),
			"data": map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:User"}, "userName": email,
				"emails": []any{map[string]any{"value": email, "primary": true}}, "active": true}})
	}
	delay.Store(int64(200 * time.Millisecond)) // each creation asks Keycloak more than once
	defer api.SetSCIMBulkBudget(1500 * time.Millisecond)()
	start := time.Now()
	out := scim.must(http.StatusOK, "POST", "/Bulk", map[string]any{"schemas": []string{bulkURN}, "failOnErrors": 1,
		"Operations": ops})
	took := time.Since(start)
	delay.Store(0)
	results := out["Operations"].([]any)
	done := 0
	for i, r := range results {
		r := r.(map[string]any)
		switch r["status"] {
		case "201":
			if i != done {
				t.Fatalf("operation %d ran after one that was not started: %v", i, results)
			}
			done++
		case "503":
			detail, _ := r["response"].(map[string]any)["detail"].(string)
			if r["bulkId"] != "b"+strconv.Itoa(i) || r["method"] != "POST" || !strings.Contains(detail, "not started") {
				t.Fatalf("operation %d: %v", i, r)
			}
		default:
			t.Fatalf("operation %d: %v", i, r)
		}
	}
	// failOnErrors does not cut the list short: what was not started is not a failure of the operation
	if len(results) != sent || done == 0 || done == sent || took < writeTimeout {
		t.Fatalf("after %v: %d results, %d done: %v", took, len(results), done, results)
	}
	if n := scim.must(http.StatusOK, "GET", "/Users", nil)["totalResults"]; n != float64(done) {
		t.Fatalf("%v users, want the %d reported as created", n, done)
	}
}
