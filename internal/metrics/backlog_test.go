// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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

// TestSlowQueueQueriesAreNotADatabaseThatIsDown: whether the database answers is asked for itself, and a queue query
// that fails says so in a series of its own.
func TestSlowQueueQueriesAreNotADatabaseThatIsDown(t *testing.T) {
	asked := 0
	var down, slow error
	m := New()
	m.Ping = func(context.Context) error { return down }
	m.Backlog = func(context.Context) (store.Backlog, error) { asked++; return store.Backlog{}, slow }
	for _, c := range []struct {
		name       string
		down, slow error
		want       string
		queues     bool
		asked      int
	}{
		{"both work", nil, nil, "matura_database_up 1\n# matura_metrics_query_ok 1\n", true, 1},
		{"the queue query fails", nil, errors.New("timeout"), "matura_database_up 1\n# matura_metrics_query_ok 0\n", false, 1},
		{"the database is down", errors.New("refused"), nil, "matura_database_up 0\n# matura_metrics_query_ok 0\n", false, 0},
	} {
		asked, down, slow = 0, c.down, c.slow
		out := scrape(m)
		for _, want := range strings.Split(c.want, "# ") {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q in\n%s", c.name, want, out)
			}
		}
		if strings.Contains(out, "matura_emails_pending") != c.queues || asked != c.asked {
			t.Errorf("%s: queue series %v, asked %d times", c.name, !c.queues, asked)
		}
	}
}

// TestScrapersShareAQueueQuery: scrapes within the age get one read's answer, an error's too; a caller that went away
// leaves none behind.
func TestScrapersShareAQueueQuery(t *testing.T) {
	var asked atomic.Int64
	var fail error
	read := Cached(100*time.Millisecond, func(ctx context.Context) (store.Backlog, error) {
		if err := ctx.Err(); err != nil {
			return store.Backlog{}, err
		}
		time.Sleep(10 * time.Millisecond)
		return store.Backlog{EmailsPending: asked.Add(1)}, fail
	})
	gone, leave := context.WithCancel(context.Background())
	leave()
	if _, err := read(gone); err == nil {
		t.Error("a caller that went away got an answer")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if b, err := read(context.Background()); err != nil || b.EmailsPending != 1 {
				t.Errorf("a scrape beside others: %+v, %v", b, err)
			}
		})
	}
	wg.Wait()
	time.Sleep(110 * time.Millisecond)
	fail = errors.New("timeout")
	for range 2 {
		if _, err := read(context.Background()); err != fail {
			t.Errorf("after the age: %v", err)
		}
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("asked %d times, want 2", n)
	}
}
