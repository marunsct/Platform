// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/datamap"
)

// clock is a time the test sets. The agent may ask for it from a goroutine of its database driver.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func asked(h http.Handler, path string) (int, string) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

// The agent is healthy while its own loop moves, whether or not maturad answers; that the feed cannot be read is
// said by /readyz and a metric.
func TestAgentHealthIsItsOwn(t *testing.T) {
	f := newFakeMatura(t, uuid.New())
	c := &clock{at: time.Now()}
	a, err := newAgent(agentOpts{base: f.srv.URL, app: "projects", clientID: "projects", secret: "app-secret-w8",
		interval: 30 * time.Second, statement: time.Minute}, slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	a.now = c.now
	h := a.handler()
	a.alive()
	want := func(path string, code int) {
		t.Helper()
		if got, body := asked(h, path); got != code {
			t.Fatalf("%s: %d %q, want %d", path, got, body, code)
		}
	}
	want("/healthz", http.StatusOK)
	want("/readyz", http.StatusServiceUnavailable) // the feed was not read yet
	a.readFeed(context.Background(), "")
	want("/readyz", http.StatusOK)
	if _, m := asked(h, "/metrics"); !strings.Contains(m, "matura_agent_feed_ok 1\n") {
		t.Fatalf("metrics:\n%s", m)
	}

	f.srv.Close() // maturad is gone, and stays gone for longer than the agent may be silent
	for range 10 {
		c.pass(time.Minute)
		a.readFeed(context.Background(), "")
	}
	want("/healthz", http.StatusOK)
	want("/readyz", http.StatusServiceUnavailable)
	if _, m := asked(h, "/metrics"); !strings.Contains(m, "matura_agent_feed_ok 0\n") {
		t.Fatalf("metrics:\n%s", m)
	}

	// silent for three times the longest thing it waits for (here the statement timeout)
	c.pass(3 * time.Minute)
	want("/healthz", http.StatusOK)
	c.pass(time.Second)
	want("/healthz", http.StatusServiceUnavailable)
	a.alive()
	want("/healthz", http.StatusOK)
}

// slowStatements lets a minute pass at every statement and asks for the agent's health before the agent hears of it.
type slowStatements struct {
	statementsAlive
	statement func()
}

func (s slowStatements) TraceQueryStart(ctx context.Context, c *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	s.statement()
	return s.statementsAlive.TraceQueryStart(ctx, c, q)
}

// A deletion that takes far longer than ten intervals keeps the agent healthy, since each statement and batch counts.
func TestAgentIsHealthyDuringALongDeletion(t *testing.T) {
	w := newAgentWorld(t)
	c := &clock{at: time.Now()}
	began := c.now()
	a, err := newAgent(agentOpts{base: w.fake.srv.URL, app: "projects", clientID: "projects", secret: "app-secret-w8",
		roots: map[string]string{"projects": filepath.Join(w.base, "projects"), "tenants": filepath.Join(w.base, "tenants")},
		login: "delete", interval: 30 * time.Second, statement: 30 * time.Second, budget: time.Hour, batch: 1,
		dbURL: func() (string, error) { return w.deleteURL, nil }}, slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	a.now = c.now
	h := a.handler()
	unhealthy := 0
	a.connect = func(ctx context.Context) (*pgx.Conn, error) {
		cfg, err := pgx.ParseConfig(w.deleteURL)
		if err != nil {
			return nil, err
		}
		cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
		cfg.Tracer = slowStatements{statementsAlive{a}, func() {
			c.pass(time.Minute)
			if code, _ := asked(h, "/healthz"); code != http.StatusOK {
				unhealthy++
			}
		}}
		return pgx.ConnectConfig(ctx, cfg)
	}
	a.alive()
	done, err := a.handle(context.Background(), w.orgA, io.Discard)
	if err != nil || !done || w.rows(w.orgA) != 0 {
		t.Fatalf("the deletion: %v %v, %d rows left", done, err, w.rows(w.orgA))
	}
	if took := c.now().Sub(began); took < 10*a.o.interval {
		t.Fatalf("the deletion took %s: the test proves nothing", took)
	}
	if unhealthy != 0 {
		t.Fatalf("unhealthy at %d statements of a deletion that went on", unhealthy)
	}
}

// A login the database does not hold to row-level security is refused before anything is removed, for an
// organisation's deletion and for a person's erasure.
func TestAgentRefusesAPowerfulLogin(t *testing.T) {
	for _, power := range []string{"superuser", "bypassrls"} {
		t.Run(power, func(t *testing.T) {
			w := newAgentWorld(t)
			login, err := url.Parse(w.deleteURL)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.app.Exec(context.Background(), "ALTER ROLE "+login.User.Username()+" "+power); err != nil {
				t.Fatal(err)
			}
			code, out, errs := w.agent("--once")
			if code != 1 || !strings.Contains(errs, "code="+power) {
				t.Fatalf("exit %d\n%s\n%s", code, out, errs)
			}
			w.untouched(t)

			for i := range w.fake.mp.Tables {
				if strings.HasSuffix(w.fake.mp.Tables[i].Name, ".project") {
					w.fake.mp.Tables[i].Person = &datamap.Person{Column: "id", Erase: datamap.EraseDelete}
				}
			}
			w.fake.retiring, w.fake.state = nil, "ready"
			w.fake.erasures = []map[string]any{{"run_id": uuid.New(), "tenant_id": w.orgA, "service": "main",
				"person_id": uuid.New()}}
			code, out, errs = w.agent("--once")
			if code != 1 || !strings.Contains(errs, "code="+power) || len(w.fake.reports) != 0 {
				t.Fatalf("the erasure: exit %d\n%s\n%s", code, out, errs)
			}
		})
	}
}
