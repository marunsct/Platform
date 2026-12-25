// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// approvalServer answers a read with the next of states (the last one repeats; "503" is a status, "broken" a broken
// connection), and :use with use.
type approvalServer struct {
	*httptest.Server
	mu     sync.Mutex
	states []string
	use    int
	calls  []string
	bodies []map[string]any
	keys   []string
}

func newApprovalServer(t *testing.T, use int, states ...string) (*approvalServer, *matura.Client) {
	s := &approvalServer{states: states, use: use}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.calls = append(s.calls, r.Method+" "+r.URL.EscapedPath())
		s.bodies, s.keys = append(s.bodies, body), append(s.keys, r.Header.Get("Idempotency-Key"))
		switch {
		case strings.HasSuffix(r.URL.Path, ":use"):
			w.WriteHeader(s.use)
			_, _ = io.WriteString(w, `{"type": "urn:matura:problem:approval-not-usable", "state": "used"}`)
			return
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id": "run-42", "state": "pending", "expires_at": "2026-12-25T10:00:00Z"}`)
			return
		}
		state := s.states[0]
		if len(s.states) > 1 {
			s.states = s.states[1:]
		}
		switch state {
		case "503", "404":
			w.WriteHeader(map[string]int{"503": 503, "404": 404}[state])
		case "broken":
			panic(http.ErrAbortHandler)
		default:
			_, _ = io.WriteString(w, `{"id": "run-42", "state": "`+state+`"}`)
		}
	}))
	t.Cleanup(s.Close)
	c := matura.NewClient(s.URL, "notes", "s")
	c.MaxRetries = -1
	return s, c
}

func (s *approvalServer) count() (all, uses int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if strings.HasSuffix(c, ":use") {
			uses++
		}
	}
	return len(s.calls), uses
}

func TestApprovalCalls(t *testing.T) {
	s, c := newApprovalServer(t, http.StatusOK, "pending")
	ctx := context.Background()
	r := matura.ApprovalRequest{ID: "run-42", Person: "ana", Agent: "bot", Permission: "note.send", Summary: "Send the report"}
	if a, err := c.RequestApproval(ctx, "notes", "t1", r); err != nil || a.State != matura.ApprovalPending || a.ExpiresAt.IsZero() {
		t.Fatalf("%v %v", a, err)
	}
	r.ExpiresIn = 3600
	if _, err := c.RequestApproval(ctx, "notes", "t1", r); err != nil {
		t.Fatal(err)
	}
	if a, err := c.Approval(ctx, "notes", "t1", "run-42"); err != nil || a.State != "pending" {
		t.Fatalf("%v %v", a, err)
	}
	if _, err := c.UseApproval(ctx, "notes", "t1", "a/b"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"POST /v1/apps/notes/tenants/t1/approvals", "POST /v1/apps/notes/tenants/t1/approvals",
		"GET /v1/apps/notes/tenants/t1/approvals/run-42", "POST /v1/apps/notes/tenants/t1/approvals/a%2Fb:use"}; !reflect.DeepEqual(s.calls, want) {
		t.Errorf("calls: %q", s.calls)
	}
	want := map[string]any{"id": "run-42", "person_id": "ana", "agent_id": "bot", "permission": "note.send", "summary": "Send the report"}
	if !reflect.DeepEqual(s.bodies[0], want) || s.bodies[1]["expires_in"] != 3600.0 {
		t.Errorf("bodies: %v", s.bodies)
	}
	if s.keys[3] == "" {
		t.Error("a repeat of the use after a broken connection would be a second one")
	}
}

func TestApproved(t *testing.T) {
	matura.SetApprovalPoll(t, 10*time.Millisecond)
	for name, tc := range map[string]struct {
		use    int
		states []string
		want   bool
		uses   int
		fails  bool
	}{
		"approved":          {200, []string{"pending", "503", "broken", "approved"}, true, 1, false},
		"refused":           {200, []string{"pending", "refused"}, false, 0, false},
		"ran out":           {200, []string{"expired"}, false, 0, false},
		"used":              {200, []string{"used"}, false, 0, false},
		"used by another":   {409, []string{"approved"}, false, 1, false},
		"not known if used": {500, []string{"approved"}, false, 1, true},
		"no such request":   {200, []string{"404"}, false, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newApprovalServer(t, tc.use, tc.states...)
			got, err := c.Approved(context.Background(), "notes", "t1", "run-42", nil)
			if _, uses := s.count(); got != tc.want || (err != nil) != tc.fails || uses != tc.uses {
				t.Errorf("got %v, %v after %d uses", got, err, uses)
			}
		})
	}
	s, c := newApprovalServer(t, 200, "pending")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got, err := c.Approved(ctx, "notes", "t1", "run-42", nil); got || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("after the context ended: %v %v", got, err)
	}
	if _, uses := s.count(); uses != 0 {
		t.Error("used without an answer")
	}
}

func TestApprovedWakesOnTheEvent(t *testing.T) {
	matura.SetApprovalPoll(t, 300*time.Millisecond)
	s, c := newApprovalServer(t, 200, "pending", "pending", "approved")
	decided := make(chan struct{})
	close(decided) // stays readable, and must not make it ask without a pause
	began := time.Now()
	got, err := c.Approved(context.Background(), "notes", "t1", "run-42", decided)
	if took := time.Since(began); !got || err != nil || took < 290*time.Millisecond || took > 580*time.Millisecond {
		t.Errorf("%v %v after %v", got, err, took)
	}
	if all, _ := s.count(); all != 4 {
		t.Errorf("%d calls", all)
	}
}
