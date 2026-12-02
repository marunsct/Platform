// SPDX-License-Identifier: Apache-2.0

package billing_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/billing"
	"github.com/marunsct/Platform/internal/store"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func usage(n int) []store.BillableUsage {
	out := make([]store.BillableUsage, n)
	for i := range out {
		out[i] = store.BillableUsage{Seq: int64(i + 1), EventID: "e" + string(rune('a'+i%26)), CustomerID: "cus_1",
			Meter: "devflow.build_minutes", Quantity: 1, Time: time.Unix(1792140300, 0)}
	}
	return out
}

// TestRejected: only a provider's refusal of the records themselves sets usage aside; anything about the
// installation, or a provider in trouble, is retried, or usage would be lost to a wrong key.
func TestRejected(t *testing.T) {
	for status, want := range map[int]bool{400: true, 409: true, 413: true, 422: true,
		401: false, 402: false, 403: false, 404: false, 405: false, 407: false, 408: false, 421: false, 423: false,
		425: false, 429: false, 500: false, 502: false, 503: false, 301: false} {
		if got := (&billing.Error{Provider: "p", Status: status}).Rejected(); got != want {
			t.Errorf("HTTP %d: rejected %v, want %v", status, got, want)
		}
	}
}

// TestAdapterDefaults: without a base URL or a mapping, each adapter calls its provider's own address with the
// provider's naming.
func TestAdapterDefaults(t *testing.T) {
	for name, c := range map[string]struct {
		adapter        func(*http.Client) billing.Adapter
		url, auth, has string
	}{
		"stripe": {func(c *http.Client) billing.Adapter {
			return &billing.Stripe{APIKey: "sk", Client: c, Version: "2025-01-01"}
		},
			"https://api.stripe.com/v1/billing/meter_events", "Bearer sk", "event_name=devflow_build_minutes"},
		"lago": {func(c *http.Client) billing.Adapter {
			return &billing.Lago{APIKey: "lg", Client: c, Codes: map[string]string{"devflow.build_minutes": "minutes"}}
		}, "https://api.getlago.com/api/v1/events/batch", "Bearer lg", `"code":"minutes"`},
		"openmeter": {func(c *http.Client) billing.Adapter {
			return &billing.OpenMeter{APIKey: "om", Client: c, Source: "prod", Types: map[string]string{"devflow.build_minutes": "build"}}
		}, "https://openmeter.cloud/api/v1/events", "Bearer om", `"source":"prod"`},
	} {
		var url, auth, body, version string
		a := c.adapter(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(r.Body)
			url, auth, body, version = r.URL.String(), r.Header.Get("Authorization"), string(b), r.Header.Get("Stripe-Version")
			return answer(200, "{}")
		})})
		if n, err := a.Send(context.Background(), usage(1)); n != 1 || err != nil || a.Name() != name {
			t.Fatalf("%s: %d %v", name, n, err)
		}
		if url != c.url || auth != c.auth || !strings.Contains(body, c.has) {
			t.Errorf("%s sent %s %q %s", name, url, auth, body)
		}
		if name == "stripe" && version != "2025-01-01" {
			t.Errorf("Stripe-Version %q", version)
		}
		if name == "openmeter" && !strings.Contains(body, `"type":"build"`) {
			t.Errorf("event type: %s", body)
		}
	}
}

// TestAdapterFailures: each adapter says how many records got through before the failure, and how many the refused
// request held, which is what the exporter needs to move its cursor and to find the bad record.
func TestAdapterFailures(t *testing.T) {
	for name, c := range map[string]struct {
		adapter     func(base string, c *http.Client) billing.Adapter
		records, ok int // records sent, and delivered when the second request fails
		held        int
	}{
		"stripe": {func(b string, c *http.Client) billing.Adapter { return &billing.Stripe{BaseURL: b, Client: c} }, 3, 1, 1},
		"lago":   {func(b string, c *http.Client) billing.Adapter { return &billing.Lago{BaseURL: b, Client: c} }, 230, 100, 100},
		"openmeter": {func(b string, c *http.Client) billing.Adapter { return &billing.OpenMeter{BaseURL: b, Client: c} },
			620, 500, 120},
	} {
		calls := 0
		client := &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
			if calls++; calls == 2 {
				return answer(422, "  bad record \n")
			}
			return answer(202, "")
		})}
		n, err := c.adapter("http://billing.test/", client).Send(context.Background(), usage(c.records))
		var e *billing.Error
		if n != c.ok || !errors.As(err, &e) || e.Records != c.held || e.Status != 422 || e.Body != "bad record" ||
			!strings.Contains(e.Error(), name+": HTTP 422: bad record") {
			t.Errorf("%s: delivered %d, %#v", name, n, err)
		}
		// a provider that cannot be reached is not a refusal
		down := &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) { return nil, errors.New("no route") })}
		n, err = c.adapter("http://billing.test", down).Send(context.Background(), usage(1))
		if n != 0 || err == nil || errors.As(err, &e) && e.Status == 422 || !strings.Contains(err.Error(), "no route") {
			t.Errorf("%s unreachable: %d %v", name, n, err)
		}
		// nor is a base URL that cannot be used
		if n, err := c.adapter("://x", nil).Send(context.Background(), usage(1)); n != 0 || err == nil {
			t.Errorf("%s bad URL: %d %v", name, n, err)
		}
	}
	// a 400 that is not about a duplicate identifier is a refusal
	s := &billing.Stripe{BaseURL: "http://billing.test", Client: &http.Client{Transport: transport(
		func(*http.Request) (*http.Response, error) { return answer(400, `{"message":"invalid identifier"}`) })}}
	if n, err := s.Send(context.Background(), usage(1)); n != 0 || err == nil {
		t.Errorf("stripe invalid identifier: %d %v", n, err)
	}
}
