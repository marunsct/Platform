// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/store"
)

// Series are labelled by route pattern, so paths and methods callers make up cannot grow the registry (the whole
// API is mounted, including the routes behind authentication).
func TestRandomRequestsCreateOneSeries(t *testing.T) {
	m := New()
	h := m.Wrap(api.New(nil, api.DevAuthenticator{}, nil, slog.New(slog.DiscardHandler)).Handler())
	do := func(method, path string) {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}
	for i := range 10_000 {
		do("GET", fmt.Sprintf("/random-%d/%d", i, i))
	}
	if len(m.reqs) != 1 {
		t.Fatalf("%d series after 10,000 random paths", len(m.reqs))
	}
	// under the authenticated prefixes, and with made-up methods
	for i := range 1_000 {
		do("GET", fmt.Sprintf("/v1/random-%d", i))
		do("GET", fmt.Sprintf("/admin/v1/random-%d", i))
		do(fmt.Sprintf("METHOD%d", i), fmt.Sprintf("/random-%d", i))
		do("GET", fmt.Sprintf("/v1/tenants/not-a-uuid-%d", i))
		do("CONNECT", fmt.Sprintf("/portal-%d", i))
	}
	var got []string
	for k := range m.reqs {
		got = append(got, k.method+" "+k.route+" "+k.class)
	}
	slices.Sort(got)
	want := []string{"GET /v1/tenants/{tid} 4xx", "GET unmatched 4xx", "other unmatched 4xx"}
	if !slices.Equal(got, want) {
		t.Fatalf("series: %v, want %v", got, want)
	}
}

func TestExposition(t *testing.T) {
	m := New()
	m.Backlog = func(context.Context) (store.Backlog, error) {
		return store.Backlog{EmailsPending: 3, WebhookLag: 7, OldestWebhookAge: 90, WebhooksFailed: 2}, nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	h := m.Wrap(mux)
	for _, p := range []string{"/v1/me", "/v1/me", "/missing"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	out := rec.Body.String()
	for _, want := range []string{
		`matura_http_requests_total{method="GET",route="/v1/me",code="2xx"} 2`,
		`matura_http_requests_total{method="GET",route="unmatched",code="4xx"} 1`,
		`matura_http_request_duration_seconds_bucket{method="GET",route="/v1/me",code="2xx",le="+Inf"} 2`,
		"matura_emails_pending 3", "matura_webhook_lag_events 7", "matura_webhook_oldest_undelivered_seconds 90", "matura_webhooks_failed 2", "matura_database_up 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
