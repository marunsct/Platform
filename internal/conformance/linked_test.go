// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/resp"
)

// The level 3 checks against a small app with a cache and a worker, on a real Valkey (scripts/test-valkey.sh); skipped
// without one.

// jobLeaks are the mistakes the app can be told to make.
type jobLeaks struct {
	cacheWithoutPrefix bool // caches under a key of its own, not under the tenant's prefix
	tenantInArguments  bool // names the tenant in the task's arguments, not in its header
	sharedRecords      bool // keeps every tenant's task records in one list
	runsAnything       bool // the worker asks nobody whether a task's tenant may run
}

type jobsApp struct {
	*notesApp
	matura string // the checker's address, as MATURA_URL
	leak   jobLeaks

	work func(context.Context, string) // runs one queued task
	last string                        // the tenant of the last task run (the worker's alone)
}

type login struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	KeyPrefix string `json:"key_prefix"`
}

// login asks maturad (the checker) for a binding's credentials; ok is false when it refuses them.
func (a *jobsApp) login(service, tenant string) (login, bool) {
	body := "{}"
	if tenant != "" {
		body = `{"tenant":` + strconv.Quote(tenant) + `}`
	}
	req, _ := http.NewRequest(http.MethodPost, a.matura+"/v1/apps/notes/bindings/"+service+"/credentials",
		strings.NewReader(body))
	req.SetBasicAuth("notes", "secret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return login{}, false
	}
	defer res.Body.Close()
	var l login
	return l, res.StatusCode == http.StatusOK && json.NewDecoder(res.Body).Decode(&l) == nil
}

// run sends one command, logged in.
func run(ctx context.Context, l login, args ...string) (any, error) {
	c, err := resp.Dial(ctx, net.JoinHostPort(l.Host, strconv.Itoa(l.Port)), nil)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if _, err := c.Do(ctx, "AUTH", l.Username, l.Password); err != nil {
		return nil, err
	}
	return c.Do(ctx, args...)
}

func (a *jobsApp) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", a.routes())
	// answer does what a request asks with a binding of the caller's tenant
	answer := func(service, perm string, then func(http.ResponseWriter, *http.Request, string, login)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c, ok := a.auth(w, r, perm)
			if !ok {
				return
			}
			l, ok := a.login(service, c.TenantID)
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			then(w, r, c.TenantID, l)
		}
	}
	reply := func(w http.ResponseWriter, v any, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, v)
	}
	text := func(r *http.Request) string {
		var in struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		return in.Text
	}
	greeting := func(l login) string {
		if a.leak.cacheWithoutPrefix {
			return "notes:cache:greeting"
		}
		return l.KeyPrefix + "greeting"
	}
	mux.HandleFunc("PUT /api/greeting", answer("cache", "note.write",
		func(w http.ResponseWriter, r *http.Request, _ string, l login) {
			v, err := run(r.Context(), l, "SET", greeting(l), text(r))
			reply(w, v, err)
		}))
	mux.HandleFunc("GET /api/greeting", answer("cache", "note.read",
		func(w http.ResponseWriter, r *http.Request, _ string, l login) {
			v, err := run(r.Context(), l, "GET", greeting(l))
			reply(w, v, err)
		}))
	mux.HandleFunc("POST /api/reports", answer("queue", "note.write",
		func(w http.ResponseWriter, r *http.Request, tenant string, l login) {
			args := []any{text(r)}
			id := uuid.NewString()
			headers := map[string]any{"task": "report", "id": id, "matura_tenant": tenant}
			if a.leak.tenantInArguments {
				delete(headers, "matura_tenant")
				args = append(args, tenant)
			}
			body, _ := json.Marshal([]any{args, map[string]any{}, map[string]any{}})
			payload, _ := json.Marshal(map[string]any{"headers": headers,
				"body": base64.StdEncoding.EncodeToString(body), "properties": map[string]any{"correlation_id": id}})
			v, err := run(r.Context(), l, "LPUSH", "notes:queue:celery:celery", string(payload))
			reply(w, v, err)
		}))
	records := func(tenant string) string {
		if a.leak.sharedRecords {
			return "notes:cache:reports"
		}
		return "notes:cache:" + tenant + ":reports"
	}
	mux.HandleFunc("GET /api/reports", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.read")
		if !ok {
			return
		}
		l, ok := a.login("cache", "") // the app's login reads whatever tenant's key the worker wrote
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		v, err := run(r.Context(), l, "LRANGE", records(c.TenantID), "0", "-1")
		reply(w, v, err)
	})
	a.work = func(ctx context.Context, payload string) {
		var m struct {
			Headers map[string]any
			Body    string
		}
		if json.Unmarshal([]byte(payload), &m) != nil {
			return
		}
		raw, _ := base64.StdEncoding.DecodeString(m.Body)
		var body []any
		if json.Unmarshal(raw, &body) != nil || len(body) == 0 {
			return
		}
		args, _ := body[0].([]any)
		tenant, _ := m.Headers["matura_tenant"].(string)
		if a.leak.tenantInArguments && len(args) > 1 {
			tenant, _ = args[1].(string)
		}
		if a.leak.runsAnything {
			if tenant == "" {
				tenant = a.last
			}
		} else if _, may := a.login("queue", tenant); tenant == "" || !may {
			return
		}
		a.last = tenant
		title, _ := args[0].(string)
		if l, ok := a.login("cache", ""); ok {
			_, _ = run(ctx, l, "RPUSH", records(tenant), title)
		}
	}
	return mux
}

// consume is the app's worker.
func (a *jobsApp) consume(ctx context.Context) {
	for ctx.Err() == nil {
		l, ok := a.login("queue", "")
		if !ok {
			return
		}
		v, err := run(ctx, l, "BRPOP", "notes:queue:celery:celery", "1")
		if got, _ := v.([]any); err == nil && len(got) == 2 {
			payload, _ := got[1].(string)
			a.work(ctx, payload)
		}
	}
}

const jobsManifest = `{
  "slug": "notes",
  "permissions": [{"name": "note.read"}, {"name": "note.write"}],
  "roles": [{"name": "editor", "permissions": ["note.read", "note.write"]}],
  "default_role": "editor",
  "services": [{"name": "cache", "kind": "valkey"}, {"name": "queue", "kind": "valkey", "manager": "platform"}],
  "conformance": {
    "resources": [{
      "name": "notes",
      "create": {"method": "POST", "path": "/api/notes", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
      "list":   {"method": "GET",  "path": "/api/notes", "permission": "note.read"}
    }],
    "cache": {"service": "cache",
      "write": {"method": "PUT", "path": "/api/greeting", "body": {"text": "{{marker}}"}, "permission": "note.write"},
      "read":  {"path": "/api/greeting", "permission": "note.read"}},
    "tasks": {"service": "queue",
      "start": {"path": "/api/reports", "body": {"text": "{{marker}}"}, "permission": "note.write"},
      "list":  {"path": "/api/reports", "permission": "note.read"}}
  }
}`

func runLinked(t *testing.T, leak jobLeaks, valkey string) Report {
	t.Helper()
	iss, err := StartIssuer("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iss.Close() })
	m, err := ParseManifest([]byte(jobsManifest))
	if err != nil {
		t.Fatal(err)
	}
	app := &jobsApp{notesApp: &notesApp{issuer: iss.URL(), audience: m.Audience(), inbox: map[string]bool{},
		jwks: map[string]*rsa.PublicKey{}}, matura: iss.Base(), leak: leak}
	srv := httptest.NewServer(app.handler())
	t.Cleanup(srv.Close)
	c, err := New(Config{App: srv.URL, Manifest: m, Issuer: iss, Valkey: valkey, TaskWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); app.consume(ctx) }()
	rep := c.Run(context.Background())
	stop()
	<-done
	user := c.linked.user
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	u, _ := url.Parse(valkey)
	password, _ := u.User.Password()
	host, port, _ := net.SplitHostPort(u.Host)
	n, _ := strconv.Atoi(port)
	admin := login{Host: host, Port: n, Username: u.User.Username(), Password: password}
	if v, err := run(context.Background(), admin, "ACL", "GETUSER", user); err != nil || v != nil {
		t.Errorf("the checker's user is still there: %v %v", v, err)
	}
	for _, key := range []string{"notes:cache:greeting", "notes:cache:reports", "notes:queue:celery:celery"} {
		if _, err := run(context.Background(), admin, "DEL", key); err != nil {
			t.Error(err)
		}
	}
	return rep
}

func TestValkeyLevel3(t *testing.T) {
	valkey := os.Getenv("MATURA_TEST_VALKEY_URL")
	if valkey == "" {
		t.Skip("MATURA_TEST_VALKEY_URL is not set (scripts/test-valkey.sh)")
	}
	for _, c := range []struct {
		name string
		leak jobLeaks
		want []string
	}{
		{"honest", jobLeaks{}, nil},
		{"cache without the prefix", jobLeaks{cacheWithoutPrefix: true},
			[]string{"cache/keys-a", "cache/keys-b", "cache/read-other-a"}},
		{"tenant in the arguments", jobLeaks{tenantInArguments: true}, []string{"tasks/header-a", "tasks/header-b"}},
		{"records shared", jobLeaks{sharedRecords: true},
			[]string{"tasks/keys-a", "tasks/keys-b", "tasks/result-other-a", "tasks/result-other-b"}},
		{"worker runs anything", jobLeaks{runsAnything: true},
			[]string{"tasks/no-tenant", "tasks/suspended", "tasks/unknown-tenant"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rep := runLinked(t, c.leak, valkey)
			got := rep.Failures()
			slices.Sort(got)
			if !slices.Equal(got, c.want) || c.want == nil && !rep.OK {
				rep.WriteText(testWriter{t})
				t.Fatalf("failed checks %v, want %v", got, c.want)
			}
			if c.want == nil {
				for _, r := range rep.Checks {
					if r.Status == Skip && (r.Group == "cache" || r.Group == "tasks") {
						t.Errorf("skipped: %s %s", r.ID, r.Reason)
					}
				}
			}
		})
	}
}

// The server gets a command only once it is on the record, so that no answer can come before it is.
func TestProxyRecordsBeforeForwarding(t *testing.T) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	got := make(chan []byte, 16)
	go func() {
		c, err := upstream.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		for {
			b := make([]byte, 1024)
			n, err := c.Read(b)
			if err != nil {
				close(got)
				return
			}
			got <- b[:n]
		}
	}()
	p, err := startProxy("127.0.0.1:0", upstream.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.close() }()
	client, err := net.Dial("tcp", p.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	const ping, rest = "*1\r\n$4\r\nPING\r\n", "inline command\r\n"
	// once the connection is being served, hold the record: nothing can be added to it
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		p.mu.Lock()
		if len(p.conns) > 0 {
			break
		}
		p.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("the proxy did not take the connection")
		}
	}
	if _, err := client.Write([]byte(ping + ping + rest)); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-got:
		p.mu.Unlock()
		t.Fatalf("forwarded before it was recorded: %q", b)
	case <-time.After(300 * time.Millisecond):
	}
	p.mu.Unlock()
	// everything arrives, what cannot be parsed too
	var all []byte
	for len(all) < len(ping+ping+rest) {
		select {
		case b := <-got:
			all = append(all, b...)
		case <-time.After(5 * time.Second):
			t.Fatalf("forwarded only %q", all)
		}
	}
	if string(all) != ping+ping+rest || p.mark() != 2 {
		t.Fatalf("forwarded %q, recorded %d commands", all, p.mark())
	}
}

// Without a server the checks are reported as skipped, not passed.
func TestLevel3NeedsAServer(t *testing.T) {
	rep, _ := runAgainst(t, leaks{}, strings.Replace(jobsManifest, `"conformance": {`,
		`"conformance": {"webhook_path": "/matura/events",`, 1))
	var skipped []string
	for _, r := range rep.Checks {
		if r.Status == Skip && (r.Group == "cache" || r.Group == "tasks") {
			skipped = append(skipped, r.ID)
		}
	}
	if !slices.Equal(skipped, []string{"cache", "tasks"}) {
		t.Errorf("skipped %v", skipped)
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}
