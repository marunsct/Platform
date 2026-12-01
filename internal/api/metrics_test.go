// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/metrics/stats"
)

// series is the value of one of this process's counts, 0 when it was never counted. The counts are shared by every
// test of the process, so tests compare differences.
func series(t *testing.T, name string) float64 {
	t.Helper()
	var b strings.Builder
	stats.Write(&b)
	for _, line := range strings.Split(b.String(), "\n") {
		if v, ok := strings.CutPrefix(line, name+" "); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
	}
	return 0
}

// X-Forwarded-For from an address that is not a trusted proxy is counted, on every route; from a trusted proxy it is
// believed and not counted.
func TestUntrustedForwardedRequestsAreCounted(t *testing.T) {
	const name = "matura_untrusted_forwarded_requests_total"
	direct := limited(t, api.RateLimits{}, false)
	before := series(t, name)
	hit(t, direct.URL+"/healthz/live", "203.0.113.1", "")
	hit(t, direct.URL+"/v1/me", "203.0.113.1", "")
	hit(t, direct.URL+"/healthz/live", "", "")
	if got := series(t, name) - before; got != 2 {
		t.Fatalf("%v counted, want 2", got)
	}
	proxied := limited(t, api.RateLimits{}, true)
	hit(t, proxied.URL+"/healthz/live", "203.0.113.1", "")
	if got := series(t, name) - before; got != 2 {
		t.Fatalf("a trusted proxy's request counted: %v", got)
	}
}

func TestRefusedCredentialsAndRateLimitsAreCounted(t *testing.T) {
	srv := limited(t, api.RateLimits{Public: slow(1), AuthFailures: slow(1)}, false)
	public, app, auth := `matura_rate_limited_total{kind="public"}`, `matura_auth_failures_total{kind="app"}`,
		`matura_rate_limited_total{kind="auth"}`
	p, a, l := series(t, public), series(t, app), series(t, auth)
	hit(t, srv.URL+"/v1/sso/discover?email=a@example.test", "", "")
	hit(t, srv.URL+"/v1/sso/discover?email=a@example.test", "", "")
	for _, want := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/v1/apps/devflow/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("devflow", "wrong")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%d, want %d", res.StatusCode, want)
		}
	}
	if got := [3]float64{series(t, public) - p, series(t, app) - a, series(t, auth) - l}; got != [3]float64{1, 1, 1} {
		t.Fatalf("public limit, app credential, auth limit: %v", got)
	}
}
