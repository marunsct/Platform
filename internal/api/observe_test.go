// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// logBuffer collects JSON log lines from concurrent requests.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// take returns what was logged since the last call, raw and decoded.
func (b *logBuffer) take(t *testing.T) (string, []map[string]any) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	raw := b.buf.String()
	b.buf.Reset()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not JSON: %s", line)
		}
		out = append(out, m)
	}
	return raw, out
}

type panics struct{}

func (panics) Authenticate(*http.Request) (api.Principal, error) { panic("boom in a handler") }

func TestPanicIsAProblemAndOneLogLine(t *testing.T) {
	logs := &logBuffer{}
	h := api.New(nil, panics{}, nil, slog.New(slog.NewJSONHandler(logs, nil))).Handler()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest("GET", srv.URL+"/v1/tenants?token=SECRET-IN-QUERY", strings.NewReader(`{"p":"SECRET-IN-BODY"}`))
	req.Header.Set("Authorization", "Bearer SECRET-IN-HEADER")
	req.Header.Set("X-Request-Id", "trace-42")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the connection was dropped: %v", err)
	}
	defer res.Body.Close()
	var p map[string]any
	_ = json.NewDecoder(res.Body).Decode(&p)
	if res.StatusCode != 500 || res.Header.Get("Content-Type") != "application/problem+json" ||
		res.Header.Get("X-Request-Id") != "trace-42" || p["type"] != "https://matura.dev/problems/internal" ||
		strings.Contains(p["detail"].(string), "boom") {
		t.Fatalf("response: %d %v %v", res.StatusCode, res.Header, p)
	}
	raw, lines := logs.take(t)
	if len(lines) != 1 {
		t.Fatalf("%d lines:\n%s", len(lines), raw)
	}
	l := lines[0]
	if l["msg"] != "request" || l["level"] != "ERROR" || l["request_id"] != "trace-42" || l["route"] != "/v1/tenants" ||
		l["method"] != "GET" || l["status"] != 500.0 || l["panic"] != "boom in a handler" || l["duration_ms"] == nil ||
		!strings.Contains(l["stack"].(string), "observe_test.go") {
		t.Fatalf("line: %v", l)
	}
	if strings.Contains(raw, "SECRET") || strings.Count(raw, `"request_id"`) != 1 {
		t.Fatalf("log holds a query, token or body, or repeats the id:\n%s", raw)
	}
}

func TestAccessLog(t *testing.T) {
	logs := &logBuffer{}
	keys, err := secrets.NewLocal("BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(store.New(testdb.New(t)), api.DevAuthenticator{}, keys,
		slog.New(slog.NewJSONHandler(logs, nil)))
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	user := client{t: t, srv: srv, user: ids.New()}
	tenant := user.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})
	tid := tenant["id"].(string)
	logs.take(t)

	one := func(what string, want map[string]any) {
		t.Helper()
		raw, lines := logs.take(t)
		if len(lines) != 1 {
			t.Fatalf("%s: %d lines:\n%s", what, len(lines), raw)
		}
		for k, v := range want {
			if lines[0][k] != v {
				t.Errorf("%s: %s = %v, want %v (%s)", what, k, lines[0][k], v, raw)
			}
		}
		if id, _ := lines[0]["request_id"].(string); !strings.HasPrefix(id, "req_") {
			t.Errorf("%s: request id %q", what, id)
		}
		if strings.Contains(raw, "SECRET") {
			t.Errorf("%s: logged what it must not: %s", what, raw)
		}
	}
	user.must(http.StatusOK, "GET", "/v1/tenants/"+tid+"/members?q=SECRET", nil)
	one("a member", map[string]any{"route": "/v1/tenants/{tid}/members", "status": 200.0, "tenant": tid,
		"principal_kind": "user", "principal_id": user.user.String(), "level": "INFO"})
	client{t: t, srv: srv}.must(http.StatusUnauthorized, "GET", "/v1/tenants/"+tid, nil)
	one("nobody", map[string]any{"route": "/v1/tenants/{tid}", "status": 401.0, "principal_id": nil, "tenant": nil})
	client{t: t, srv: srv}.must(http.StatusNotFound, "GET", "/nothing/SECRET", nil)
	one("no route", map[string]any{"route": "unmatched", "status": 404.0})

	// successful probes stay out of the log
	client{t: t, srv: srv}.must(http.StatusNoContent, "GET", "/healthz/live", nil)
	if raw, _ := logs.take(t); raw != "" {
		t.Errorf("probe logged: %s", raw)
	}

	// a SCIM connection and an app are named by their ids
	made := user.must(http.StatusCreated, "POST", "/v1/tenants/"+tid+"/scim/tokens", map[string]any{"name": "okta"})
	logs.take(t)
	req, _ := http.NewRequest("GET", srv.URL+"/scim/v2/tenants/"+tid+"/Users", nil)
	req.Header.Set("Authorization", "Bearer "+made["token"].(string))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	one("scim", map[string]any{"route": "/scim/v2/tenants/{tid}/Users", "status": 200.0, "tenant": tid,
		"principal_kind": "directory", "principal_id": made["id"]})
}
