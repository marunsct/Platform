// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

type auditAnswer struct {
	status int
	header map[string]string
	body   string
}

type auditRequest struct{ path, key, body string }

// auditServer records what it is sent; it answers from answers first, then 200.
type auditServer struct {
	*httptest.Server
	mu       sync.Mutex
	answers  []auditAnswer
	requests []auditRequest
	hold     chan struct{}
}

func newAuditServer(t *testing.T, answers ...auditAnswer) *auditServer {
	s := &auditServer{answers: answers}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		hold := s.hold
		s.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, auditRequest{r.URL.Path, r.Header.Get("Idempotency-Key"), string(b)})
		answer := auditAnswer{status: http.StatusOK, body: `{"recorded": 1}`}
		if len(s.answers) > 0 {
			answer, s.answers = s.answers[0], s.answers[1:]
		}
		for k, v := range answer.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *auditServer) seen() []auditRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (r auditRequest) ids(t *testing.T) string {
	t.Helper()
	var in struct{ Events []matura.AuditEvent }
	if err := json.Unmarshal([]byte(r.body), &in); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(in.Events))
	for i, e := range in.Events {
		ids[i] = e.ID
	}
	return strings.Join(ids, ",")
}

func (s *auditServer) queue(log io.Writer) *matura.AuditQueue {
	q := matura.NewAuditQueue(matura.NewClient(s.URL, "notes", "s"), "notes")
	q.Logger = slog.New(slog.NewTextHandler(log, nil))
	q.SetTimings(50*time.Millisecond, 300*time.Millisecond, 20*time.Millisecond, 50*time.Millisecond)
	return q
}

func (s *auditServer) until(t *testing.T, n int) []auditRequest {
	t.Helper()
	for range 1000 {
		if seen := s.seen(); len(seen) >= n {
			return seen
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%d requests, want %d", len(s.seen()), n)
	return nil
}

func TestRecordAudit(t *testing.T) {
	srv := newAuditServer(t)
	c, ctx := matura.NewClient(srv.URL, "notes", "s"), context.Background()
	events := []matura.AuditEvent{{ID: "run-1", Name: "note.exported", Summary: "Exported", For: "ana", Agent: "bot", Outcome: "refused",
		Time: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), Data: map[string]any{"n": 12}}, {ID: "run-2", Name: "note.read"}}
	for _, call := range []struct {
		tenant string
		events []matura.AuditEvent
	}{{"t1", events}, {"t1", events}, {"t2", events}, {"t1", events[:1]}} {
		if err := c.RecordAudit(ctx, "notes", call.tenant, call.events); err != nil {
			t.Fatal(err)
		}
	}
	seen := srv.seen()
	if seen[0].path != "/v1/apps/notes/tenants/t1/audit" || seen[0].body != `{"events":[{"id":"run-1","name":"note.exported",`+
		`"summary":"Exported","for":"ana","agent":"bot","outcome":"refused","time":"2026-12-25T10:00:00Z","data":{"n":12}},`+
		`{"id":"run-2","name":"note.read"}]}` {
		t.Errorf("request: %+v", seen[0])
	}
	if len(seen[0].key) != 64 || seen[0].key != seen[1].key || seen[0].key == seen[2].key || seen[0].key == seen[3].key {
		t.Errorf("keys: %v", seen)
	}
	srv.answers = []auditAnswer{{422, nil, `{"type": "urn:matura:problem:invalid", "detail": "events[0].name"}`}}
	var refused *matura.APIError
	if err := c.RecordAudit(ctx, "notes", "t1", events); !errors.As(err, &refused) || refused.Problem != "invalid" {
		t.Errorf("a refusal: %v", err)
	}
}

func TestAuditQueueSendsBatches(t *testing.T) {
	srv := newAuditServer(t)
	srv.hold = make(chan struct{})
	q := srv.queue(io.Discard)
	data := map[string]any{"n": 1}
	for i := range 60 {
		q.Add("t1", matura.AuditEvent{ID: strconv.Itoa(i), Name: "note.read", Data: data})
	}
	data["n"] = 2
	q.Add("t2", matura.AuditEvent{Name: "note.read"})
	if n := len(srv.seen()); n != 0 {
		t.Fatalf("%d requests while maturad does not answer", n)
	}
	close(srv.hold)
	srv.until(t, 3)
	if err := q.Close(context.Background()); err != nil || q.Dropped() != 0 {
		t.Fatalf("close: %v, %d dropped", err, q.Dropped())
	}
	var ids []string
	for _, r := range srv.seen() {
		if strings.Contains(r.body, `"n":2`) {
			t.Error("an event was changed after it was added")
		}
		if strings.Contains(r.path, "/t1/") {
			ids = append(ids, strings.Split(r.ids(t), ",")...)
		} else if r.ids(t) == "" || !strings.Contains(r.body, `"time":"`) {
			t.Errorf("an event without an id or a time: %s", r.body)
		}
	}
	if len(srv.seen()) != 3 || len(ids) != 60 || ids[0] != "0" || ids[59] != "59" {
		t.Errorf("%d requests with %v", len(srv.seen()), ids)
	}
}

func TestAuditQueueRetriesTheSameBatch(t *testing.T) {
	srv := newAuditServer(t, auditAnswer{status: 503}, auditAnswer{429, map[string]string{"Retry-After": "0"}, ""},
		auditAnswer{409, nil, `{"type": "urn:matura:problem:idempotency-in-flight"}`}, auditAnswer{status: 500})
	q := srv.queue(io.Discard)
	q.Add("t1", matura.AuditEvent{ID: "1", Name: "a"})
	srv.until(t, 1)
	q.Add("t1", matura.AuditEvent{ID: "2", Name: "a"}) // goes with the next batch
	seen := srv.until(t, 6)
	for i, r := range seen[:5] {
		if r != seen[0] || r.ids(t) != "1" {
			t.Errorf("attempt %d: %+v", i+1, r)
		}
	}
	if seen[5].ids(t) != "2" || seen[5].key == seen[0].key {
		t.Errorf("the next batch: %+v", seen[5])
	}
	if err := q.Flush(context.Background()); err != nil || q.Dropped() != 0 {
		t.Errorf("flush: %v, %d dropped", err, q.Dropped())
	}
}

func TestAuditQueueDropsWhatIsRefused(t *testing.T) {
	srv := newAuditServer(t, auditAnswer{422, nil, `{"detail": "events[1].summary must be on one line", "event": 1}`})
	var log bytes.Buffer
	q, ctx := srv.queue(&log), context.Background()
	for i := range 3 {
		q.Add("t1", matura.AuditEvent{ID: "id-" + strconv.Itoa(i), Name: "a"})
	}
	if err := q.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	seen := srv.seen()
	if len(seen) != 2 || seen[0].ids(t) != "id-0,id-1,id-2" || seen[1].ids(t) != "id-0,id-2" || q.Dropped() != 1 ||
		!strings.Contains(log.String(), "id-1") || strings.Contains(log.String(), "id-0") {
		t.Errorf("%v, %d dropped, log %s", seen, q.Dropped(), log.String())
	}
	// an answer that names no event is about the whole batch
	srv.mu.Lock()
	srv.answers = []auditAnswer{{409, nil, `{"type": "urn:matura:problem:tenant-suspended"}`}}
	srv.mu.Unlock()
	q.Add("t1", matura.AuditEvent{ID: "4", Name: "a"})
	q.Add("t1", matura.AuditEvent{ID: "5", Name: "a"})
	if err := q.Flush(ctx); err != nil || q.Dropped() != 3 || len(srv.seen()) != 3 {
		t.Errorf("suspended: %v, %d dropped", err, q.Dropped())
	}
	q.Add("t1", matura.AuditEvent{Name: "a", Data: map[string]any{"n": math.NaN()}})
	q.Add("", matura.AuditEvent{Name: "a"})
	if q.Dropped() != 5 {
		t.Errorf("%d dropped", q.Dropped())
	}
}

func TestAuditQueueIsBounded(t *testing.T) {
	srv := newAuditServer(t, slices.Repeat([]auditAnswer{{status: 503}}, 1000)...)
	var log bytes.Buffer
	q, ctx := srv.queue(&log), context.Background()
	q.SetTimings(time.Hour, time.Second, time.Hour)
	for i := range 1005 {
		q.Add("t1", matura.AuditEvent{ID: strconv.Itoa(i), Name: "a"})
	}
	if q.Dropped() != 5 {
		t.Errorf("%d dropped", q.Dropped())
	}
	if err := q.Flush(ctx); !errors.Is(err, matura.ErrAuditWaiting) {
		t.Errorf("flush while maturad is away: %v", err)
	}
	srv.mu.Lock()
	srv.answers, srv.requests = nil, nil
	srv.mu.Unlock()
	if err := q.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range srv.seen() {
		ids = append(ids, strings.Split(r.ids(t), ",")...)
	}
	if len(srv.seen()) != 20 || len(ids) != 1000 || ids[999] != "999" || strings.Count(log.String(), "full or closed") != 1 {
		t.Errorf("%d requests, %d events; log %s", len(srv.seen()), len(ids), log.String())
	}
}

func TestAuditQueueClose(t *testing.T) {
	srv := newAuditServer(t, auditAnswer{status: 503})
	q, ctx := srv.queue(io.Discard), context.Background()
	q.Add("t1", matura.AuditEvent{ID: "1", Name: "a"})
	if err := q.Close(ctx); err != nil || len(srv.seen()) != 2 {
		t.Errorf("close: %v after %d requests", err, len(srv.seen()))
	}
	q.Add("t1", matura.AuditEvent{ID: "2", Name: "a"})
	if q.Dropped() != 1 {
		t.Errorf("%d dropped after the queue closed", q.Dropped())
	}

	stuck := newAuditServer(t)
	stuck.hold = make(chan struct{}) // maturad does not answer
	defer close(stuck.hold)
	q = stuck.queue(io.Discard)
	q.Add("t1", matura.AuditEvent{ID: "1", Name: "a"})
	begin := time.Now()
	if err := q.Close(ctx); !errors.Is(err, matura.ErrAuditWaiting) || q.Dropped() != 1 || time.Since(begin) > 3*time.Second {
		t.Errorf("close while maturad hangs: %v after %v, %d dropped", err, time.Since(begin), q.Dropped())
	}
}
