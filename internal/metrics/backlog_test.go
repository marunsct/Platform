// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/store"
)

// A database that never answers must not hang the scrape: it is reported as down.
func TestScrapeSurvivesAFrozenDatabase(t *testing.T) {
	defer func(d time.Duration) { backlogTimeout = d }(backlogTimeout)
	backlogTimeout = 50 * time.Millisecond
	m := New()
	m.Backlog = func(ctx context.Context) (store.Backlog, error) {
		select {
		case <-ctx.Done():
			return store.Backlog{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return store.Backlog{}, nil
		}
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(w.Body.String(), "matura_database_up 0") {
		t.Fatalf("metrics: %s", w.Body)
	}
}
