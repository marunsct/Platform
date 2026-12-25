// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

var apiKey, otherKey = "mk_" + strings.Repeat("a", 43), "mk_" + strings.Repeat("b", 43)

// keyServer is maturad's side of api-keys:verify.
type keyServer struct {
	*httptest.Server
	answer map[string]any // for apiKey; nil: not active
	status int
	asked  []string
	now    time.Time
}

func newKeyServer(t *testing.T) *keyServer {
	s := &keyServer{status: 200, now: time.Unix(1_000_000, 0), answer: map[string]any{"active": true, "ttl": 60,
		"principal": map[string]any{"sub": "u1", "kind": "human", "email": "ana@acme.example", "name": "Ana Ito", "tid": "t1",
			"tenant": "acme", "wid": "w1", "troles": []string{}, "roles": []string{}, "perms": []string{"note.read"},
			"acr": "2", "amr": []string{"mfa"}, "act": map[string]any{"sub": "a1"}, // which maturad never sends
			"api_key": map[string]any{"id": "k1", "name": "nightly export", "expires_at": "2027-03-01T10:00:00.123456Z"}}}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		if r.Method+" "+r.URL.Path != "POST /v1/apps/notes/api-keys:verify" || id != "notes" || secret != "s" ||
			r.Header.Get("Idempotency-Key") != "" {
			t.Errorf("asked %s %s as %s, %v", r.Method, r.URL.Path, id, r.Header)
		}
		var in struct{ Key string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		s.asked = append(s.asked, in.Key)
		w.WriteHeader(s.status)
		if s.status == 200 && in.Key == apiKey && s.answer != nil {
			_ = json.NewEncoder(w).Encode(s.answer)
			return
		}
		fmt.Fprint(w, `{"active":false}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *keyServer) keys() *matura.APIKeys {
	k := matura.NewAPIKeys(matura.NewClient(s.URL, "notes", "s"), "notes")
	k.Now = func() time.Time { return s.now }
	return k
}

func TestAPIKeyPrincipal(t *testing.T) {
	p, err := newKeyServer(t).keys().Verify(t.Context(), apiKey)
	if err != nil {
		t.Fatal(err)
	}
	if p.UserID != "u1" || p.TenantID != "t1" || p.TenantSlug != "acme" || p.WorkspaceID != "w1" || p.Kind != "human" ||
		!slices.Equal(p.Permissions, []string{"note.read"}) || p.MFA || p.Actor != nil {
		t.Errorf("principal: %+v", p)
	}
	if k := p.APIKey; k == nil || k.ID != "k1" || k.Name != "nightly export" || k.ExpiresAt.Year() != 2027 {
		t.Errorf("key: %+v", p.APIKey)
	}
}

func TestAPIKeysAreKept(t *testing.T) {
	s := newKeyServer(t)
	keys := s.keys()
	keys.MaxEntries = 3
	verify := func(key string, want error) {
		t.Helper()
		if _, err := keys.Verify(t.Context(), key); !errors.Is(err, want) {
			t.Errorf("%.6s: %v, want %v", key, err, want)
		}
	}
	asked := func(want int) {
		t.Helper()
		if len(s.asked) != want {
			t.Errorf("asked %d times, want %d", len(s.asked), want)
		}
	}
	verify(apiKey, nil)
	verify(otherKey, matura.ErrInvalidAPIKey)
	s.now = s.now.Add(10*time.Second - 1)
	verify(apiKey, nil)
	verify(otherKey, matura.ErrInvalidToken)
	asked(2)
	s.now = s.now.Add(1)
	verify(otherKey, matura.ErrInvalidAPIKey)
	asked(3)
	for i := range 10 { // which push out no working key
		verify(fmt.Sprintf("mk_%043d", i), matura.ErrInvalidAPIKey)
	}
	verify(apiKey, nil)
	asked(13)
	s.now = s.now.Add(50 * time.Second)
	revoked := s.answer
	s.answer = nil
	verify(apiKey, matura.ErrInvalidAPIKey)
	asked(14)

	s.answer, revoked["ttl"] = revoked, 5
	s.now = s.now.Add(time.Minute)
	verify(apiKey, nil)
	s.now = s.now.Add(5 * time.Second)
	verify(apiKey, nil) // asked again: no longer than maturad says
	asked(16)
	for _, v := range []string{"", "mk_", apiKey + "a", apiKey[:45] + "!", apiKey + "\n", "eyJhbGciOi.x.y"} {
		verify(v, matura.ErrInvalidAPIKey)
	}
	asked(16)
}

// Nothing older is used while maturad is away, and an answer that makes no sense accepts nobody.
func TestAPIKeysUnavailable(t *testing.T) {
	for _, status := range []int{401, 429, 500, 503} {
		s := newKeyServer(t)
		keys := s.keys()
		if _, err := keys.Verify(t.Context(), apiKey); err != nil {
			t.Fatal(err)
		}
		s.status = status
		s.now = s.now.Add(time.Minute)
		_, err := keys.Verify(t.Context(), apiKey)
		if !errors.Is(err, matura.ErrAPIKeysUnavailable) || errors.Is(err, matura.ErrInvalidToken) ||
			strings.Contains(err.Error(), apiKey) || len(s.asked) != 2 {
			t.Errorf("%d: %v after %d requests", status, err, len(s.asked))
		}
	}
	s := newKeyServer(t)
	for _, answer := range []map[string]any{{}, {"active": true}, {"active": true, "ttl": 60, "principal": map[string]any{"sub": "u1"}}} {
		s.answer = answer
		if _, err := s.keys().Verify(t.Context(), apiKey); !errors.Is(err, matura.ErrAPIKeysUnavailable) {
			t.Errorf("%v: %v", answer, err)
		}
	}
	keys := s.keys()
	s.Close()
	if _, err := keys.Verify(t.Context(), apiKey); !errors.Is(err, matura.ErrAPIKeysUnavailable) {
		t.Errorf("no connection: %v", err)
	}
}
