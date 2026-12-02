// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestStartRefusesAKeyServiceItCannotUse: outside development a key service that does not wrap and unwrap stops the
// start; in development maturad warns and serves.
func TestStartRefusesAKeyServiceItCannotUse(t *testing.T) {
	db := testdb.NewURLs(t, true)
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
	}))
	defer denied.Close()
	productionEnv(t, db.Runtime)
	t.Setenv("MATURA_KEK", "")
	t.Setenv("MATURA_KEK_PROVIDER", "transit")
	t.Setenv("MATURA_TRANSIT_ADDR", denied.URL)
	t.Setenv("MATURA_TRANSIT_TOKEN", "wrong")
	if err := start(); err == nil || !strings.Contains(err.Error(), "refusing to start") ||
		!strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("start: %v, want a refusal that names the key service's answer", err)
	}
	key := &secrets.Transit{Addr: denied.URL, Token: "wrong"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := probeKey(context.Background(), log, key, "development"); err != nil {
		t.Fatalf("development: %v", err)
	}
}
