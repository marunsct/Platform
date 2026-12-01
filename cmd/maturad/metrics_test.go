// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/testdb"
)

// A running maturad reports which loops it leads, their rounds, its calls to a service that does not answer, its
// database pool and the state of its queues.
func TestRunningMaturadReportsItsBackgroundWork(t *testing.T) {
	productionEnv(t, testdb.NewURLs(t, true).Runtime)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	t.Setenv("MATURA_METRICS_ADDR", addr)
	t.Setenv("MATURA_OPENFGA_URL", "http://127.0.0.1:1") // nothing listens there
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, slog.New(slog.DiscardHandler)) }()
	defer func() {
		stop()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("did not stop")
		}
	}()
	want := []string{
		"matura_database_up 1",
		`matura_db_pool_max_conns{pool="main"} `,
		`matura_outbound_requests_total{target="openfga",code="error"} `,
		`matura_background_rounds_total{loop="permission_sync",result="error"} `,
		"matura_fga_sync_lag_seconds ",
		"matura_build_info{",
	}
	for _, loop := range []string{"relay", "provisioner", "purger", "audit_stream", "privacy", "role_collections"} {
		want = append(want, `matura_leader{loop="`+loop+`"} 1`,
			`matura_background_last_success_timestamp_seconds{loop="`+loop+`"} `)
	}
	var out string
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		var missing []string
		if res, err := http.Get("http://" + addr + "/metrics"); err == nil {
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			out = string(b)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				missing = append(missing, w)
			}
		}
		if missing == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("stopped: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing %q in\n%s", missing, out)
		}
	}
	// a loop that is switched off waits for no leader
	if strings.Contains(out, `loop="mailer"`) || strings.Contains(out, `matura_leader{loop="billing_export"}`) {
		t.Errorf("a loop that is off reports:\n%s", out)
	}
}
