// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturatest"
)

func TestMiddlewareAndRequire(t *testing.T) {
	iss := newIssuer(t)
	var recorded []string
	mw := matura.Middleware(iss.Verifier(), matura.OnPrincipal(func(r *http.Request, p *matura.Principal) error {
		recorded = append(recorded, p.UserID)
		if p.UserID == "broken" {
			return errors.New("db down")
		}
		return nil
	}))
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := matura.PrincipalFrom(r.Context())
		_, _ = w.Write([]byte(p.TenantID))
	})
	mux := http.NewServeMux()
	mux.Handle("GET /notes", mw(matura.RequirePermission("note.read")(ok)))
	mux.Handle("POST /notes", mw(matura.RequireTenant()(matura.RequirePermission("note.read", "note.write")(ok))))
	mux.Handle("GET /admin", mw(matura.RequireTenantRole("owner", "admin")(ok)))
	mux.Handle("GET /editors", mw(matura.RequireRole("editor")(ok)))
	mux.Handle("GET /bare", matura.RequirePermission("x")(ok))

	reader := mustToken(t, iss, maturatest.TokenOptions{UserID: U1, TenantID: T1, Perms: []string{"note.read"}})
	admin := mustToken(t, iss, maturatest.TokenOptions{UserID: U1, TenantID: T1, TenantRoles: []string{"admin"},
		Roles: []string{"editor"}, Perms: []string{"*"}})
	noTenant := mustToken(t, iss, maturatest.TokenOptions{UserID: U1, Perms: []string{"*"}})
	broken := mustToken(t, iss, maturatest.TokenOptions{UserID: "broken"})
	cases := []struct {
		method, path, token string
		want                int
	}{
		{"GET", "/notes", "", 401},
		{"GET", "/notes", "not-a-token", 401},
		{"GET", "/notes", reader, 200},
		{"POST", "/notes", reader, 403},
		{"POST", "/notes", admin, 200},
		{"POST", "/notes", noTenant, 403},
		{"GET", "/admin", reader, 403},
		{"GET", "/admin", admin, 200},
		{"GET", "/editors", reader, 403},
		{"GET", "/editors", admin, 200},
		{"GET", "/bare", admin, 401},
		{"GET", "/notes", broken, 500},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s %s: %d %s, want %d", c.method, c.path, w.Code, w.Body, c.want)
		}
		if c.want == 200 && w.Body.String() != T1 {
			t.Errorf("%s %s: body %q", c.method, c.path, w.Body)
		}
		if c.want >= 400 && w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s %s: content type %q", c.method, c.path, w.Header().Get("Content-Type"))
		}
		if c.want == 401 && !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Bearer") {
			t.Errorf("%s %s: no WWW-Authenticate", c.method, c.path)
		}
	}
	if len(recorded) == 0 {
		t.Fatal("OnPrincipal not called")
	}
}

// What the receiver does with Apply's answer; the contract tables' receiver is tested in maturapg.
func TestWebhookHandlerAnswers(t *testing.T) {
	now := time.Unix(1792140360, 0)
	var applied []string
	var logged []error
	var fail error
	h := matura.NewWebhookHandler("whsec_a", func(_ context.Context, e *matura.Event) error {
		applied = append(applied, e.ID)
		return fail
	})
	h.Now, h.MaxBytes = func() time.Time { return now }, 200
	h.OnError = func(_ *http.Request, err error) { logged = append(logged, err) }
	body, hdr, err := maturatest.SignedEvent([]byte("whsec_a"), map[string]any{"id": "evt_1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	send := func(body []byte) int {
		r := httptest.NewRequest(http.MethodPost, "/matura/events", bytes.NewReader(body))
		r.Header = hdr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for _, c := range []struct {
		err  error
		want int
	}{
		{nil, 204},
		{fmt.Errorf("%w: no", matura.ErrInvalidEvent), 400},
		{fmt.Errorf("%w: no", matura.ErrNotRouted), 400},
		{errors.New("database down"), 500},
	} {
		if fail = c.err; send(body) != c.want {
			t.Errorf("Apply returning %v: want %d", c.err, c.want)
		}
	}
	if got := send(append(body, ' ')); got != 401 {
		t.Errorf("changed body: %d", got)
	}
	if got := send(bytes.Repeat([]byte("x"), 201)); got != 413 {
		t.Errorf("large body: %d", got)
	}
	if len(applied) != 4 || len(logged) != 1 {
		t.Fatalf("applied %v, logged %v", applied, logged)
	}
	h.Apply = nil
	if got := send(body); got != 500 {
		t.Errorf("without Apply: %d", got)
	}
}

// A webhook receiver needs a secret: the setting that holds it may be missing.
func TestWebhookHandlerNeedsASecret(t *testing.T) {
	func() {
		defer func() {
			if recover() == nil {
				t.Error("NewWebhookHandler took an empty secret")
			}
		}()
		matura.NewWebhookHandler("", func(context.Context, *matura.Event) error { return nil })
	}()
	now := time.Now()
	body, hdr, err := maturatest.SignedEvent(nil, map[string]any{"id": "evt_1"}, now)
	if err != nil {
		t.Fatal(err)
	}
	h := &matura.WebhookHandler{Secrets: [][]byte{nil, {}}, Apply: func(context.Context, *matura.Event) error {
		t.Error("applied an event signed with an empty secret")
		return nil
	}}
	send := func() int {
		r := httptest.NewRequest(http.MethodPost, "/matura/events", bytes.NewReader(body))
		r.Header = hdr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := send(); got != 500 {
		t.Errorf("no secret configured: %d, want 500", got)
	}
	h.Secrets = append(h.Secrets, []byte("whsec_a"))
	if got := send(); got != 401 {
		t.Errorf("signed with an empty secret: %d, want 401", got)
	}
	if err := matura.VerifySignature(nil, hdr.Get("Matura-Signature"), body, now); err == nil {
		t.Error("VerifySignature took an empty secret")
	}
}
