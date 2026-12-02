// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// limited is a server with the given limits behind a trusted proxy on this machine.
func limited(t *testing.T, l api.RateLimits, proxy bool) *httptest.Server {
	t.Helper()
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(testdb.New(t)), api.DevAuthenticator{}, secrets.NewRing(local),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if proxy {
		server.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")})
	}
	server.SetRateLimits(l)
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	return srv
}

// hit sends a GET as the client address from (through the proxy) with the Authorization header auth.
func hit(t *testing.T, url, from, auth string) (int, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if from != "" {
		req.Header.Set("X-Forwarded-For", from)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Error(err)
		return 0, nil
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode, res.Header
}

func basic(id, secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(id+":"+secret))
}

// slow refills so slowly that nothing comes back during a test.
func slow(burst int) ratelimit.Limit { return ratelimit.Limit{Rate: 0.001, Burst: burst} }

func TestPublicRoutesAreLimitedPerClientAddress(t *testing.T) {
	srv := limited(t, api.RateLimits{Public: slow(5)}, true)
	discover, preview := srv.URL+"/v1/sso/discover?email=a@example.test", srv.URL+"/invitations/preview?token=x"
	for i := range 5 {
		if code, _ := hit(t, discover, "203.0.113.1", ""); code != http.StatusOK {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	for _, url := range []string{discover, preview} { // one budget for both lookups
		code, h := hit(t, url, "203.0.113.1", "")
		if after, _ := strconv.Atoi(h.Get("Retry-After")); code != http.StatusTooManyRequests || after < 1 ||
			h.Get("Content-Type") != "application/problem+json" {
			t.Fatalf("%s: %d %v", url, code, h)
		}
	}
	if code, _ := hit(t, discover, "203.0.113.2", ""); code != http.StatusOK {
		t.Fatalf("another client: %d", code)
	}
	// what the client itself puts in front of the proxy's entry changes nothing
	if code, _ := hit(t, discover, "198.51.100.7, 203.0.113.1", ""); code != http.StatusTooManyRequests {
		t.Fatalf("a forged hop: %d", code)
	}
	// IPv6 clients are counted by their /64
	for i := range 5 {
		hit(t, discover, "2001:db8:1:2::"+strconv.Itoa(i+1), "")
	}
	if code, _ := hit(t, discover, "2001:db8:1:2:ffff::9", ""); code != http.StatusTooManyRequests {
		t.Fatalf("the same /64: %d", code)
	}
	if code, _ := hit(t, srv.URL+"/healthz/ready", "203.0.113.1", ""); code != http.StatusNoContent {
		t.Fatalf("probes are not limited: %d", code)
	}

	// without a trusted proxy, X-Forwarded-For does not buy a new budget
	direct := limited(t, api.RateLimits{Public: slow(2)}, false)
	url := direct.URL + "/v1/sso/discover?email=a@example.test"
	hit(t, url, "203.0.113.1", "")
	hit(t, url, "203.0.113.2", "")
	if code, _ := hit(t, url, "203.0.113.3", ""); code != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For: %d", code)
	}
}

func TestCredentialLimits(t *testing.T) {
	srv := limited(t, api.RateLimits{AuthFailures: slow(5), Apps: slow(40)}, true)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	app := op.must(http.StatusOK, "GET", "/v1/apps", nil)["items"].([]any)[0].(map[string]any)
	made := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/secrets", map[string]any{})
	good := basic(app["client_id"].(string), made["secret"].(string))
	url := srv.URL + "/v1/apps/devflow/changes"
	status := func(from, auth string) int { code, _ := hit(t, url, from, auth); return code }

	// working credentials never use up the failure budget, however many arrive at once
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if code := status("203.0.113.1", good); code != http.StatusOK {
				t.Errorf("a good secret: %d", code)
			}
		})
	}
	wg.Wait()
	for range 10 {
		if code := status("203.0.113.1", good); code != http.StatusOK {
			t.Fatalf("a good secret: %d", code)
		}
	}
	for i := range 5 {
		if code := status("203.0.113.1", basic("devflow", "guess"+strconv.Itoa(i))); code != http.StatusUnauthorized {
			t.Fatalf("guess %d: %d", i, code)
		}
	}
	code, h := hit(t, url, "203.0.113.1", basic("devflow", "guess-again"))
	if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Fatalf("after five failures: %d %v", code, h)
	}
	// an integration that was working keeps working from the same address; other addresses are unaffected
	if code := status("203.0.113.1", good); code != http.StatusOK {
		t.Fatalf("a known good secret beside a guesser: %d", code)
	}
	if code := status("203.0.113.2", basic("devflow", "guess")); code != http.StatusUnauthorized {
		t.Fatalf("another address: %d", code)
	}
	// one app's own limit (40 here; 15 used)
	for range 25 {
		if code := status("203.0.113.3", good); code != http.StatusOK {
			t.Fatalf("within the app's limit: %d", code)
		}
	}
	if code := status("203.0.113.4", good); code != http.StatusTooManyRequests {
		t.Fatalf("over the app's limit, from any address: %d", code)
	}

	// a burst of guesses at once gets no further than the budget
	var mu sync.Mutex
	got := map[int]int{}
	for i := range 40 {
		wg.Go(func() {
			code := status("203.0.113.9", basic("devflow", "burst"+strconv.Itoa(i)))
			mu.Lock()
			got[code]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if got[http.StatusUnauthorized] != 5 || got[http.StatusTooManyRequests] != 35 {
		t.Fatalf("40 guesses at once: %v", got)
	}
}

func TestSCIMLimits(t *testing.T) {
	// a provisioning run at the default limits, then a token over a small one
	defaults := api.RateLimits{AuthFailures: ratelimit.Limit{Rate: 1, Burst: 30}, SCIM: ratelimit.Limit{Rate: 50, Burst: 200}}
	for name, c := range map[string]struct {
		limits  api.RateLimits
		allowed int
	}{"defaults": {defaults, 200}, "small": {api.RateLimits{AuthFailures: slow(3), SCIM: slow(10)}, 10}} {
		srv := limited(t, c.limits, true)
		owner := client{t: t, srv: srv, user: ids.New()}
		tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
		token := owner.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/scim/tokens",
			map[string]any{"name": "idp"})["token"].(string)
		url := srv.URL + "/scim/v2/tenants/" + tid + "/Users"
		for i := range c.allowed {
			if code, _ := hit(t, url, "203.0.113.1", "Bearer "+token); code != http.StatusOK {
				t.Fatalf("%s: request %d: %d", name, i, code)
			}
		}
		if name != "small" {
			continue
		}
		code, h := hit(t, url, "203.0.113.1", "Bearer "+token)
		if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" || h.Get("Content-Type") != "application/scim+json" {
			t.Fatalf("over the token's limit: %d %v", code, h)
		}
		for i := range 3 {
			if code, _ := hit(t, url, "203.0.113.5", "Bearer scim_wrong"+uuid.NewString()); code != http.StatusUnauthorized {
				t.Fatalf("wrong token %d: %d", i, code)
			}
		}
		if code, h := hit(t, url, "203.0.113.5", "Bearer scim_wrong"); code != http.StatusTooManyRequests ||
			h.Get("Content-Type") != "application/scim+json" {
			t.Fatalf("after three wrong tokens: %d %v", code, h)
		}
	}
}

func TestSignedInRequestsAreLimitedPerPrincipal(t *testing.T) {
	srv := limited(t, api.RateLimits{Users: slow(5)}, true)
	ana, bo := ids.New(), ids.New()
	get := func(user uuid.UUID, path, from string) (int, http.Header) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Header.Set("X-Matura-Dev-User", user.String())
		req.Header.Set("X-Forwarded-For", from)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode, res.Header
	}
	for i := range 5 {
		if code, _ := get(ana, "/v1/me", "203.0.113.1"); code != http.StatusOK {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	// one budget for every route, from any address
	for _, path := range []string{"/v1/me", "/v1/tenants", "/admin/v1/stats"} {
		code, h := get(ana, path, "203.0.113.2")
		if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" ||
			h.Get("Content-Type") != "application/problem+json" {
			t.Fatalf("%s over the limit: %d %v", path, code, h)
		}
	}
	// someone else behind the same address has their own
	if code, _ := get(bo, "/v1/me", "203.0.113.1"); code != http.StatusOK {
		t.Fatalf("another person: %d", code)
	}
}

func TestInternalTokenFailuresAreLimited(t *testing.T) {
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(testdb.New(t)), api.DevAuthenticator{}, secrets.NewRing(local),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	server.EnableInternal(internalToken)
	server.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")})
	// every limit as small as it gets: none of them may hold Keycloak back
	server.SetRateLimits(api.RateLimits{Public: slow(1), AuthFailures: slow(3), Apps: slow(1), SCIM: slow(1), Users: slow(1)})
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	call := func(path, from, token string) (int, http.Header) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+path,
			strings.NewReader(`{"user_id":"`+ids.New().String()+`"}`))
		req.Header.Set("X-Forwarded-For", from)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return 0, nil
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		return res.StatusCode, res.Header
	}
	const mfa = "/internal/v1/mfa-policy"
	for i := range 3 {
		if code, _ := call(mfa, "203.0.113.1", "wrong"+strconv.Itoa(i)); code != http.StatusUnauthorized {
			t.Fatalf("wrong token %d: %d", i, code)
		}
	}
	for _, path := range []string{mfa, "/internal/v1/token-context", "/internal/v1/sso-login"} {
		code, h := call(path, "203.0.113.1", "wrong")
		if code != http.StatusTooManyRequests || h.Get("Retry-After") == "" ||
			h.Get("Content-Type") != "application/problem+json" {
			t.Fatalf("%s after three wrong tokens: %d %v", path, code, h)
		}
	}
	if code, _ := call(mfa, "203.0.113.2", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("another address: %d", code)
	}
	// the right token is never limited, not even from the address that was guessing, nor on a replica that has not
	// seen it before
	var wg sync.WaitGroup
	for range 60 {
		wg.Go(func() {
			if code, _ := call(mfa, "203.0.113.1", internalToken); code != http.StatusOK {
				t.Errorf("the internal token: %d", code)
			}
		})
	}
	wg.Wait()
}
