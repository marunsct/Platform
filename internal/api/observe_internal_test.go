// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// A panic after the response started cannot become a 500: the connection is dropped so the caller sees a failure.
func TestPanicAfterTheResponseStarted(t *testing.T) {
	var logs bytes.Buffer
	s := New(nil, nil, nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	srv := httptest.NewServer(s.observe(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("half"))
		w.(http.Flusher).Flush()
		panic("midway")
	})))
	res, err := http.Get(srv.URL)
	if err == nil {
		_, err = io.ReadAll(res.Body)
		res.Body.Close()
	}
	srv.Close() // waits for the handler
	if err == nil {
		t.Fatal("the cut-off response looked complete")
	}
	if out := logs.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"aborted":true`) ||
		!strings.Contains(out, `"panic":"midway"`) {
		t.Fatalf("log: %s", out)
	}
}

func TestPanicReleasesTheIdempotencyKey(t *testing.T) {
	s := New(store.New(testdb.New(t)), nil, nil, nil)
	runs := 0
	caller := ids.New()
	h := s.observe(s.idempotent(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		runs++
		panic("again")
	})))
	for range 2 {
		r := httptest.NewRequest("POST", "/v1/tenants", strings.NewReader("{}"))
		r.Header.Set("Idempotency-Key", "k1")
		// every route behind this middleware is authenticated, and a caller reaches only its own keys
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, Principal{UserID: caller}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status %d %s", w.Code, w.Body)
		}
	}
	if runs != 2 {
		t.Fatalf("the retry ran %d times", runs)
	}
}
