// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// call sends one request to h as a dev user.
func call(h http.Handler, user uuid.UUID, operator bool, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Matura-Dev-User", user.String())
	r.Header.Set("X-Matura-Dev-Email", user.String()[24:]+"@example.test")
	if operator {
		r.Header.Set("X-Matura-Dev-Operator", "true")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

// TestRequestsEndAtTheirDeadline: a request waiting for a lock somebody keeps answers 503 and gives its connection
// back.
func TestRequestsEndAtTheirDeadline(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	s := New(store.New(pool), DevAuthenticator{}, nil, nil)
	h := s.Handler()
	alice := ids.New()
	w, out := call(h, alice, false, "POST", "/v1/tenants", `{"slug":"acme","name":"Acme"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	tid := out["id"].(string)

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck
	if _, err := holder.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT 1 FROM tenant WHERE id = $1 FOR UPDATE`, tid); err != nil {
		t.Fatal(err)
	}
	s.requestTimeout = time.Second
	// were there no deadline, the test would hang: give it its own
	guard, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r := httptest.NewRequest("PATCH", "/v1/tenants/"+tid, strings.NewReader(`{"name":"Acme Ltd"}`)).WithContext(guard)
	r.Header.Set("X-Matura-Dev-User", alice.String())
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, r)
	if took := time.Since(start); rec.Code != http.StatusServiceUnavailable || took > 10*time.Second ||
		rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), `urn:matura:problem:timeout"`) {
		t.Fatalf("after %v: %d %s", took, rec.Code, rec.Body)
	}
	for end := time.Now().Add(5 * time.Second); pool.Stat().AcquiredConns() != 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d connections in use, want the holder's alone", pool.Stat().AcquiredConns())
		}
	}
}

func TestRequestLimits(t *testing.T) {
	s := &Server{}
	for _, c := range []struct {
		method, path string
		want         time.Duration
	}{
		{"GET", "/v1/me", requestTimeout},
		{"POST", "/internal/v1/token-context", requestTimeout},
		{"GET", "/v1/tenants/t/audit", requestTimeout},
		{"GET", "/v1/tenants/t/audit/export", 0},
		{"POST", "/admin/v1/users:import", longRequestTimeout},
		{"POST", "/admin/v1/keys:rewrap", longRequestTimeout},
		{"POST", "/v1/tenants/t/invitations:bulk", longRequestTimeout},
		{"POST", "/v1/tenants/t/invitations", requestTimeout},
		{"GET", "/v1/tenants/t/exports/e/download", longRequestTimeout},
		{"GET", "/v1/apps/a/snapshot", longRequestTimeout},
		{"POST", "/scim/v2/tenants/t/Bulk", longRequestTimeout},
		{"PATCH", "/scim/v2/tenants/t/Groups/g", longRequestTimeout},
		{"GET", "/scim/v2/tenants/t/Groups/g", requestTimeout},
		{"PATCH", "/admin/v1/apps/a/roles/r", longRequestTimeout},
		{"PUT", "/v1/tenants/t/apps/a", longRequestTimeout},
		{"DELETE", "/v1/tenants/t/apps/a", requestTimeout},
		{"POST", "/v1/tenants/t/scim/group-mappings", longRequestTimeout},
		{"GET", "/v1/tenants/t/scim/group-mappings", requestTimeout},
		{"DELETE", "/v1/tenants/t/scim/group-mappings/m", longRequestTimeout},
	} {
		if got := s.requestLimit(httptest.NewRequest(c.method, c.path, nil)); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.want)
		}
	}
	if requestTimeout >= 30*time.Second {
		t.Error("the deadline must come before the server's write timeout")
	}
	// every timed route is one maturad serves
	served := map[string]bool{}
	for _, p := range New(nil, nil, nil, nil).Routes() {
		served[p] = true
	}
	for p := range timedLimits {
		if !served[p] {
			t.Errorf("%q is not a route", p)
		}
	}
}

// TestIdempotencyKeyWritesAreRetried: storing or releasing a key is tried again after a failure, a few times, each
// with a time limit of its own.
func TestIdempotencyKeyWritesAreRetried(t *testing.T) {
	saved := idempotencyBackoff
	idempotencyBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { idempotencyBackoff = saved })
	boom := errors.New("database away")
	for _, c := range []struct {
		failures, tries int
		want            error
	}{{0, 1, nil}, {2, 3, nil}, {5, 3, boom}} {
		tries := 0
		err := keepKey(context.Background(), func(ctx context.Context) error {
			if _, bounded := ctx.Deadline(); !bounded {
				t.Fatal("a try without a time limit")
			}
			if tries++; tries <= c.failures {
				return boom
			}
			return nil
		})
		if tries != c.tries || !errors.Is(err, c.want) {
			t.Errorf("%d failures: %d tries, %v", c.failures, tries, err)
		}
	}
}

// TestSeenProfilesAreBounded: the profiles kept are the latest ones, and a deactivated user is still refused.
func TestSeenProfilesAreBounded(t *testing.T) {
	s := New(store.New(testdb.New(t)), DevAuthenticator{}, nil, nil)
	s.seen.max = 2
	h := s.Handler()
	op, users := ids.New(), []uuid.UUID{ids.New(), ids.New(), ids.New()}
	for _, u := range users {
		if w, _ := call(h, u, false, "GET", "/v1/me", ""); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if n, m := len(s.seen.byID), s.seen.order.Len(); n != 2 || m != 2 {
		t.Fatalf("%d profiles kept (%d in order), want 2", n, m)
	}
	if _, ok := s.seen.Load(users[0]); ok {
		t.Fatal("the oldest was kept")
	}
	if w, _ := call(h, op, true, "PATCH", "/admin/v1/users/"+users[2].String(), `{"status":"deactivated"}`); w.Code != http.StatusOK {
		t.Fatalf("deactivate: %d %s", w.Code, w.Body)
	}
	if w, _ := call(h, users[2], false, "GET", "/v1/me", ""); w.Code != http.StatusForbidden {
		t.Fatalf("a deactivated user: %d %s", w.Code, w.Body)
	}
}

// TestRevocationCache: one read at a time, outside the lock; callers go on with a list read under a second ago, wait
// for a newer one otherwise or after a write here, and a failing database is not asked once per request.
func TestRevocationCache(t *testing.T) {
	var c revocationCache
	var reads atomic.Int32
	var mu sync.Mutex
	answer := []store.Revocation{{ID: ids.New()}}
	var failing error
	gate := make(chan struct{})
	close(gate)
	load := func(context.Context) ([]store.Revocation, error) {
		reads.Add(1)
		mu.Lock()
		g := gate
		mu.Unlock()
		<-g
		mu.Lock()
		defer mu.Unlock()
		return answer, failing
	}
	set := func(g chan struct{}, list []store.Revocation, err error) {
		mu.Lock()
		gate, answer, failing = g, list, err
		mu.Unlock()
	}
	get := func() (int, error) {
		l, err := c.get(context.Background(), load)
		return len(l), err
	}
	many := func(want int, wantErr error) {
		t.Helper()
		var wg sync.WaitGroup
		for range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if n, err := get(); n != want || !errors.Is(err, wantErr) {
					t.Errorf("%d %v, want %d %v", n, err, want, wantErr)
				}
			}()
		}
		wg.Wait()
	}
	many(1, nil)
	if reads.Load() != 1 {
		t.Fatalf("%d reads for 50 callers at once", reads.Load())
	}

	// half way through the list's life one caller starts the next read, and nobody waits for it
	slow := make(chan struct{})
	set(slow, []store.Revocation{{}, {}}, nil)
	time.Sleep(revocationRefresh + 50*time.Millisecond)
	start := time.Now()
	many(1, nil)
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Fatalf("callers waited %v for a refresh", took)
	}
	// a second after the list was read, it is not used any more: callers wait for the read under way
	time.Sleep(revocationTTL - revocationRefresh)
	waited := make(chan int, 1)
	go func() { n, _ := get(); waited <- n }()
	select {
	case n := <-waited:
		t.Fatalf("a list over a second old was used (%d)", n)
	case <-time.After(100 * time.Millisecond):
	}
	close(slow)
	if n := <-waited; n != 2 {
		t.Fatalf("got %d", n)
	}

	// after a write here, not even a read that began before it will do
	before := make(chan struct{})
	set(before, []store.Revocation{{}, {}, {}}, nil)
	c.forget()
	first := make(chan int, 1)
	go func() { n, _ := get(); first <- n }()
	time.Sleep(50 * time.Millisecond)
	n := reads.Load()
	c.forget()
	second := make(chan int, 1)
	go func() { x, _ := get(); second <- x }()
	time.Sleep(50 * time.Millisecond)
	if reads.Load() != n+1 {
		t.Fatalf("a caller after a write joined an earlier read")
	}
	close(before)
	<-first
	<-second

	// a failure is answered from memory for a while
	boom := errors.New("database away")
	closed := make(chan struct{})
	close(closed)
	set(closed, nil, boom)
	c.forget()
	n = reads.Load()
	many(0, boom)
	many(0, boom)
	if got := reads.Load() - n; got != 1 {
		t.Fatalf("%d reads of a failing database", got)
	}
	time.Sleep(revocationRetry + 50*time.Millisecond)
	set(closed, []store.Revocation{{}}, nil)
	many(1, nil)

	// a caller that gives up does not wait on
	hang := make(chan struct{})
	set(hang, nil, nil)
	c.forget()
	gone, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.get(gone, load); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	close(hang)
}

// TestTrustPageFailure: when rendering fails the previous page is served, and it is not tried again for a minute.
func TestTrustPageFailure(t *testing.T) {
	pool := testdb.New(t)
	s := New(store.New(pool), DevAuthenticator{}, nil, nil)
	s.SetReadiness(readiness.Install{Product: "Matura", TrustPage: true})
	h := s.Handler()
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/trust.json", nil))
		return w
	}
	page := get()
	if page.Code != http.StatusOK {
		t.Fatalf("%d %s", page.Code, page.Body)
	}
	pool.Close()
	s.trust.at = time.Now().Add(-trustTTL - time.Second)
	failedFrom := time.Now()
	if w := get(); w.Code != http.StatusOK || w.Body.String() != page.Body.String() {
		t.Fatalf("after a failure: %d %s", w.Code, w.Body)
	}
	retry := s.trust.at.Add(trustTTL)
	if retry.Before(failedFrom.Add(trustRetry)) || retry.After(time.Now().Add(trustRetry)) {
		t.Fatalf("next attempt at %v", retry.Sub(failedFrom))
	}
	// with no page to serve, the failure itself is kept for the minute
	s.trust = trustCache{}
	if w := get(); w.Code != http.StatusInternalServerError {
		t.Fatalf("no page: %d", w.Code)
	}
	at := s.trust.at
	if w := get(); w.Code != http.StatusInternalServerError || !s.trust.at.Equal(at) {
		t.Fatalf("rendered again at once: %d", w.Code)
	}
}

// TestDatabaseTimeoutsAnswerRetry: a statement Postgres ended at a limit is a 503 the caller may try again, not a 500.
func TestDatabaseTimeoutsAnswerRetry(t *testing.T) {
	s := New(nil, nil, nil, nil)
	for code, want := range map[string]int{"57014": http.StatusServiceUnavailable, "55P03": http.StatusServiceUnavailable,
		"40P01": http.StatusServiceUnavailable, "40001": http.StatusServiceUnavailable,
		"23514": http.StatusInternalServerError} {
		w := httptest.NewRecorder()
		s.fail(w, httptest.NewRequest("GET", "/v1/me", nil), fmt.Errorf("reading: %w", &pgconn.PgError{Code: code}))
		if w.Code != want || (want == http.StatusServiceUnavailable) != (w.Header().Get("Retry-After") != "") {
			t.Errorf("%s: %d %q %s", code, w.Code, w.Header().Get("Retry-After"), w.Body)
		}
	}
}
