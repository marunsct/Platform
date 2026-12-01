// SPDX-License-Identifier: Apache-2.0

package keycloak_test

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

	"github.com/marunsct/Platform/internal/keycloak"
)

// hangingKeycloak answers the token endpoint only once release is closed (or the request ends), and counts the calls.
// Admin calls answer an empty list.
func hangingKeycloak(t *testing.T) (url string, signIns *atomic.Int32, release chan struct{}) {
	t.Helper()
	signIns, release = new(atomic.Int32), make(chan struct{})
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = r.ParseForm() // read the body, so that the server notices a client that has gone
		signIns.Add(1)
		select {
		case <-release:
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":300}`))
		case <-r.Context().Done():
		case <-done:
		}
	}))
	t.Cleanup(func() { close(done); srv.Close() })
	return srv.URL, signIns, release
}

func clientAt(t *testing.T, url string, timeout time.Duration) *keycloak.Client {
	t.Helper()
	c, err := keycloak.New(keycloak.Config{BaseURL: url, Realm: "matura", ClientID: "matura-admin",
		ClientSecret: "secret", Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSlowSignInIsShared: with a Keycloak that does not answer, callers do not take turns at a timeout each: they share
// one sign-in, all fail after about one timeout, and for a moment later callers fail at once.
func TestSlowSignInIsShared(t *testing.T) {
	url, signIns, _ := hangingKeycloak(t)
	const timeout = 500 * time.Millisecond
	c := clientAt(t, url, timeout)
	const callers = 20
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	start := time.Now()
	for range callers {
		wg.Go(func() {
			_, err := c.UserSessions(context.Background(), "u1")
			errs <- err
		})
	}
	wg.Wait()
	if took := time.Since(start); took > 3*timeout {
		t.Errorf("%d calls took %s with a timeout of %s", callers, took, timeout)
	}
	for range callers {
		if err := <-errs; !errors.Is(err, keycloak.ErrUnavailable) {
			t.Fatalf("want ErrUnavailable, got %v", err)
		}
	}
	later := time.Now()
	if _, err := c.UserSessions(context.Background(), "u1"); !errors.Is(err, keycloak.ErrUnavailable) {
		t.Fatalf("just after the failure: %v", err)
	}
	if took := time.Since(later); took > timeout/2 {
		t.Errorf("the failure was not remembered: the next call took %s", took)
	}
	if n := signIns.Load(); n != 1 {
		t.Errorf("%d sign-ins, want 1", n)
	}
	// and it is only remembered for a moment
	time.Sleep(1100 * time.Millisecond)
	if _, err := c.UserSessions(context.Background(), "u1"); !errors.Is(err, keycloak.ErrUnavailable) {
		t.Fatalf("later: %v", err)
	}
	if n := signIns.Load(); n != 2 {
		t.Errorf("%d sign-ins after the pause, want 2", n)
	}
}

// TestWaitingForSignInEndsWithTheContext: a caller waits only as long as its own context allows, and giving up does not
// end the sign-in the others wait for, the caller that started it included.
func TestWaitingForSignInEndsWithTheContext(t *testing.T) {
	url, signIns, release := hangingKeycloak(t)
	c := clientAt(t, url, 30*time.Second)
	first, cancel := context.WithCancel(context.Background())
	started := make(chan error, 1)
	go func() {
		_, err := c.UserSessions(first, "u1")
		started <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); signIns.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no sign-in")
		}
	}
	second := make(chan error, 1)
	go func() {
		_, err := c.UserSessions(context.Background(), "u2")
		second <- err
	}()
	short, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	waited := make(chan error, 1)
	go func() {
		_, err := c.UserSessions(short, "u3")
		waited <- err
	}()
	cancel()
	for name, ch := range map[string]chan error{"the first caller": started, "a caller with a deadline": waited} {
		select {
		case err := <-ch:
			if !errors.Is(err, keycloak.ErrUnavailable) ||
				!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s is still waiting after its context ended", name)
		}
	}
	close(release)
	select {
	case err := <-second:
		if err != nil {
			t.Errorf("the others' sign-in: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the shared sign-in did not end")
	}
	if n := signIns.Load(); n != 1 {
		t.Errorf("%d sign-ins, want 1", n)
	}
}

// TestRefusedTokenSignsInOnce: callers whose token Keycloak refuses at the same time sign in again once between them.
func TestRefusedTokenSignsInOnce(t *testing.T) {
	var signIns atomic.Int32
	var revoked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token") {
			n := signIns.Add(1)
			time.Sleep(50 * time.Millisecond)
			_, _ = w.Write([]byte(`{"access_token":"t` + string(rune('0'+n)) + `","expires_in":300}`))
			return
		}
		if revoked.Load() && r.Header.Get("Authorization") == "Bearer t1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(srv.Close)
	c := clientAt(t, srv.URL, 5*time.Second)
	if _, err := c.UserSessions(context.Background(), "u1"); err != nil {
		t.Fatal(err)
	}
	revoked.Store(true)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := c.UserSessions(context.Background(), "u1"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := signIns.Load(); n != 2 {
		t.Errorf("%d sign-ins, want 2", n)
	}
}
