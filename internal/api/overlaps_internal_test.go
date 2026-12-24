// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// blockTable keeps everyone from reading a table until release is called.
func blockTable(t *testing.T, pool *pgxpool.Pool, table string) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE "+pgx.Identifier{table}.Sanitize()+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			_ = tx.Rollback(ctx)
		}
	}
	t.Cleanup(release)
	return release
}

// waitForLockWaits returns once n sessions of the database wait for a lock.
func waitForLockWaits(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= n {
			return
		}
	}
	t.Fatal("nobody waits for the lock")
}

// send runs one request in the background; the channel gives its answer.
func send(h http.Handler, r *http.Request) <-chan *httptest.ResponseRecorder {
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		out <- w
	}()
	return out
}

func soon(t *testing.T, what string, answer <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case w := <-answer:
		return w
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: no answer while another request reads the database", what)
		return nil
	}
}

// TestSlowTrustReportDelaysNobodyElse: while one visitor's request renders the trust page again, others get the
// previous page; with no page yet they wait for the same rendering, and no longer than their own request lasts.
func TestSlowTrustReportDelaysNobodyElse(t *testing.T) {
	pool := testdb.New(t)
	s := New(store.New(pool), DevAuthenticator{}, nil, nil)
	s.SetReadiness(readiness.Install{Product: "Matura", TrustPage: true})
	h := s.Handler()
	get := func(ctx context.Context) <-chan *httptest.ResponseRecorder {
		return send(h, httptest.NewRequest("GET", "/trust.json", nil).WithContext(ctx))
	}
	ctx := context.Background()
	previous := soon(t, "first page", get(ctx)).Body.String()

	release := blockTable(t, pool, "tenant")
	s.trust.at = time.Now().Add(-trustTTL - time.Second)
	renders := get(ctx)
	waitForLockWaits(t, pool, 1)
	if w := soon(t, "second visitor", get(ctx)); w.Code != http.StatusOK || w.Body.String() != previous {
		t.Fatalf("second visitor: %d %s", w.Code, w.Body)
	}
	release()
	if w := <-renders; w.Code != http.StatusOK || w.Body.String() == previous {
		t.Fatalf("the visitor who renders: %d, the previous page: %v", w.Code, w.Body.String() == previous)
	}

	s.trust = trustCache{}
	release = blockTable(t, pool, "tenant")
	renders = get(ctx)
	waitForLockWaits(t, pool, 1)
	waits := get(ctx)
	brief, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if w := soon(t, "a visitor who leaves", get(brief)); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a visitor whose request ended: %d %s", w.Code, w.Body)
	}
	release()
	if a, b := <-renders, <-waits; a.Code != http.StatusOK || a.Body.String() != b.Body.String() {
		t.Fatalf("one rendering for both: %d and %d", a.Code, b.Code)
	}
}

func preflight(origin string) *http.Request {
	r := httptest.NewRequest("OPTIONS", "/v1/portal/acme", nil)
	r.Header.Set("Origin", origin)
	return r
}

// TestPortalOriginsWhileTheDatabaseIsSlow: one request reads the origins again; the others are answered from the
// last list meanwhile. Once told to forget, everyone waits for a list read since.
func TestPortalOriginsWhileTheDatabaseIsSlow(t *testing.T) {
	const portal = "https://www.acme.test"
	pool := testdb.New(t)
	s := New(store.New(pool), DevAuthenticator{}, nil, nil)
	h := s.Handler()
	o := s.portalOrigins()
	o.list, o.at = []string{portal}, time.Now().Add(-originsEvery-time.Second)

	release := blockTable(t, pool, "tenant_portal")
	reads := send(h, preflight(portal))
	waitForLockWaits(t, pool, 1)
	if w := soon(t, "a second preflight", send(h, preflight(portal))); w.Header().Get("Access-Control-Allow-Origin") != portal {
		t.Fatalf("from the last list: %v", w.Header())
	}
	o.forget()
	fresh := send(h, preflight(portal))
	waitForLockWaits(t, pool, 2)
	release()
	<-reads
	if w := <-fresh; w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("after a change, still from the earlier list: %v", w.Header())
	}
}

// TestPortalOriginsWhileTheDatabaseFails: a failed read is tried again after ten seconds, however many ask.
func TestPortalOriginsWhileTheDatabaseFails(t *testing.T) {
	pool := testdb.New(t)
	var log bytes.Buffer
	s := New(store.New(pool), DevAuthenticator{}, nil, slog.New(slog.NewTextHandler(&log, nil)))
	h := s.Handler()
	pool.Close()
	reads := func() int { return strings.Count(log.String(), "reading the origins") }
	ask := func() {
		for range 100 {
			if w := <-send(h, preflight("https://www.acme.test")); w.Code != http.StatusNoContent {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		}
	}
	if ask(); reads() != 1 {
		t.Fatalf("%d reads for 100 preflights", reads())
	}
	o := s.portalOrigins()
	o.at = o.at.Add(-11 * time.Second)
	if ask(); reads() != 2 {
		t.Fatalf("%d reads after ten seconds, want 2", reads())
	}
}

// TestPublicPagesAreLimited: preflights and the trust page count against the limit of unauthenticated requests.
func TestPublicPagesAreLimited(t *testing.T) {
	s := New(store.New(testdb.New(t)), DevAuthenticator{}, nil, nil)
	s.SetReadiness(readiness.Install{Product: "Matura", TrustPage: true})
	for _, r := range []*http.Request{preflight("https://www.acme.test"), httptest.NewRequest("GET", "/trust", nil),
		httptest.NewRequest("GET", "/trust.json", nil)} {
		s.SetRateLimits(RateLimits{Public: ratelimit.Limit{Rate: 0.001, Burst: 1}})
		h := s.Handler()
		if w := <-send(h, r); w.Code >= 300 {
			t.Fatalf("%s %s: %d", r.Method, r.URL, w.Code)
		}
		if w := <-send(h, r); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			t.Errorf("%s %s over the limit: %d", r.Method, r.URL, w.Code)
		}
	}
}

// TestIdempotencyKeyAfterATemporaryRefusal: an answer that says "try again" is not the request's outcome, so the
// retry with the same key runs; any other answer is replayed.
func TestIdempotencyKeyAfterATemporaryRefusal(t *testing.T) {
	s := New(store.New(testdb.New(t)), DevAuthenticator{}, nil, nil)
	for name, c := range map[string]struct {
		first func(http.ResponseWriter)
		runs  int // how often the handler ran after a retry
	}{
		"429":                  {func(w http.ResponseWriter) { problem(w, 429, "export-busy", "busy") }, 2},
		"408":                  {func(w http.ResponseWriter) { problem(w, 408, "timeout", "slow") }, 2},
		"425":                  {func(w http.ResponseWriter) { problem(w, 425, "conflict", "early") }, 2},
		"409 with Retry-After": {func(w http.ResponseWriter) { w.Header().Set("Retry-After", "5"); problem(w, 409, "conflict", "wait") }, 2},
		"409":                  {func(w http.ResponseWriter) { problem(w, 409, "conflict", "taken") }, 1},
		"422":                  {func(w http.ResponseWriter) { problem(w, 422, "invalid", "no") }, 1},
		"202 with Retry-After": {func(w http.ResponseWriter) { w.Header().Set("Retry-After", "5"); writeJSON(w, 202, "job") }, 1},
	} {
		runs := 0
		h := s.idempotent(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if runs++; runs == 1 {
				c.first(w)
				return
			}
			writeJSON(w, http.StatusOK, "done")
		}))
		user := ids.New()
		post := func() *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "/v1/things", strings.NewReader(`{}`))
			r.Header.Set("Idempotency-Key", "k")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), Principal{UserID: user})))
			return w
		}
		first, again := post(), post()
		if runs != c.runs || (c.runs == 2) != (again.Code == http.StatusOK) ||
			(c.runs == 1) != (again.Header().Get("Idempotency-Replayed") == "true" && again.Code == first.Code) {
			t.Errorf("%s: ran %d times, want %d; the retry got %d", name, runs, c.runs, again.Code)
		}
	}
}

// TestIdempotencyRecorderKeepsWhatItStores: a response that is not stored is not copied: one marked no-store, and one
// over a megabyte, which a retry is told about.
func TestIdempotencyRecorderKeepsWhatItStores(t *testing.T) {
	chunk := bytes.Repeat([]byte("x"), 300<<10)
	for name, c := range map[string]struct {
		cache string
		n     int
		kept  int
	}{"small": {"", 2, 600 << 10}, "no-store": {"private, no-store", 2, 0}, "large": {"", 5, 0}} {
		w := httptest.NewRecorder()
		rec := &recorder{ResponseWriter: w}
		if c.cache != "" {
			rec.Header().Set("Cache-Control", c.cache)
		}
		for range c.n {
			_, _ = rec.Write(chunk)
		}
		if rec.body.Len() != c.kept || rec.body.Cap() > 2<<20 || w.Body.Len() != c.n*len(chunk) {
			t.Errorf("%s: %d bytes kept (capacity %d), want %d; %d sent", name, rec.body.Len(), rec.body.Cap(), c.kept, w.Body.Len())
		}
	}

	s := New(store.New(testdb.New(t)), DevAuthenticator{}, nil, nil)
	runs := 0
	h := s.idempotent(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runs++
		for range 5 {
			_, _ = w.Write(chunk)
		}
	}))
	user := ids.New()
	for i, want := range []int{http.StatusOK, http.StatusConflict} {
		r := httptest.NewRequest("POST", "/v1/things", strings.NewReader(`{}`))
		r.Header.Set("Idempotency-Key", "k")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), Principal{UserID: user})))
		if w.Code != want || runs != 1 || (i == 1 && !strings.Contains(w.Body.String(), "idempotency-not-replayable")) {
			t.Fatalf("request %d: %d after %d runs: %.200s", i+1, w.Code, runs, w.Body)
		}
	}
}

// TestSCIMAnswersRetryWhenOutOfTime: a directory is told to try again when its request ran out of time or lost its
// transaction to another one, so that it does not take it for a failure of the record.
func TestSCIMAnswersRetryWhenOutOfTime(t *testing.T) {
	s := New(nil, nil, nil, nil)
	ended, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	for name, c := range map[string]struct {
		ctx context.Context
		err error
	}{
		"the call timed out":    {context.Background(), fmt.Errorf("keycloak: %w", context.DeadlineExceeded)},
		"the request timed out": {ended, fmt.Errorf("closed pool")},
		"deadlock":              {context.Background(), &pgconn.PgError{Code: "40P01"}},
	} {
		w := httptest.NewRecorder()
		s.scimFail(w, httptest.NewRequest("PUT", "/scim/v2/tenants/x/Users/y", nil).WithContext(c.ctx), c.err)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" ||
			!strings.Contains(w.Header().Get("Content-Type"), "scim") {
			t.Errorf("%s: %d %q %s", name, w.Code, w.Header().Get("Retry-After"), w.Body)
		}
	}
}
