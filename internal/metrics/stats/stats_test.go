// SPDX-License-Identifier: Apache-2.0

package stats

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func written() string {
	var b strings.Builder
	Write(&b)
	return b.String()
}

func has(t *testing.T, want ...string) {
	t.Helper()
	out := written()
	for _, w := range want {
		if !strings.Contains(out, w+"\n") {
			t.Errorf("missing %q in\n%s", w, out)
		}
	}
}

func TestFixedSeriesAreServedFromTheStart(t *testing.T) {
	has(t, `matura_rate_limited_total{kind="public"} 0`, `matura_auth_failures_total{kind="token"} 0`,
		`matura_token_context_total{result="issued"} 0`, `matura_untrusted_forwarded_requests_total 0`,
		`matura_signin_events_lost_total 0`)
}

// A loop reports its leader, its rounds and how many failed in a row; a replica that stops leading forgets them.
func TestLoops(t *testing.T) {
	const loop = "test_loop"
	Standing(loop)
	has(t, `matura_leader{loop="test_loop"} 0`)
	done := Leading(loop)
	has(t, `matura_leader{loop="test_loop"} 1`)
	Round(loop, errors.New("no"))
	Round(loop, errors.New("no"))
	has(t, `matura_background_rounds_total{loop="test_loop",result="error"} 2`,
		`matura_background_rounds_total{loop="test_loop",result="success"} 0`,
		`matura_background_consecutive_failures{loop="test_loop"} 2`)
	if strings.Contains(written(), `matura_background_last_success_timestamp_seconds{loop="test_loop"}`) {
		t.Error("a success time without a success")
	}
	before := float64(time.Now().Add(-time.Second).Unix())
	Round(loop, nil)
	has(t, `matura_background_consecutive_failures{loop="test_loop"} 0`,
		`matura_background_rounds_total{loop="test_loop",result="success"} 1`)
	mu.Lock()
	at := lastSuccess.values[`{loop="test_loop"}`]
	mu.Unlock()
	if at < before {
		t.Errorf("last success at %v", at)
	}
	Round(loop, errors.New("no"))
	done()
	has(t, `matura_leader{loop="test_loop"} 0`, `matura_background_consecutive_failures{loop="test_loop"} 0`)
}

func TestTransportCountsAnswersAndFailures(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-release
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	defer close(release)
	c := &http.Client{Transport: Transport("test_target", nil)}
	get := func(ctx context.Context, url string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := c.Do(req); err == nil {
			res.Body.Close()
		}
	}
	get(context.Background(), srv.URL)
	// a caller that gives up says nothing about the service; one whose time runs out does
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	get(cancelled, srv.URL+"/slow")
	late, done := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer done()
	get(late, srv.URL+"/slow")
	has(t, `matura_outbound_requests_total{target="test_target",code="5xx"} 1`,
		`matura_outbound_requests_total{target="test_target",code="error"} 1`,
		`matura_outbound_request_duration_seconds_count{target="test_target"} 2`,
		`matura_outbound_request_duration_seconds_bucket{target="test_target",le="+Inf"} 2`)
}

func TestConcurrentUse(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				Denied("test-reason")
				Round("concurrent", nil)
				Outbound("concurrent", Status(200), time.Millisecond)
				_ = written()
			}
		})
	}
	wg.Wait()
	has(t, `matura_denied_requests_total{reason="test-reason"} 1600`)
}
