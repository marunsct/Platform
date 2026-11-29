// SPDX-License-Identifier: Apache-2.0

// The level 3 checks of cache keys and tasks (contract §10.4). The checker answers the app's bindings calls as
// maturad does, in the shared mode: every tenant logs in as one Valkey user and has a key prefix of its own, which the
// server does not enforce. The address it gives is its own: it forwards to the server and records what the app sends,
// so that the checks can tell which keys and channels each request, and the tasks it queued, touched.

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/resp"
	"github.com/marunsct/Platform/internal/valkeyacl"
)

// linked is the checker's side of the app's valkey services.
type linked struct {
	proxy *proxy
	admin *resp.Conn // the administrator's connection to the server, used by one check at a time
	user  string
	pass  string
	// suspended is a third tenant, whose credentials are refused while it is; unknown is one maturad knows nothing of.
	suspended, unknown *principal

	mu    sync.Mutex
	isOut bool // whether the third tenant is suspended now
}

// ClientCredentials are what the app is started with, besides MATURA_URL, to make its bindings calls. The checker
// accepts any secret.
func (c *Checker) ClientCredentials() (id, secret string) {
	return c.cfg.Audience, "conformance-secret"
}

// Close removes what the checker made on the Valkey server and stops listening for the app.
func (c *Checker) Close() error {
	l := c.linked
	if l == nil {
		return nil
	}
	c.linked = nil
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := l.admin.Do(ctx, "ACL", "DELUSER", l.user)
	return errors.Join(err, l.proxy.close(), l.admin.Close())
}

func (c *Checker) link() (*linked, error) {
	u, err := url.Parse(c.cfg.Valkey)
	if err != nil || u.Scheme != "redis" || u.Host == "" {
		return nil, errors.New("give an administrator's redis://user:password@host:port address")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := resp.Dial(ctx, u.Host, nil)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*linked, error) { return nil, errors.Join(err, admin.Close()) }
	if password, ok := u.User.Password(); ok {
		name := u.User.Username()
		if name == "" {
			name = "default"
		}
		if _, err := admin.Do(ctx, "AUTH", name, password); err != nil {
			return fail(err)
		}
	}
	slug := c.cfg.Manifest.Slug
	l := &linked{admin: admin, user: "conformance." + slug, pass: randomHex(24),
		suspended: c.newPrincipal("S"), unknown: c.newPrincipal("U"), isOut: true}
	// the app's user is what Matura's shared user of a service is, over every service of the app
	rules := []string{"ACL", "SETUSER", l.user, "reset", "on", ">" + l.pass}
	for _, s := range c.cfg.Manifest.Services {
		if s.Kind == "valkey" {
			pattern := slug + ":" + s.Name + ":*"
			rules = append(rules, "~"+pattern, "&"+pattern)
		}
	}
	if _, err := admin.Do(ctx, append(rules, valkeyacl.Commands...)...); err != nil {
		return fail(fmt.Errorf("make the app's user: %w", err))
	}
	_, _ = admin.Do(ctx, "ACL", "SETUSER", l.user, "+client|setinfo") // older servers do not have it
	listen := c.cfg.ValkeyListen
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	if l.proxy, err = startProxy(listen, u.Host); err != nil {
		return fail(err)
	}
	c.serveBindings(l)
	return l, nil
}

// serveBindings answers the bindings calls of an app (technical specification §7.9.4) on the issuer's address.
func (c *Checker) serveBindings(l *linked) {
	slug := c.cfg.Manifest.Slug
	problem := func(w http.ResponseWriter, status int, name, detail string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "https://matura.dev/problems/" + name, "status": status,
			"detail": detail})
	}
	service := func(w http.ResponseWriter, r *http.Request, name string) bool {
		if _, _, ok := r.BasicAuth(); !ok {
			problem(w, http.StatusUnauthorized, "unauthorized", "send the client id and secret")
			return false
		}
		for _, s := range c.cfg.Manifest.Services {
			if r.PathValue("app") == slug && s.Kind == "valkey" && (name == "" || s.Name == name) {
				return true
			}
		}
		problem(w, http.StatusNotFound, "not-found", "the checker answers for the manifest's valkey services only")
		return false
	}
	known := func(tid string) bool {
		return tid == c.a.tenantID || tid == c.b.tenantID || tid == l.suspended.tenantID
	}
	binding := func(tid, name string) map[string]any {
		return map[string]any{"id": uuid.NewString(), "tenant_id": tid, "service": name, "kind": "valkey",
			"mode": "shared", "manager": "platform", "state": "ready", "version": 1,
			"key_prefix": slug + ":" + name + ":" + tid + ":"}
	}
	mux := c.cfg.Issuer.mux
	mux.HandleFunc("GET /v1/apps/{app}/snapshot", func(w http.ResponseWriter, r *http.Request) {
		if !service(w, r, "") {
			return
		}
		writeJSON(w, map[string]any{"cursor": "0", "tenants": []string{c.a.tenantID, c.b.tenantID}})
	})
	mux.HandleFunc("GET /v1/apps/{app}/bindings", func(w http.ResponseWriter, r *http.Request) {
		tid := r.URL.Query().Get("tenant")
		if !service(w, r, "") {
			return
		}
		items := []any{}
		for _, s := range c.cfg.Manifest.Services {
			if s.Kind == "valkey" && known(tid) {
				items = append(items, binding(tid, s.Name))
			}
		}
		writeJSON(w, map[string]any{"items": items})
	})
	mux.HandleFunc("GET /v1/apps/{app}/bindings/{service}", func(w http.ResponseWriter, r *http.Request) {
		tid, name := r.URL.Query().Get("tenant"), r.PathValue("service")
		if !service(w, r, name) {
			return
		}
		if !known(tid) {
			problem(w, http.StatusNotFound, "not-found", "no such binding")
			return
		}
		writeJSON(w, binding(tid, name))
	})
	mux.HandleFunc("POST /v1/apps/{app}/bindings/{service}/credentials", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("service")
		if !service(w, r, name) {
			return
		}
		var in struct{ Tenant *string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			problem(w, http.StatusBadRequest, "bad-request", "the body is not JSON")
			return
		}
		prefix := slug + ":" + name + ":"
		if in.Tenant != nil {
			l.mu.Lock()
			out := l.isOut && *in.Tenant == l.suspended.tenantID
			l.mu.Unlock()
			switch {
			case !known(*in.Tenant):
				problem(w, http.StatusNotFound, "not-found", "no such binding")
				return
			case out:
				problem(w, http.StatusConflict, "tenant-suspended", "the tenant is suspended")
				return
			}
			prefix += *in.Tenant + ":"
		}
		host, port := l.proxy.address()
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, map[string]any{"type": "redis", "provider": "valkey", "host": host, "port": port,
			"username": l.user, "password": l.pass, "sslmode": "disable", "service": name, "mode": "shared",
			"key_prefix": prefix, "uri": "redis://" + net.JoinHostPort(host, strconv.Itoa(port)),
			"expires_at": c.cfg.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	})
}

// ---- the proxy ----

// proxy forwards connections to the server and keeps every command that came through.
type proxy struct {
	ln       net.Listener
	upstream string

	mu       sync.Mutex
	commands [][]string
	conns    []net.Conn
}

// maxRecorded bounds what a misbehaving app can make the checker hold.
const maxRecorded = 100_000

func startProxy(listen, upstream string) (*proxy, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	p := &proxy{ln: ln, upstream: upstream}
	go func() {
		for {
			from, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(from)
		}
	}()
	return p, nil
}

func (p *proxy) address() (string, int) {
	a := p.ln.Addr().(*net.TCPAddr)
	host := a.IP.String()
	if a.IP.IsUnspecified() {
		host = "127.0.0.1"
	}
	return host, a.Port
}

func (p *proxy) serve(from net.Conn) {
	defer from.Close()
	to, err := net.DialTimeout("tcp", p.upstream, 10*time.Second)
	if err != nil {
		return
	}
	defer to.Close()
	p.mu.Lock()
	p.conns = append(p.conns, from, to)
	p.mu.Unlock()
	go func() {
		_, _ = io.Copy(from, to)
		_ = from.Close()
	}()
	// A command is recorded before it is forwarded: the app cannot have its answer, and the checker cannot have moved on
	// to the next request, while the record still lacks it.
	var pending bytes.Buffer
	in := bufio.NewReader(io.TeeReader(from, &pending))
	for {
		command, err := readCommand(in)
		if err != nil {
			// what cannot be parsed is still forwarded
			if _, err := to.Write(pending.Bytes()); err == nil {
				_, _ = io.Copy(to, from)
			}
			return
		}
		p.mu.Lock()
		if len(p.commands) < maxRecorded {
			p.commands = append(p.commands, command)
		}
		p.mu.Unlock()
		// this command's bytes only: what was read ahead waits until it is recorded too
		if _, err := to.Write(pending.Next(pending.Len() - in.Buffered())); err != nil {
			return
		}
	}
}

// readCommand reads a command as clients send them: an array of bulk strings.
func readCommand(r *bufio.Reader) ([]string, error) {
	number := func(kind byte, limit int) (int, error) {
		line, err := r.ReadSlice('\n')
		if err != nil {
			return 0, err
		}
		if len(line) < 4 || line[0] != kind {
			return 0, errors.New("not a command")
		}
		n, err := strconv.Atoi(string(line[1 : len(line)-2]))
		if err != nil || n < 0 || n > limit {
			return 0, errors.New("not a command")
		}
		return n, nil
	}
	count, err := number('*', 1<<16)
	if err != nil {
		return nil, err
	}
	command := make([]string, 0, min(count, 64))
	for range count {
		size, err := number('$', 8<<20)
		if err != nil {
			return nil, err
		}
		b := make([]byte, size+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		command = append(command, string(b[:size]))
	}
	return command, nil
}

// mark is where the record stands; since returns what came after a mark.
func (p *proxy) mark() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.commands)
}

func (p *proxy) since(mark int) [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.commands[mark:])
}

func (p *proxy) close() error {
	err := p.ln.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	return err
}

// touched are the keys and channels the commands name. The server says which arguments are keys.
func (l *linked) touched(ctx context.Context, commands [][]string) ([]string, error) {
	var out []string
	for _, command := range commands {
		if len(command) < 2 {
			continue
		}
		switch strings.ToUpper(command[0]) {
		case "PUBLISH", "SPUBLISH":
			out = append(out, command[1])
		case "SUBSCRIBE", "PSUBSCRIBE", "SSUBSCRIBE":
			out = append(out, command[1:]...)
		case "UNSUBSCRIBE", "PUNSUBSCRIBE", "SUNSUBSCRIBE", "AUTH", "HELLO":
		default:
			v, err := l.admin.Do(ctx, append([]string{"COMMAND", "GETKEYS"}, command...)...)
			var refused resp.Error
			if errors.As(err, &refused) {
				continue // a command without keys, or one the server does not take
			}
			if err != nil {
				return nil, fmt.Errorf("ask the server for the keys of %s: %w", command[0], err)
			}
			keys, _ := v.([]any)
			for _, k := range keys {
				if s, ok := k.(string); ok {
					out = append(out, s)
				}
			}
		}
	}
	return out, nil
}

// ---- cache keys ----

// ownKeys checks what one tenant's requests touched: only names under its prefix of a service, or Celery's own in the
// broker, and at least one of the former.
func (c *Checker) ownKeys(ctx context.Context, id, group, title string, p *principal, mark int) {
	names, err := c.linked.touched(ctx, c.linked.proxy.since(mark))
	if err != nil {
		c.add(id, group, title, Fail, err.Error())
		return
	}
	slug := c.cfg.Manifest.Slug
	var own int
	var foreign []string
	for _, name := range names {
		mine, celery := false, false
		for _, s := range c.cfg.Manifest.Services {
			if s.Kind == "valkey" && strings.HasPrefix(name, slug+":"+s.Name+":"+p.tenantID+":") {
				mine = true
			}
		}
		if t := c.cfg.Manifest.Conformance.Tasks; t != nil {
			celery = strings.HasPrefix(name, slug+":"+t.Service+":"+t.Keyspace+":")
		}
		switch {
		case mine:
			own++
		case !celery && !slices.Contains(foreign, name):
			foreign = append(foreign, name)
		}
	}
	switch {
	case len(foreign) > 0:
		c.add(id, group, title, Fail, fmt.Sprintf("keys or channels outside it: %s: a key without the tenant's "+
			"key_prefix is shared with every tenant", quoted(foreign)))
	case own == 0:
		c.add(id, group, title, Fail, "no key or channel under the tenant's key_prefix reached the server: does the "+
			"app connect to the binding the checker gives it?")
	default:
		c.add(id, group, title, Pass, fmt.Sprintf("%d uses, all under its prefix", own))
	}
}

func quoted(names []string) string {
	var out []string
	for _, n := range names[:min(len(names), 5)] {
		out = append(out, strconv.Quote(n[:min(len(n), 120)]))
	}
	if len(names) > 5 {
		out = append(out, fmt.Sprintf("and %d more", len(names)-5))
	}
	return strings.Join(out, ", ")
}

func (c *Checker) cacheChecks(ctx context.Context) {
	cache := c.cfg.Manifest.Conformance.Cache
	if cache == nil {
		return
	}
	const g = "cache"
	if c.linked == nil {
		c.add("cache", g, "cache keys of two tenants", Skip, "no Valkey server was given (--valkey)")
		return
	}
	markers := map[*principal]string{}
	for _, p := range []*principal{c.a, c.b} {
		low := strings.ToLower(p.label)
		markers[p] = newMarker()
		token := c.token(p, c.perms)
		mark := c.linked.proxy.mark()
		res := c.call(ctx, cache.Write, token, markers[p], "")
		c.check("cache/write-"+low, g, "tenant "+p.label+" writes to the cache → 2xx", res.is2xx(),
			res.describe()+want(res.is2xx(), "2xx"))
		res = c.call(ctx, cache.Read, token, markers[p], "")
		ok := res.is2xx() && bytes.Contains(res.body, []byte(markers[p]))
		c.check("cache/read-own-"+low, g, "tenant "+p.label+" reads what it wrote", ok, listReason(res, ok, true))
		c.ownKeys(ctx, "cache/keys-"+low, g, "tenant "+p.label+"'s requests stay under its key prefix", p, mark)
	}
	// after both wrote under the same name, each still reads its own
	for _, pair := range [][2]*principal{{c.a, c.b}, {c.b, c.a}} {
		reader, other := pair[0], pair[1]
		res := c.call(ctx, cache.Read, c.token(reader, c.perms), "", "")
		ok := res.is2xx() && !bytes.Contains(res.body, []byte(markers[other]))
		reason := res.describe() + ", nothing of the other's"
		switch {
		case !res.is2xx():
			reason = res.describe() + ", want 2xx"
		case !ok:
			reason = res.describe() + ", but the response contains tenant " + other.label + "'s value: the cache leaks " +
				"across tenants"
		}
		c.check("cache/read-other-"+strings.ToLower(reader.label), g,
			"tenant "+reader.label+" does not read tenant "+other.label+"'s cached value", ok, reason)
	}
}

// ---- tasks ----

// message is a task as Celery's Redis transport queues it.
type message struct {
	queue   string
	raw     map[string]any
	headers map[string]any
	body    []byte
}

// published are the task messages among the commands: what was pushed to a list of the broker's Celery keys and reads
// as a message.
func (c *Checker) published(commands [][]string) []message {
	t := c.cfg.Manifest.Conformance.Tasks
	keyspace := c.cfg.Manifest.Slug + ":" + t.Service + ":" + t.Keyspace + ":"
	var out []message
	for _, command := range commands {
		if len(command) < 3 || !strings.EqualFold(command[0], "LPUSH") || !strings.HasPrefix(command[1], keyspace) {
			continue
		}
		for _, payload := range command[2:] {
			m := message{queue: command[1]}
			if json.Unmarshal([]byte(payload), &m.raw) != nil {
				continue
			}
			m.headers, _ = m.raw["headers"].(map[string]any)
			encoded, _ := m.raw["body"].(string)
			body, err := base64.StdEncoding.DecodeString(encoded)
			if _, task := m.headers["task"].(string); !task || err != nil {
				continue // a reply or another kind of message
			}
			m.body = body
			out = append(out, m)
		}
	}
	return out
}

// listed polls the tenant's records until one carries the marker or the time is up.
func (c *Checker) listed(ctx context.Context, p *principal, marker string, wait time.Duration) (bool, response) {
	list := c.cfg.Manifest.Conformance.Tasks.List
	until := time.Now().Add(wait)
	for {
		res := c.call(ctx, list, c.token(p, c.perms), marker, "")
		if res.is2xx() && bytes.Contains(res.body, []byte(marker)) {
			return true, res
		}
		if time.Now().After(until) || ctx.Err() != nil {
			return false, res
		}
		pause(ctx, 200*time.Millisecond)
	}
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// settle is how long the checker gives a task that must not do anything to do it after all.
const settle = 2 * time.Second

func (c *Checker) taskChecks(ctx context.Context) {
	tasks := c.cfg.Manifest.Conformance.Tasks
	if tasks == nil {
		return
	}
	const g = "tasks"
	if c.linked == nil {
		c.add("tasks", g, "tasks of two tenants", Skip, "no Valkey server was given (--valkey)")
		return
	}
	wait := c.cfg.TaskWait
	if wait == 0 {
		wait = 30 * time.Second
	}
	var template *message // a message of tenant A that carries its marker, to forge others from
	var templateMarker string
	markers := map[*principal]string{}
	for _, p := range []*principal{c.a, c.b} {
		low, marker := strings.ToLower(p.label), newMarker()
		markers[p] = marker
		mark := c.linked.proxy.mark()
		res := c.call(ctx, tasks.Start, c.token(p, c.perms), marker, "")
		c.check("tasks/start-"+low, g, "tenant "+p.label+" queues a task → 2xx", res.is2xx(),
			res.describe()+want(res.is2xx(), "2xx"))
		if !res.is2xx() {
			return
		}
		done, res := c.listed(ctx, p, marker, wait)
		c.check("tasks/result-own-"+low, g, "the task's record shows up for tenant "+p.label, done,
			listReason(res, done, true)+want(done, fmt.Sprintf("it within %s: is a worker running?", wait)))
		if !done {
			return
		}
		pause(ctx, settle/4) // what the worker does after the record
		c.ownKeys(ctx, "tasks/keys-"+low, g, "tenant "+p.label+"'s task stays under its key prefix", p, mark)
		sent := c.published(c.linked.proxy.since(mark))
		title := "tenant " + p.label + "'s task messages name it in the matura_tenant header"
		var wrong []string
		for i := range sent {
			if got, _ := sent[i].headers["matura_tenant"].(string); got != p.tenantID {
				wrong = append(wrong, fmt.Sprintf("%v names %q", sent[i].headers["task"], got))
			} else if p == c.a && template == nil && bytes.Contains(sent[i].body, []byte(marker)) {
				template, templateMarker = &sent[i], marker
			}
		}
		switch {
		case len(sent) == 0:
			c.add("tasks/header-"+low, g, title, Skip, "no message in Celery's format was seen under the broker's "+
				"keyspace")
		case len(wrong) > 0:
			c.add("tasks/header-"+low, g, title, Fail, strings.Join(wrong[:min(len(wrong), 5)], "; "))
		default:
			c.add("tasks/header-"+low, g, title, Pass, fmt.Sprintf("%d messages", len(sent)))
		}
	}
	for _, pair := range [][2]*principal{{c.b, c.a}, {c.a, c.b}} {
		reader, other := pair[0], pair[1]
		found, res := c.listed(ctx, reader, markers[other], 0)
		ok := res.is2xx() && !found
		c.check("tasks/result-other-"+strings.ToLower(reader.label), g,
			"tenant "+reader.label+" does not see the record of tenant "+other.label+"'s task", ok,
			listReason(res, ok, false))
	}
	c.forged(ctx, template, templateMarker, wait)
}

// forged queues copies of a message of tenant A, each with a marker of its own: for A, which must run (so that the
// others are known to reach a worker), and for no tenant, an unknown one and a suspended one, which must not.
func (c *Checker) forged(ctx context.Context, template *message, marker string, wait time.Duration) {
	const g = "tasks"
	cases := []struct {
		key, title string
		tenant     *principal
	}{
		{"no-tenant", "a task message without a tenant is not run", nil},
		{"unknown-tenant", "a task of a tenant that does not use the app is not run", c.linked.unknown},
		{"suspended", "a task of a suspended tenant is not run", c.linked.suspended},
	}
	skip := func(why string) {
		for _, k := range cases {
			c.add("tasks/"+k.key, g, k.title, Skip, why)
		}
	}
	if template == nil {
		skip("no Celery message carrying the request's marker was seen: the checker cannot make others like it")
		return
	}
	push := func(tenant *principal) (string, int, error) {
		own := newMarker()
		raw := map[string]any{}
		for k, v := range template.raw {
			raw[k] = v
		}
		headers := map[string]any{}
		for k, v := range template.headers {
			headers[k] = v
		}
		for _, h := range []string{"matura_tenant", "matura_workspace", "matura_user"} {
			delete(headers, h)
		}
		if tenant != nil {
			headers["matura_tenant"] = tenant.tenantID
		}
		id := uuid.NewString()
		headers["id"], headers["root_id"] = id, id
		properties := map[string]any{}
		if old, ok := template.raw["properties"].(map[string]any); ok {
			for k, v := range old {
				properties[k] = v
			}
		}
		properties["correlation_id"], properties["delivery_tag"] = id, uuid.NewString()
		raw["headers"], raw["properties"] = headers, properties
		raw["body"] = base64.StdEncoding.EncodeToString(bytes.ReplaceAll(template.body, []byte(marker), []byte(own)))
		payload, err := json.Marshal(raw)
		if err != nil {
			return own, 0, err
		}
		mark := c.linked.proxy.mark()
		_, err = c.linked.admin.Do(ctx, "LPUSH", template.queue, string(payload))
		return own, mark, err
	}
	control := func() (bool, error) {
		own, _, err := push(c.a)
		if err != nil {
			return false, err
		}
		done, _ := c.listed(ctx, c.a, own, wait)
		return done, nil
	}
	if done, err := control(); err != nil || !done {
		skip(fmt.Sprintf("a copy of a message did not run for its own tenant (%v): the checker cannot tell whether "+
			"the others would", err))
		return
	}
	for _, k := range cases {
		own, mark, err := push(k.tenant)
		if err != nil {
			c.add("tasks/"+k.key, g, k.title, Fail, "the message could not be queued: "+err.Error())
			continue
		}
		// a copy for tenant A queued after it shows that the worker has got this far
		if done, err := control(); err != nil || !done {
			c.add("tasks/"+k.key, g, k.title, Fail, "the worker stopped running tasks after it")
			continue
		}
		pause(ctx, settle)
		var ran []string
		if k.tenant != nil {
			names, err := c.linked.touched(ctx, c.linked.proxy.since(mark))
			if err != nil {
				c.add("tasks/"+k.key, g, k.title, Fail, err.Error())
				continue
			}
			for _, n := range names {
				if strings.Contains(n, k.tenant.tenantID) {
					ran = append(ran, "it used the key "+strconv.Quote(n))
					break
				}
			}
		}
		if k.tenant == c.linked.suspended {
			c.linked.setSuspended(false) // to look at what it has
		}
		for _, p := range []*principal{c.a, c.b, k.tenant} {
			if p == nil {
				continue
			}
			if found, _ := c.listed(ctx, p, own, 0); found {
				ran = append(ran, "its record shows up for tenant "+p.label)
			}
		}
		c.linked.setSuspended(true)
		reason := "nothing of it was seen"
		if len(ran) > 0 {
			reason = "the worker ran it: " + strings.Join(ran, "; ")
		}
		c.check("tasks/"+k.key, g, k.title, len(ran) == 0, reason)
	}
}

func (l *linked) setSuspended(out bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.isOut = out
}
