// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var (
	ctx      = context.Background()
	operator = store.Scope{Operator: true}
)

// receiver is a webhook endpoint that checks signatures, records what it accepted and answers as status says.
type receiver struct {
	mu     sync.Mutex
	secret string
	got    []events.Envelope
	calls  int
	status func(call int, e events.Envelope) int // nil: 204
	bad    []string
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.calls++
	body, _ := io.ReadAll(r.Body)
	var e events.Envelope
	var head struct {
		ID       string `json:"id"`
		Sequence string `json:"sequence"`
		Type     string `json:"type"`
		Source   string `json:"source"`
	}
	_ = json.Unmarshal(body, &head)
	e.ID, e.Sequence, e.Type, e.Source = head.ID, head.Sequence, head.Type, head.Source
	if err := events.Verify([]byte(rc.secret), r.Header.Get("Matura-Signature"), body, time.Now()); err != nil {
		rc.bad = append(rc.bad, err.Error())
	}
	if r.Method != http.MethodPost || r.Header.Get("Matura-Event-Id") != e.ID ||
		r.Header.Get("Content-Type") != "application/cloudevents+json" {
		rc.bad = append(rc.bad, "headers: "+r.Method+" "+r.Header.Get("Content-Type"))
	}
	code := http.StatusNoContent
	if rc.status != nil {
		code = rc.status(rc.calls, e)
	}
	if code/100 == 3 {
		w.Header().Set("Location", "/elsewhere")
	}
	if code/100 == 2 {
		rc.got = append(rc.got, e)
	}
	w.WriteHeader(code)
}

func (rc *receiver) set(f func(int, events.Envelope) int) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.status = f
}

func (rc *receiver) seqs(t *testing.T) []int {
	t.Helper()
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.bad) > 0 {
		t.Fatalf("bad deliveries: %v", rc.bad)
	}
	var out []int
	for _, e := range rc.got {
		n, err := strconv.Atoi(e.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

type env struct {
	t     *testing.T
	st    *store.Store
	su    *pgxpool.Pool // superuser, to age rows
	keys  secrets.KeyManager
	relay *events.Relay
	rc    *receiver
	hook  store.Webhook
	owner uuid.UUID
	app   store.App
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store.AllowHTTPWebhooks = true
	t.Cleanup(func() { store.AllowHTTPWebhooks = false })
	urls := testdb.NewURLs(t, true)
	pool, err := store.Open(ctx, urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgxpool.New(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Close)
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: store.New(pool), su: su, keys: local, rc: &receiver{}}
	e.relay = &events.Relay{Store: e.st, Keys: local}
	e.app, _, err = e.st.ApplyApp(ctx, operator, store.Manifest{Slug: "devflow",
		Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:8000/cb"}, PublicClient: true},
		Roles: []store.RoleDef{{Name: "viewer", Permissions: []string{"run.read"}}}, DefaultRole: "viewer",
		Tenancy: store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}}})
	if err != nil {
		t.Fatal(err)
	}
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: ids.New(), Email: "a@acme.test", EmailVerified: true})
	if err != nil {
		t.Fatal(err)
	}
	e.owner = u.ID
	srv := httptest.NewServer(e.rc)
	t.Cleanup(srv.Close)
	e.hook, err = e.st.CreateWebhook(ctx, operator, local, "devflow", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	e.rc.secret = e.hook.Secret
	return e
}

// change makes events the app sees: a tenant that enables it.
func (e *env) change(slug string) {
	e.t.Helper()
	tn, err := e.st.CreateTenant(ctx, store.Scope{UserID: e.owner}, store.NewTenant{Slug: slug, Name: slug}, e.owner)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.EnableApp(ctx, operator, tn.ID, "devflow"); err != nil {
		e.t.Fatal(err)
	}
}

// feed is the sequence numbers the app's change feed has after the endpoint's starting point.
func (e *env) feed() []int {
	e.t.Helper()
	changes, _, err := e.st.Changes(ctx, e.app, e.hook.Cursor, 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []int
	for _, c := range changes {
		out = append(out, int(c.Seq))
	}
	return out
}

func (e *env) endpoint() store.Webhook {
	e.t.Helper()
	all, err := e.st.ListWebhooks(ctx, operator, "devflow")
	if err != nil || len(all) != 1 {
		e.t.Fatalf("webhooks: %v %v", all, err)
	}
	return all[0]
}

func (e *env) round() {
	e.t.Helper()
	if err := e.relay.Round(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) due() { e.exec(`UPDATE webhook_endpoint SET next_attempt_at = now()`) }

// TestRelayDeliversTheFeedInOrder: an endpoint gets exactly its app's feed, signed, in order and once.
func TestRelayDeliversTheFeedInOrder(t *testing.T) {
	e := newEnv(t)
	e.change("acme")
	e.round()
	want := e.feed()
	if got := e.rc.seqs(t); len(want) < 3 || !slices.Equal(got, want) {
		t.Fatalf("delivered %v, feed %v", got, want)
	}
	h := e.endpoint()
	if h.Delivered != int64(len(want)) || h.Cursor < int64(want[len(want)-1]) || h.Status != "active" {
		t.Fatalf("endpoint: %+v", h)
	}
	if e.rc.got[0].Source != "matura://installation/main" {
		t.Errorf("source %q", e.rc.got[0].Source)
	}
	e.round()
	if got := e.rc.seqs(t); len(got) != len(want) {
		t.Fatalf("sent again: %v", got)
	}
}

// TestRelayStopsAtAFailureAndResumesThere: nothing after a refused event is sent before it is accepted, what came
// before is not sent again, and the wait grows.
func TestRelayStopsAtAFailureAndResumesThere(t *testing.T) {
	e := newEnv(t)
	e.change("acme")
	want := e.feed()
	e.rc.set(func(call int, _ events.Envelope) int {
		if call >= 3 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	e.round()
	h := e.endpoint()
	if e.rc.calls != 3 || h.Delivered != 2 || h.Cursor != int64(want[1]) || h.Attempts != 1 || h.LastStatus == nil ||
		*h.LastStatus != 503 || h.FirstFailedAt == nil || h.Dropped != 0 {
		t.Fatalf("after %d calls: %+v", e.rc.calls, h)
	}
	e.round() // waiting
	if e.rc.calls != 3 {
		t.Fatalf("retried before it was due: %d calls", e.rc.calls)
	}
	e.due()
	e.round()
	if h = e.endpoint(); h.Attempts != 2 || h.Cursor != int64(want[1]) || h.NextAttemptAt.Before(time.Now().Add(time.Second)) {
		t.Fatalf("second failure: %+v", h)
	}
	// a redirect is not followed, and is a failure
	e.rc.set(func(int, events.Envelope) int { return http.StatusTemporaryRedirect })
	calls := e.rc.calls
	e.due()
	e.round()
	if h = e.endpoint(); e.rc.calls != calls+1 || *h.LastStatus != 307 || h.Cursor != int64(want[1]) {
		t.Fatalf("redirect: %d calls, %+v", e.rc.calls-calls, h)
	}
	e.rc.set(nil)
	e.due()
	e.round()
	if got := e.rc.seqs(t); !slices.Equal(got, want) {
		t.Fatalf("delivered %v, feed %v", got, want)
	}
	if h = e.endpoint(); h.Attempts != 0 || h.FirstFailedAt != nil || h.Status != "active" {
		t.Fatalf("after recovery: %+v", h)
	}
}

// TestRelayGivesUpOnOneEvent: after GiveUp of failures the event is skipped and counted, the endpoint is marked
// failing, and the rest still go.
func TestRelayGivesUpOnOneEvent(t *testing.T) {
	e := newEnv(t)
	e.change("acme")
	want := e.feed()
	poison := strconv.Itoa(want[0])
	e.rc.set(func(_ int, ev events.Envelope) int {
		if ev.Sequence == poison {
			return http.StatusInternalServerError
		}
		return http.StatusOK
	})
	e.relay.GiveUp = time.Hour
	e.round()
	e.due()
	e.round()
	if h := e.endpoint(); h.Dropped != 0 || h.Cursor >= int64(want[0]) {
		t.Fatalf("gave up too early: %+v", h)
	}
	e.exec(`UPDATE webhook_endpoint SET first_failed_at = now() - interval '2 hours', next_attempt_at = now()`)
	e.round()
	if h := e.endpoint(); h.Dropped != 1 || h.Cursor != int64(want[0]) || h.Status != "failing" || h.Attempts != 0 {
		t.Fatalf("after giving up: %+v", h)
	}
	e.round()
	if got := e.rc.seqs(t); !slices.Equal(got, want[1:]) {
		t.Fatalf("delivered %v, want %v", got, want[1:])
	}
	if h := e.endpoint(); h.Status != "active" || h.Dropped != 1 {
		t.Fatalf("after recovery: %+v", h)
	}
}

// TestRelayTurnBudget: a turn that has used its time leaves the rest for later turns, losing and repeating nothing.
func TestRelayTurnBudget(t *testing.T) {
	e := newEnv(t)
	e.change("acme")
	want := e.feed()
	e.relay.Budget = time.Nanosecond
	for i := range want {
		e.round()
		if got := e.rc.seqs(t); !slices.Equal(got, want[:i+1]) {
			t.Fatalf("turn %d delivered %v", i+1, got)
		}
	}
	if h := e.endpoint(); h.Delivered != int64(len(want)) {
		t.Fatalf("endpoint: %+v", h)
	}
}

// TestRelayStoppingIsNotAFailure: stopping maturad records what the receiver accepted and charges it no failure.
func TestRelayStoppingIsNotAFailure(t *testing.T) {
	e := newEnv(t)
	e.change("acme")
	want := e.feed()
	run, stop := context.WithCancel(ctx)
	defer stop()
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	e.rc.set(nil)
	inner := e.rc
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.mu.Lock()
		n := len(inner.got)
		inner.mu.Unlock()
		if n == 1 { // the second event: the relay is stopped while it is in flight
			_, _ = io.Copy(io.Discard, r.Body)
			stop()
			select {
			case <-r.Context().Done():
			case <-block:
			}
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	url := srv.URL
	if _, err := e.st.UpdateWebhook(ctx, operator, "devflow", e.hook.ID, store.WebhookPatch{URL: &url}); err != nil {
		t.Fatal(err)
	}
	_ = e.relay.Round(run)
	h := e.endpoint()
	if h.Delivered != 1 || h.Cursor != int64(want[0]) || h.Attempts != 0 || h.LastError != nil {
		t.Fatalf("after stopping: %+v", h)
	}
}

// TestRelayWithoutTheSigningKey: an endpoint whose secret does not open is sent nothing and shown failing; no event
// is skipped.
func TestRelayWithoutTheSigningKey(t *testing.T) {
	e := newEnv(t)
	e.change("acme")
	want := e.feed()
	other, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{6}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.relay.Keys = other
	e.round()
	h := e.endpoint()
	if e.rc.calls != 0 || h.Status != "failing" || h.LastError == nil || !strings.Contains(*h.LastError, "signing secret") ||
		h.Cursor != e.hook.Cursor || h.Attempts != 1 {
		t.Fatalf("%d calls, %+v", e.rc.calls, h)
	}
	e.relay.Keys = e.keys
	e.due()
	e.round()
	if got := e.rc.seqs(t); !slices.Equal(got, want) {
		t.Fatalf("delivered %v, feed %v", got, want)
	}
}

// TestRelayRun: the leading relay delivers changes as they come, prunes rows past the feed horizon and returns when
// told to, releasing the lock.
func TestRelayRun(t *testing.T) {
	e := newEnv(t)
	e.change("old")
	e.round()
	old := len(e.rc.seqs(t))
	e.exec(`UPDATE outbox SET created_at = now() - interval '40 days'`)
	e.relay.Interval = 10 * time.Millisecond
	run, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() { e.relay.Run(run); close(done) }()
	e.change("new")
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !ok(); {
			if time.Now().After(end) {
				t.Fatal("timed out: " + what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	until("delivery", func() bool { return len(e.rc.seqs(t)) > old+1 })
	until("prune", func() bool {
		var n int
		if err := e.su.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE created_at < now() - interval '30 days'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 0
	})
	stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	if got := e.rc.seqs(t); !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) {
		t.Fatalf("order: %v", got)
	}
	_, release, ok, err := e.st.TryLeader(ctx, 7351003)
	if err != nil || !ok {
		t.Fatalf("the leader lock was not released: %v %v", ok, err)
	}
	release()
}
