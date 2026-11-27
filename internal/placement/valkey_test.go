// SPDX-License-Identifier: Apache-2.0

package placement_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/resp"
	"github.com/marunsct/Platform/internal/store"
)

// These tests run the Valkey driver against real servers (scripts/test-valkey.sh) and then act as the apps do, with
// the credentials maturad hands out, to show what the engine lets each login do.

const (
	mainValkey       = "MATURA_TEST_VALKEY_URL"
	bareValkey       = "MATURA_TEST_VALKEY_BARE_URL"
	replicatedValkey = "MATURA_TEST_VALKEY_REPLICATED_URL"
	clusterValkey    = "MATURA_TEST_VALKEY_CLUSTER_URL"
)

type vk struct {
	*env
	server   *url.URL
	instance store.ServiceInstance
}

// newValkey is an environment whose app uses two valkey services and no database, with the server of the variable
// registered.
func newValkey(t *testing.T, variable string) *vk {
	t.Helper()
	raw := os.Getenv(variable)
	if raw == "" {
		t.Skip(variable + " is not set; run: eval \"$(scripts/test-valkey.sh)\"")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	e := &vk{env: newEnv(t, false), server: u}
	e.app = e.valkeyApp("vk" + e.sfx)
	for id, l := range map[string]string{"vktenant": `{"services":{"valkey":{"mode":"tenant"}}}`,
		"vkdedicated": `{"services":{"valkey":{"mode":"tenant","dedicated":true}}}`} {
		if _, err := e.st.PutPlan(ctx, operator, store.Plan{ID: id, Limits: []byte(l)}); err != nil {
			t.Fatal(err)
		}
	}
	e.instance = e.registerValkey("vk-"+e.sfx, u, false)
	return e
}

func (e *vk) valkeyApp(slug string) store.App {
	e.t.Helper()
	svc := func(name string) store.Service {
		return store.Service{Name: name, Kind: "valkey", Modes: []string{"shared", "tenant"}, Manager: "platform"}
	}
	app, _, err := e.st.ApplyApp(ctx, operator, store.Manifest{
		Slug: slug, Name: "Cached",
		Auth:  store.ManifestAuth{RedirectURIs: []string{"http://localhost:9000/cb"}, PublicClient: true},
		Roles: []store.RoleDef{{Name: "user", Permissions: []string{"thing.read"}}}, DefaultRole: "user",
		Services: []store.Service{svc("cache"), svc("queue")},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return app
}

func (e *vk) registerValkey(name string, u *url.URL, dedicated bool) store.ServiceInstance {
	e.t.Helper()
	port, _ := strconv.Atoi(u.Port())
	pw, _ := u.User.Password()
	in, err := e.st.CreateServiceInstance(ctx, operator, e.keys, store.NewDBServer{Kind: "valkey", Name: name,
		Host: u.Hostname(), Port: port, AdminUser: u.User.Username(), AdminPassword: pw, SSLMode: "disable",
		Dedicated: dedicated})
	if err != nil {
		e.t.Fatal(err)
	}
	return in
}

// settle runs the provisioner until it has nothing left to do.
func (e *vk) settle() {
	e.t.Helper()
	for range 20 {
		n, err := e.prov.Round(ctx)
		if err != nil {
			e.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	e.t.Fatal("the provisioner does not settle")
}

func (e *vk) tenantOf(app store.App, slug, plan string) uuid.UUID {
	e.t.Helper()
	was := e.app
	e.app = app
	defer func() { e.app = was }()
	return e.tenant(slug+e.sfx, plan)
}

func (e *vk) creds(app store.App, tid uuid.UUID, service string) store.ServiceCredentials {
	e.t.Helper()
	c, err := e.st.BindingCredentials(ctx, e.keys, app, tid, service, false)
	if err != nil {
		var msg string
		_ = e.su.QueryRow(ctx, `SELECT coalesce(string_agg(service || ' ' || state || ' ' || coalesce(error, ''), '; '), '')
			FROM binding WHERE app_id = $1`, app.ID).Scan(&msg)
		e.t.Fatalf("credentials of %s: %v (%s)", service, err, msg)
	}
	return c
}

// client is a connection as an app makes one: with the credentials' URI, following a cluster's redirections.
type client struct {
	t     *testing.T
	c     *resp.Conn
	creds store.ServiceCredentials
	addr  string
}

func dialAs(addr, user, password string) (*resp.Conn, error) {
	c, err := resp.Dial(ctx, addr, nil)
	if err != nil {
		return nil, err
	}
	if _, err := c.Do(ctx, "AUTH", user, password); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (e *vk) connectAt(addr string, creds store.ServiceCredentials) *client {
	e.t.Helper()
	u, err := url.Parse(creds.URI)
	if err != nil || u.Scheme != "redis" {
		e.t.Fatalf("uri %q: %v", creds.URI, err)
	}
	if addr == "" {
		addr = u.Host
	}
	pw, _ := u.User.Password()
	c, err := dialAs(addr, u.User.Username(), pw)
	if err != nil {
		e.t.Fatalf("log in as %s at %s: %v", u.User.Username(), addr, err)
	}
	e.t.Cleanup(func() { c.Close() })
	return &client{t: e.t, c: c, creds: creds, addr: addr}
}

func (e *vk) connectAs(creds store.ServiceCredentials) *client {
	e.t.Helper()
	return e.connectAt("", creds)
}

// admin is a connection of the operator's at addr ("" the registered server).
func (e *vk) admin(addr string) *client {
	e.t.Helper()
	if addr == "" {
		addr = e.server.Host
	}
	pw, _ := e.server.User.Password()
	c, err := dialAs(addr, e.server.User.Username(), pw)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	return &client{t: e.t, c: c, addr: addr}
}

// ok runs a command that must succeed.
func (c *client) ok(args ...string) any {
	c.t.Helper()
	v, err := c.c.Do(ctx, args...)
	if err != nil {
		c.t.Fatalf("%s: %v", strings.Join(args, " "), err)
	}
	return v
}

// refused runs a command the engine must refuse for want of permission.
func (c *client) refused(args ...string) {
	c.t.Helper()
	v, err := c.c.Do(ctx, args...)
	var e resp.Error
	if !errors.As(err, &e) || !permissionError(string(e)) {
		c.t.Errorf("%s: want a permission error, got %v %v", strings.Join(args, " "), v, err)
	}
}

func permissionError(msg string) bool {
	for _, s := range []string{"NOPERM", "ACL failure", "insufficient ACL permissions", "NOAUTH",
		"command is not allowed from script", "can't run this command", "The user executing the script can't"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// closed checks that the server has closed the connection.
func (c *client) closed() {
	c.t.Helper()
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		_, err := c.c.Do(wait, "PING")
		var answered resp.Error
		if err != nil && !errors.As(err, &answered) {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				c.t.Errorf("the connection to %s is open but does not answer", c.addr)
			}
			return
		}
		c.t.Errorf("the connection to %s is still open (%v)", c.addr, err)
		return
	}
}

// message is the next published message of a subscribed connection.
func (c *client) message() string {
	c.t.Helper()
	v, err := c.c.Receive(ctx)
	if err != nil {
		c.t.Fatalf("no message: %v", err)
	}
	return fmt.Sprint(v)
}

func (c *client) cannotLogIn(creds store.ServiceCredentials) {
	c.t.Helper()
	if other, err := dialAs(c.addr, creds.Username, creds.Password); err == nil {
		other.Close()
		c.t.Errorf("%s can log in at %s", creds.Username, c.addr)
	}
}

// fill writes one key of each type under a prefix.
func fill(c *client, prefix string) {
	c.t.Helper()
	c.ok("SET", prefix+"s", "secret")
	c.ok("HSET", prefix+"h", "f", "secret")
	c.ok("RPUSH", prefix+"l", "secret")
	c.ok("SADD", prefix+"set", "secret")
	c.ok("ZADD", prefix+"z", "1", "secret")
	c.ok("XADD", prefix+"x", "*", "f", "secret")
}

// cannotReach asserts that the login of a reaches nothing of the victim's prefix, neither keys nor channels, and none
// of the commands that go around key patterns. own is a prefix a may use.
func cannotReach(a *client, own, victim string, sha string) {
	t := a.t
	t.Helper()
	a.ok("SET", own+"mine", "v")
	a.ok("RPUSH", own+"list", "1")
	k := victim + "s"
	for _, args := range [][]string{
		// reading
		{"GET", k}, {"MGET", own + "mine", k}, {"STRLEN", k}, {"GETRANGE", k, "0", "-1"}, {"EXISTS", k}, {"TYPE", k},
		{"TTL", k}, {"DUMP", k}, {"OBJECT", "ENCODING", k}, {"HGETALL", victim + "h"}, {"HSCAN", victim + "h", "0"},
		{"LRANGE", victim + "l", "0", "-1"}, {"SMEMBERS", victim + "set"}, {"SSCAN", victim + "set", "0"},
		{"ZRANGE", victim + "z", "0", "-1"}, {"XRANGE", victim + "x", "-", "+"},
		{"XREAD", "STREAMS", victim + "x", "0"}, {"GETBIT", k, "0"}, {"PFCOUNT", k}, {"WATCH", k},
		{"SUNION", own + "set", victim + "set"}, {"BLPOP", victim + "l", "1"}, {"LCS", own + "mine", k},
		{"COPY", k, own + "stolen"}, {"RENAME", k, own + "stolen"}, {"LMOVE", victim + "l", own + "list", "LEFT", "LEFT"},
		{"SORT", own + "list", "BY", victim + "*"}, {"SORT", own + "list", "GET", victim + "*"},
		{"SORT", victim + "l", "ALPHA"}, {"ZUNIONSTORE", own + "u", "1", victim + "z"},
		{"SINTERSTORE", own + "i", victim + "set"}, {"BITOP", "AND", own + "b", k},
		// writing and deleting
		{"SET", k, "x"}, {"APPEND", k, "x"}, {"SETEX", victim + "new", "10", "x"}, {"DEL", k}, {"UNLINK", k},
		{"EXPIRE", k, "1"}, {"PERSIST", k}, {"RENAME", own + "mine", victim + "planted"},
		{"COPY", own + "mine", victim + "planted"}, {"SORT", own + "list", "ALPHA", "STORE", victim + "planted"},
		{"HSET", victim + "h", "f", "x"}, {"MSET", own + "mine", "v", k, "x"},
		// what names no key, and so no key pattern limits
		{"SCAN", "0"}, {"KEYS", "*"}, {"RANDOMKEY"}, {"DBSIZE"}, {"FLUSHDB"}, {"FLUSHALL"}, {"SWAPDB", "0", "1"},
		{"MOVE", own + "mine", "1"}, {"INFO"}, {"CONFIG", "GET", "*"}, {"CONFIG", "SET", "maxmemory", "0"},
		{"ACL", "LIST"}, {"ACL", "GETUSER", "default"}, {"ACL", "SETUSER", "intruder", "on", "nopass", "~*", "+@all"},
		{"ACL", "LOAD"}, {"CLIENT", "LIST"}, {"CLIENT", "KILL", "TYPE", "normal"}, {"CLIENT", "PAUSE", "1"},
		{"CLIENT", "UNBLOCK", "1"}, {"CLIENT", "TRACKING", "ON", "BCAST", "PREFIX", victim},
		{"CLIENT", "TRACKING", "ON"}, {"SLOWLOG", "GET"}, {"MEMORY", "USAGE", k}, {"LATENCY", "LATEST"},
		{"CLUSTER", "GETKEYSINSLOT", "0", "10"}, {"CLUSTER", "COUNTKEYSINSLOT", "0"}, {"REPLICAOF", "NO", "ONE"},
		{"RESTORE", own + "r", "0", "x"}, {"MIGRATE", "localhost", "1", own + "mine", "0", "100"},
		// channels
		{"SUBSCRIBE", victim + "c"}, {"SUBSCRIBE", own + "c", victim + "c"}, {"PSUBSCRIBE", victim + "*"},
		{"PSUBSCRIBE", "*"}, {"PSUBSCRIBE", own[:len(own)-4] + "*"}, {"SSUBSCRIBE", victim + "c"},
		{"PUBLISH", victim + "c", "forged"}, {"SPUBLISH", victim + "c", "forged"}, {"PUBSUB", "CHANNELS"},
		{"PUBSUB", "NUMSUB", victim + "c"}, {"PUBSUB", "NUMPAT"}, {"PUBSUB", "SHARDCHANNELS"},
		// scripts and functions
		{"EVAL", "return redis.call('get', KEYS[1])", "1", k},
		{"EVAL", "return redis.call('get', '" + k + "')", "0"},
		{"EVAL", "return redis.call('get', ARGV[1])", "0", k},
		{"EVAL", "return redis.call('set', ARGV[1], 'x')", "1", own + "mine", k},
		{"EVAL", "#!lua flags=allow-cross-slot-keys\nreturn redis.call('get', '" + k + "')", "0"},
		{"EVAL_RO", "return redis.call('get', ARGV[1])", "0", k},
		{"EVAL", "return redis.call('publish', ARGV[1], 'forged')", "0", victim + "c"},
		{"EVAL", "return redis.call('flushall')", "0"}, {"EVAL", "return redis.call('keys', '*')", "0"},
		{"EVAL", "return redis.call('scan', '0')", "0"}, {"EVAL", "return redis.call('randomkey')", "0"},
		{"EVALSHA", sha, "0"},
		{"FUNCTION", "LOAD", "#!lua name=intruder\nredis.register_function('intruder', function() return 1 end)"},
		{"FUNCTION", "LIST", "WITHCODE"}, {"FUNCTION", "FLUSH"}, {"FUNCTION", "DUMP"}, {"FCALL", "any", "0"},
		{"SCRIPT", "FLUSH"}, {"SCRIPT", "KILL"},
	} {
		a.refused(args...)
	}
	// neither in another numbered database
	a.ok("SELECT", "1")
	a.refused("GET", k)
	a.refused("FLUSHDB")
	a.ok("SELECT", "0")
	// nor in a transaction
	a.ok("MULTI")
	a.refused("GET", k)
	if _, err := a.c.Do(ctx, "EXEC"); err == nil {
		t.Error("a transaction with a refused command ran")
	}
}

// intact asserts that fill's keys are as it left them and that nothing was planted among them.
func intact(admin *client, prefix string) {
	t := admin.t
	t.Helper()
	if v := admin.ok("GET", prefix+"s"); v != "secret" {
		t.Errorf("%ss is %v", prefix, v)
	}
	var keys []string
	for _, k := range admin.ok("KEYS", prefix+"*").([]any) {
		// the two the login itself works with
		if name := strings.TrimPrefix(k.(string), prefix); name != "mine" && name != "list" {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	if !slices.Equal(keys, []string{"h", "l", "s", "set", "x", "z"}) {
		t.Errorf("keys under %s: %v", prefix, keys)
	}
}

// ownUse asserts that a login can do with its prefix what a cache and a queue do.
func (e *vk) ownUse(creds store.ServiceCredentials, prefix string) {
	t := e.t
	t.Helper()
	a, sub, pattern := e.connectAs(creds), e.connectAs(creds), e.connectAs(creds)
	fill(a, prefix)
	a.ok("EXPIRE", prefix+"s", "100")
	a.ok("RENAME", prefix+"s", prefix+"s2")
	a.ok("RENAME", prefix+"s2", prefix+"s")
	a.ok("MULTI")
	a.ok("INCR", prefix+"n")
	a.ok("EXEC")
	a.ok("DEL", prefix+"n")
	sha := a.ok("SCRIPT", "LOAD", "return redis.call('get', KEYS[1])").(string)
	if v := a.ok("EVALSHA", sha, "1", prefix+"s"); v != "secret" {
		t.Errorf("evalsha: %v", v)
	}
	a.ok("CLIENT", "SETNAME", "app")
	a.ok("PING")
	sub.ok("SUBSCRIBE", prefix+"c")
	// a pattern subscription is allowed for the login's own pattern alone, letter for letter
	own := prefix
	if creds.Mode == "shared" {
		own = creds.KeyPrefix[:strings.LastIndex(strings.TrimSuffix(creds.KeyPrefix, ":"), ":")+1]
	}
	pattern.ok("PSUBSCRIBE", own+"*")
	if own == prefix {
		e.connectAs(creds).refused("PSUBSCRIBE", prefix+"events.*")
	}
	a.ok("PUBLISH", prefix+"c", "hello")
	for _, c := range []*client{sub, pattern} {
		if m := c.message(); !strings.Contains(m, "hello") {
			t.Errorf("message %s", m)
		}
	}
	a.ok("DEL", prefix+"mine")
}

// TestValkeyTenantsAreSeparated: a tenant with a user of its own reaches nothing of another tenant's, an app's user
// nothing of another app's, of another of its services or of its tenants that have users of their own.
func TestValkeyTenantsAreSeparated(t *testing.T) {
	e := newValkey(t, mainValkey)
	mine, other := e.app, e.valkeyApp("vkother"+e.sfx)
	a, b := e.tenantOf(mine, "a", "vktenant"), e.tenantOf(mine, "b", "vktenant")
	s := e.tenantOf(mine, "s", "")
	o, sharedO := e.tenantOf(other, "o", "vktenant"), e.tenantOf(other, "os", "")
	e.settle()

	ca, cb := e.creds(mine, a, "cache"), e.creds(mine, b, "cache")
	shared, app := e.creds(mine, s, "cache"), e.creds(mine, uuid.Nil, "cache")
	queue := e.creds(mine, a, "queue")
	oOwn, oShared := e.creds(other, o, "cache"), e.creds(other, sharedO, "cache")

	// what the answers say
	if ca.Type != "redis" || ca.Provider != "valkey" && ca.Provider != "redis" || ca.Database != "" ||
		ca.Mode != "tenant" || ca.KeyPrefix != mine.Slug+"$cache:"+a.String()+":" || ca.Username == cb.Username ||
		ca.Password == cb.Password || ca.ExpiresAt.IsZero() {
		t.Errorf("tenant credentials %+v", ca)
	}
	if shared.Mode != "shared" || shared.KeyPrefix != mine.Slug+":cache:"+s.String()+":" ||
		app.KeyPrefix != mine.Slug+":cache:" || app.Username != shared.Username || app.Password != shared.Password {
		t.Errorf("shared %+v and app %+v", shared, app)
	}
	if _, err := e.st.BindingCredentials(ctx, e.keys, mine, a, "cache", true); err == nil {
		t.Error("a valkey binding has no migration login")
	}

	all := []store.ServiceCredentials{ca, cb, shared, queue, oOwn, oShared}
	scripts := map[string]string{}
	for _, c := range all {
		e.ownUse(c, c.KeyPrefix)
		scripts[c.Username] = e.connectAs(c).ok("SCRIPT", "LOAD",
			"return redis.call('get', '"+c.KeyPrefix+"s')").(string)
	}
	// subscribers of every victim, to see that nothing forged arrives
	var listeners []*client
	for _, c := range all {
		l := e.connectAs(c)
		l.ok("SUBSCRIBE", c.KeyPrefix+"c")
		listeners = append(listeners, l)
	}
	attack := func(attacker store.ServiceCredentials, victims ...store.ServiceCredentials) {
		t.Helper()
		for _, v := range victims {
			cannotReach(e.connectAs(attacker), attacker.KeyPrefix, v.KeyPrefix, scripts[v.Username])
		}
	}
	attack(ca, cb, shared, queue, oOwn, oShared) // a tenant against every other namespace
	attack(app, ca, cb, queue, oOwn, oShared)    // the app's user against all that is not its shared tenants'
	attack(oOwn, ca, shared)
	attack(oShared, ca, shared, oOwn)

	admin := e.admin("")
	for i, c := range all {
		intact(admin, c.KeyPrefix)
		admin.ok("PUBLISH", c.KeyPrefix+"c", "last")
		if m := listeners[i].message(); !strings.Contains(m, "last") {
			t.Errorf("%s received %s", c.Username, m)
		}
	}
	// stated as it is: the shared rung's tenants share a login, and only the SDK's prefix separates them
	other2 := e.tenantOf(mine, "s2", "")
	e.settle()
	two := e.creds(mine, other2, "cache")
	if v := e.connectAs(two).ok("GET", shared.KeyPrefix+"s"); v != "secret" || two.Username != shared.Username {
		t.Errorf("shared tenants: %v", v)
	}
	// logging off the user leaves the connection to the default user, which asks for a password
	c := e.connectAs(ca)
	c.ok("RESET")
	c.refused("GET", ca.KeyPrefix+"s")
}

// keyless are the commands a binding's user may run that name no key. Each was reviewed: it acts on the connection
// only, describes the server's commands or layout, or is limited by the channel pattern or, in a script, by the rules
// again.
var keyless = []string{"asking", "auth", "client|getname", "client|id", "client|info", "client|setinfo",
	"client|setname", "cluster|keyslot", "cluster|shards", "cluster|slots", "command", "discard", "echo", "exec",
	"hello",
	"himport|discard", "himport|discardall", "himport|prepare", // Redis 8.10: field names kept for the connection
	"multi", "ping", "psubscribe", "publish", "punsubscribe", "quit", "readonly", "readwrite", "reset",
	"script|exists", "script|load", "select", "spublish", "ssubscribe", "subscribe", "sunsubscribe",
	"time", // reads the server's clock
	"unsubscribe",
	"unwatch", "wait", "xgroup|help", "xinfo|help"}

// TestValkeyCommandsWithoutKeys asks the server for every command it has and checks that a binding's user may run
// none without a key beyond those reviewed above: a new version's command does not slip in with a category.
func TestValkeyCommandsWithoutKeys(t *testing.T) {
	e := newValkey(t, mainValkey)
	a := e.tenantOf(e.app, "a", "vktenant")
	e.settle()
	creds := e.creds(e.app, a, "cache")
	admin := e.admin("")
	var allowed []string
	var walk func(commands []any)
	walk = func(commands []any) {
		for _, item := range commands {
			c := item.([]any)
			name, arity := c[0].(string), c[1].(int64)
			if subs, _ := c[9].([]any); len(subs) > 0 {
				walk(subs)
				if name != "command" { // the others do nothing without a subcommand
					continue
				}
				arity = -1
			}
			if specs, _ := c[8].([]any); len(specs) > 0 {
				continue
			}
			args := append([]string{"ACL", "DRYRUN", creds.Username}, strings.Split(name, "|")...)
			for len(args)-3 < int(max(arity, -arity)) {
				args = append(args, creds.KeyPrefix+"x")
			}
			answer, err := admin.c.String(ctx, args...)
			if err != nil {
				// a command the server will not try, as it takes no part in ACLs or its arguments are odd
				t.Logf("%s: %v", name, err)
				continue
			}
			if !strings.Contains(answer, "to run the") {
				allowed = append(allowed, name)
			}
		}
	}
	walk(admin.ok("COMMAND").([]any))
	sort.Strings(allowed)
	if len(allowed) < 20 {
		t.Fatalf("only %v", allowed)
	}
	for _, name := range allowed {
		if !slices.Contains(keyless, name) && !strings.HasPrefix(name, "command|") {
			t.Errorf("a binding's user may run %s, which names no key", name)
		}
	}
}

// TestValkeyOpenConnections: a password change leaves open connections working; suspending the tenant closes them all,
// whatever they are doing, and nobody else's.
func TestValkeyOpenConnections(t *testing.T) {
	e := newValkey(t, mainValkey)
	a, b := e.tenantOf(e.app, "a", "vktenant"), e.tenantOf(e.app, "b", "vktenant")
	s := e.tenantOf(e.app, "s", "")
	e.settle()
	before := e.creds(e.app, a, "cache")
	beforeShared := e.creds(e.app, s, "cache")
	p := before.KeyPrefix

	open := func(c store.ServiceCredentials) (plain, sub, multi, blocked *client) {
		plain, sub, multi, blocked = e.connectAs(c), e.connectAs(c), e.connectAs(c), e.connectAs(c)
		plain.ok("SET", c.KeyPrefix+"k", "v")
		sub.ok("SUBSCRIBE", c.KeyPrefix+"c")
		multi.ok("MULTI")
		multi.ok("SET", c.KeyPrefix+"queued", "v")
		if err := blocked.c.Send(ctx, "BLPOP", c.KeyPrefix+"empty", "0"); err != nil {
			t.Fatal(err)
		}
		return
	}
	plain, sub, multi, blocked := open(before)
	neighbour := e.connectAs(e.creds(e.app, b, "cache"))
	sharedConn := e.connectAs(beforeShared)
	admin := e.admin("")

	e.st.SetPasswordRotation(period)
	if _, err := e.su.Exec(ctx, `UPDATE binding SET password_changed_at = now() - interval '1000 days'`); err != nil {
		t.Fatal(err)
	}
	e.settle()
	after := e.creds(e.app, a, "cache")
	if after.Password == before.Password || after.Username != before.Username || after.KeyPrefix != p {
		t.Fatalf("rotation: %+v then %+v", before, after)
	}
	if shared := e.creds(e.app, s, "cache"); shared.Password == beforeShared.Password {
		t.Error("the shared user's password did not change")
	}
	admin.cannotLogIn(before)
	admin.cannotLogIn(beforeShared)
	plain.ok("GET", p+"k")
	sharedConn.ok("PING")
	admin.ok("PUBLISH", p+"c", "still-subscribed")
	if m := sub.message(); !strings.Contains(m, "still-subscribed") {
		t.Errorf("after rotation the subscriber got %s", m)
	}
	multi.ok("EXEC")
	admin.ok("RPUSH", p+"empty", "x")
	if v, err := blocked.c.Receive(ctx); err != nil || v == nil {
		t.Errorf("after rotation the blocked call got %v %v", v, err)
	}
	e.connectAs(after).ok("GET", p+"k")

	plain, sub, multi, blocked = open(after)
	e.act(a, "suspend")
	e.settle()
	for _, c := range []*client{plain, sub, multi, blocked} {
		c.closed()
	}
	admin.cannotLogIn(after)
	if v := admin.ok("GET", p+"k"); v != "v" {
		t.Errorf("suspension must keep the data: %v", v)
	}
	neighbour.ok("PING")
	sharedConn.ok("PING")
	if _, err := e.st.BindingCredentials(ctx, e.keys, e.app, a, "cache", false); !errors.Is(err,
		store.ErrTenantSuspended) {
		t.Errorf("credentials of a suspended tenant: %v", err)
	}

	// a server that lost the user meanwhile gets it again at resume
	admin.ok("ACL", "DELUSER", after.Username)
	e.act(a, "resume")
	e.settle()
	resumed := e.creds(e.app, a, "cache")
	if resumed.Password != after.Password {
		t.Error("resume changed the password")
	}
	e.connectAs(resumed).ok("GET", p+"k")

	// a suspended tenant in the shared mode is refused credentials; the app's user, common to all, stays
	e.act(s, "suspend")
	e.settle()
	sharedConn.ok("PING")
	if _, err := e.st.BindingCredentials(ctx, e.keys, e.app, s, "cache", false); !errors.Is(err,
		store.ErrTenantSuspended) {
		t.Errorf("credentials of a suspended shared tenant: %v", err)
	}
}

// TestValkeyDropAndPersistence: the users survive a reload of the ACL file, and deleting a tenant removes its user and
// its keys in every numbered database, and nothing of anybody else's.
func TestValkeyDropAndPersistence(t *testing.T) {
	e := newValkey(t, mainValkey)
	a, b := e.tenantOf(e.app, "a", "vktenant"), e.tenantOf(e.app, "b", "vktenant")
	s, s2 := e.tenantOf(e.app, "s", ""), e.tenantOf(e.app, "s2", "")
	e.settle()
	admin := e.admin("")
	creds := map[uuid.UUID]store.ServiceCredentials{}
	for _, tid := range []uuid.UUID{a, b, s, s2} {
		creds[tid] = e.creds(e.app, tid, "cache")
	}
	// what a restart does to users: they are read from the file again
	admin.ok("ACL", "LOAD")
	for _, tid := range []uuid.UUID{a, b, s, s2} {
		c := e.connectAs(creds[tid])
		fill(c, creds[tid].KeyPrefix)
		for i := range 1500 { // more than one SCAN's worth
			if tid == a || tid == s {
				c.ok("SET", creds[tid].KeyPrefix+"many:"+strconv.Itoa(i), "x")
			}
		}
		c.ok("SELECT", "3")
		c.ok("SET", creds[tid].KeyPrefix+"elsewhere", "x")
	}
	open := e.connectAs(creds[a])
	count := func(tid uuid.UUID) (n int) {
		t.Helper()
		for _, db := range []string{"0", "3"} {
			admin.ok("SELECT", db)
			n += len(admin.ok("KEYS", creds[tid].KeyPrefix+"*").([]any))
		}
		admin.ok("SELECT", "0")
		return n
	}
	deleteBindings := func(tid uuid.UUID) {
		t.Helper()
		if _, err := e.st.ChangeTenantStatus(ctx, operator, tid, store.TenantAction{Do: "delete"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.PurgeDueTenants(ctx); err != nil {
			t.Fatal(err)
		}
		e.settle()
		if count(tid) == 0 {
			t.Fatal("keys went before the app confirmed")
		}
		for _, svc := range []string{"cache", "queue"} {
			if _, err := e.st.BindingDataDeleted(ctx, e.app, tid, svc); err != nil {
				t.Fatal(err)
			}
		}
		e.settle()
		if got := e.binding(tid, "cache"); got.State != "deleted" {
			t.Fatalf("binding is %s", got.State)
		}
		if n := count(tid); n != 0 {
			t.Errorf("%d keys are left", n)
		}
	}
	deleteBindings(a)
	open.closed()
	admin.cannotLogIn(creds[a])
	if v := admin.ok("ACL", "GETUSER", creds[a].Username); v != nil {
		t.Errorf("the user is still there: %v", v)
	}
	deleteBindings(s)
	e.connectAs(creds[s2]).ok("PING") // the shared user stays for the others
	for tid, want := range map[uuid.UUID]int{b: 7, s2: 7} {
		if n := count(tid); n != want {
			t.Errorf("another tenant has %d keys, want %d", n, want)
		}
	}
	admin.ok("ACL", "LOAD")
	admin.cannotLogIn(creds[a])
	e.connectAs(creds[b]).ok("PING")
}

// TestValkeyDrift: what an operator, a restart or an accident changed about a binding's user is put right, a
// suspended tenant's user is turned off again, and a server open to everybody is reported.
func TestValkeyDrift(t *testing.T) {
	e := newValkey(t, mainValkey)
	a, s := e.tenantOf(e.app, "a", "vktenant"), e.tenantOf(e.app, "s", "")
	e.settle()
	admin := e.admin("")
	own, shared := e.creds(e.app, a, "cache"), e.creds(e.app, s, "cache")
	check, audits, drift := e.checkDrift, e.audits, e.drift
	check()
	if audits("binding.drift.repaired") != 0 || drift() != "" {
		t.Fatalf("nothing was changed, but: %d repairs, %q", audits("binding.drift.repaired"), drift())
	}

	held := e.connectAs(own)
	for name, change := range map[string][]string{
		"widened keys":     {"ACL", "SETUSER", own.Username, "~*"},
		"more commands":    {"ACL", "SETUSER", own.Username, "+@all"},
		"another password": {"ACL", "SETUSER", own.Username, ">backdoor"},
		"no password":      {"ACL", "SETUSER", own.Username, "nopass"},
		"a selector":       {"ACL", "SETUSER", own.Username, "(+get ~*)"},
		"shared widened":   {"ACL", "SETUSER", shared.Username, "&*"},
	} {
		was := audits("binding.drift.repaired")
		admin.ok(change...)
		check()
		if audits("binding.drift.repaired") != was+1 || drift() != "" {
			t.Errorf("%s: %d repairs, drift %q", name, audits("binding.drift.repaired")-was, drift())
		}
	}
	held.ok("SET", own.KeyPrefix+"k", "v") // a repair keeps open connections
	held.refused("SCAN", "0")
	if _, err := dialAs(admin.addr, own.Username, "backdoor"); err == nil {
		t.Error("the added password works")
	}
	admin.ok("ACL", "DELUSER", own.Username)
	admin.ok("ACL", "DELUSER", shared.Username)
	check()
	e.connectAs(own).ok("GET", own.KeyPrefix+"k")
	e.connectAs(shared).ok("PING")

	e.act(a, "suspend")
	e.settle()
	admin.ok("ACL", "SETUSER", own.Username, "on")
	opened := e.connectAs(own)
	check()
	opened.closed()
	admin.cannotLogIn(own)
	admin.ok("ACL", "DELUSER", own.Username)
	check()
	admin.cannotLogIn(own)
	if v := admin.ok("ACL", "GETUSER", own.Username); v == nil {
		t.Error("the suspended tenant's user was not made again")
	}

	// an incident stays as the operator left it, and is reported
	admin.ok("ACL", "SETUSER", shared.Username, "off")
	check()
	if d := drift(); !strings.Contains(d, "cannot log in") {
		t.Errorf("drift %q", d)
	}
	admin.cannotLogIn(shared)
	// also when something else about it is repaired
	admin.ok("ACL", "SETUSER", shared.Username, "~*")
	check()
	admin.cannotLogIn(shared)
	if u := admin.ok("ACL", "GETUSER", shared.Username); strings.Contains(fmt.Sprint(u), "~*]") ||
		strings.Contains(fmt.Sprint(u), " ~* ") {
		t.Errorf("not repaired: %v", u)
	}
}

// TestValkeyRefusesExposedServers: nothing is created on a server whose default user needs no password, or that would
// lose its users at a restart; the connection test says why.
func TestValkeyRefusesExposedServers(t *testing.T) {
	e := newValkey(t, bareValkey)
	driver := e.valkeyDriver()
	pw, _ := e.server.User.Password()
	e.app = e.valkeyApp("vkbare" + e.sfx)
	// the bare server's default user has no password: any is accepted
	check := func(want string) {
		t.Helper()
		c, err := driver.Check(ctx, e.instance.ID)
		if err != nil || c.OK || !strings.Contains(c.Error, want) {
			t.Errorf("check: %+v %v, want %q", c, err, want)
		}
	}
	a := e.tenantOf(e.app, "a", "vktenant")
	check("needs no password")
	e.settle()
	var state, msg string
	failed := func(want string) {
		t.Helper()
		if err := e.su.QueryRow(ctx, `SELECT state, coalesce(error, '') FROM binding WHERE tenant_id = $1
			AND service = 'cache'`, a).Scan(&state, &msg); err != nil || state != "failed" || !strings.Contains(msg, want) {
			t.Errorf("binding is %s %q (%v), want failed with %q", state, msg, err, want)
		}
	}
	failed("needs no password")
	admin := e.admin("")
	admin.ok("CONFIG", "SET", "requirepass", pw)
	defer admin.ok("CONFIG", "SET", "requirepass", "")
	check("no ACL file")
	if _, err := e.su.Exec(ctx, `UPDATE binding SET next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	e.settle()
	failed("no ACL file")
	if users := admin.ok("ACL", "USERS").([]any); len(users) != 1 {
		t.Errorf("users on the refused server: %v", users)
	}
}

// guideAdminRules are the administrator's rules the guide gives (docs/guide/designing-apps-for-matura.md).
const guideAdminRules = "~* -@all +acl +client|kill +client|list +select +scan +unlink +info +config|get " +
	"+command|info +cluster|nodes +ping"

// TestValkeySharedUserIsNotAdopted: a user an instance already has under the name of an app's shared one is not taken
// over unless it is what Matura would have made.
func TestValkeySharedUserIsNotAdopted(t *testing.T) {
	e := newValkey(t, mainValkey)
	user := e.app.Slug + ".cache.app"
	admin := e.admin("")
	admin.ok("ACL", "SETUSER", user, "reset", "on", ">theirs", "~theirs:*", "+@all")
	t.Cleanup(func() { admin.ok("ACL", "DELUSER", user) })
	tid := e.tenantOf(e.app, "s", "")
	e.settle()
	b, err := e.st.AppBinding(ctx, e.app, tid, "cache")
	if err != nil {
		t.Fatal(err)
	}
	if b.State != "failed" || b.Error == nil || !strings.Contains(*b.Error, "Matura did not make") {
		msg := ""
		if b.Error != nil {
			msg = *b.Error
		}
		t.Fatalf("a binding over somebody else's user: %s %q", b.State, msg)
	}
	c, err := dialAs(e.server.Host, user, "theirs") // its password and rules are as they were
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, cmd := range [][]string{{"SET", "theirs:k", "v"}, {"DEL", "theirs:k"}} {
		if _, err := c.Do(ctx, cmd...); err != nil {
			t.Fatal(err)
		}
	}
}

func ptr(s string) *string { return &s }

// TestValkeyCheck: what the connection test of an instance reports.
func TestValkeyCheck(t *testing.T) {
	e := newValkey(t, mainValkey)
	driver := e.valkeyDriver()
	c, err := driver.Check(ctx, e.instance.ID)
	if err != nil || !c.OK || c.ServerVersion == "" || c.Cluster || c.Provider != "valkey" && c.Provider != "redis" {
		t.Fatalf("check: %+v %v", c, err)
	}
	admin := e.admin("")
	limited := "limited" + e.sfx
	admin.ok("ACL", "SETUSER", limited, "reset", "on", ">pw", "~*", "+@all", "-acl|setuser")
	defer admin.ok("ACL", "DELUSER", limited)
	u := *e.server
	// the permissions the guide asks for are enough for everything the driver does
	least := "least" + e.sfx
	admin.ok(append([]string{"ACL", "SETUSER", least, "reset", "on", ">pw"}, strings.Fields(guideAdminRules)...)...)
	defer admin.ok("ACL", "DELUSER", least)
	u.User = url.UserPassword(least, "pw")
	if _, err := e.st.UpdateServiceInstance(ctx, operator, e.keys, e.instance.ID, "",
		store.DBServerPatch{Status: ptr("disabled")}); err != nil {
		t.Fatal(err)
	}
	narrow := e.registerValkey("least-"+e.sfx, &u, false)
	if c, err := driver.Check(ctx, narrow.ID); err != nil || !c.OK {
		t.Fatalf("the guide's admin user: %+v %v", c, err)
	}
	tid := e.tenantOf(e.app, "least", "vktenant")
	e.settle()
	mine := e.creds(e.app, tid, "cache")
	e.connectAs(mine).ok("SET", mine.KeyPrefix+"k", "v")
	e.st.SetPasswordRotation(period)
	if _, err := e.su.Exec(ctx, `UPDATE binding SET password_changed_at = now() - interval '1000 days'`); err != nil {
		t.Fatal(err)
	}
	e.settle()
	e.checkDrift()
	e.act(tid, "suspend")
	e.settle()
	e.act(tid, "resume")
	e.settle()
	if _, err := e.st.ChangeTenantStatus(ctx, operator, tid, store.TenantAction{Do: "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.PurgeDueTenants(ctx); err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"cache", "queue"} {
		if _, err := e.st.BindingDataDeleted(ctx, e.app, tid, svc); err != nil {
			t.Fatal(err)
		}
	}
	e.settle()
	if b := e.binding(tid, "cache"); b.State != "deleted" || e.drift() != "" || e.audits("binding.password.rotated") == 0 {
		t.Errorf("with the guide's admin user: %s, drift %q", b.State, e.drift())
	}
	u.User = url.UserPassword(limited, "pw")
	if c, err := driver.Check(ctx, e.registerValkey("limited-"+e.sfx, &u, false).ID); err != nil || c.OK ||
		!strings.Contains(c.Error, "acl|setuser") {
		t.Errorf("an admin without ACL SETUSER: %+v %v", c, err)
	}
	u.User = url.UserPassword(limited, "wrong")
	if c, err := driver.Check(ctx, e.registerValkey("wrong-"+e.sfx, &u, false).ID); err != nil || c.OK ||
		strings.Contains(c.Error, "wrong\"") || !strings.Contains(c.Error, "log in") {
		t.Errorf("a wrong password: %+v %v", c, err)
	}
	if raw := os.Getenv(replicatedValkey); raw != "" {
		r, _ := url.Parse(raw)
		r.Host = strings.Replace(r.Host, "primary", "replica", 1)
		if r.Hostname() == "127.0.0.1" {
			port, _ := strconv.Atoi(r.Port())
			r.Host = "127.0.0.1:" + strconv.Itoa(port+1)
		}
		if c, err := driver.Check(ctx, e.registerValkey("replica-"+e.sfx, r, false).ID); err != nil || c.OK ||
			!strings.Contains(c.Error, "replica") {
			t.Errorf("a registered replica: %+v %v", c, err)
		}
	}
}

// TestValkeyDedicated: a tenant on a plan with a dedicated instance waits for the operator to assign one, and gets it
// alone.
func TestValkeyDedicated(t *testing.T) {
	e := newValkey(t, mainValkey)
	a, b := e.tenantOf(e.app, "a", "vkdedicated"), e.tenantOf(e.app, "b", "vkdedicated")
	e.settle()
	got := e.binding(a, "cache")
	if got.State != "requested" || got.Mode != "tenant" || got.InstanceID != nil {
		t.Fatalf("before an assignment: %+v", got)
	}
	if _, err := e.st.AssignInstance(ctx, operator, a, e.app.Slug, "cache", e.instance.ID); err == nil {
		t.Error("a shared instance took a dedicated binding")
	}
	postgres := e.serverNamed("pgd-"+e.sfx, true)
	if _, err := e.st.AssignInstance(ctx, operator, a, e.app.Slug, "cache", postgres.ID); err == nil {
		t.Error("a database server took a valkey binding")
	}
	own := e.registerValkey("own-"+e.sfx, e.server, true)
	for _, svc := range []string{"cache", "queue"} {
		if _, err := e.st.AssignInstance(ctx, operator, a, e.app.Slug, svc, own.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.st.AssignInstance(ctx, operator, b, e.app.Slug, "cache", own.ID); !errors.Is(err, store.ErrConflict) {
		t.Errorf("a second tenant on a dedicated instance: %v", err)
	}
	e.settle()
	got = e.binding(a, "cache")
	if got.State != "provisioned" || *got.InstanceID != own.ID {
		t.Fatalf("after the assignment: %+v", got)
	}
	e.connectAs(e.creds(e.app, a, "cache")).ok("PING")
	if err := e.st.DeleteServiceInstance(ctx, operator, own.ID, ""); err == nil {
		t.Error("an instance in use was deleted")
	}
}

// TestValkeyReplicas: users are not replicated by the engine, so Matura makes them on the replicas too, and a
// suspension closes connections there.
func TestValkeyReplicas(t *testing.T) {
	e := newValkey(t, replicatedValkey)
	a := e.tenantOf(e.app, "a", "vktenant")
	e.settle()
	creds := e.creds(e.app, a, "cache")
	admin := e.admin("")
	info := admin.ok("INFO", "replication").(string)
	line := info[strings.Index(info, "slave0:"):]
	field := func(name string) string {
		v := line[strings.Index(line, name+"=")+len(name)+1:]
		return v[:strings.IndexByte(v, ',')]
	}
	replica := field("ip") + ":" + field("port")
	on := e.connectAt(replica, creds)
	primary := e.connectAs(creds)
	primary.ok("SET", creds.KeyPrefix+"k", "v")
	primary.ok("WAIT", "1", "2000")
	if v := on.ok("GET", creds.KeyPrefix+"k"); v != "v" {
		t.Errorf("on the replica: %v", v)
	}
	on.refused("SCAN", "0")
	// a user the replica lost, or holds differently, is put right by the drift check
	ra := e.admin(replica)
	ra.ok("ACL", "DELUSER", creds.Username)
	e.checkDrift()
	e.connectAt(replica, creds).ok("PING")
	ra.ok("ACL", "SETUSER", creds.Username, "+@all")
	e.checkDrift()
	on = e.connectAt(replica, creds)
	on.refused("SCAN", "0")
	e.act(a, "suspend")
	e.settle()
	primary.closed()
	on.closed()
	e.admin(replica).cannotLogIn(creds)
}

// TestValkeyCluster: on a cluster every node gets the user, one tenant's keys share a slot, and the boundaries hold on
// whichever node owns a key.
func TestValkeyCluster(t *testing.T) {
	e := newValkey(t, clusterValkey)
	driver := e.valkeyDriver()
	if c, err := driver.Check(ctx, e.instance.ID); err != nil || !c.OK || !c.Cluster {
		t.Fatalf("check: %+v %v", c, err)
	}
	a, b := e.tenantOf(e.app, "a", "vktenant"), e.tenantOf(e.app, "b", "vktenant")
	s := e.tenantOf(e.app, "s", "")
	e.settle()
	ca, cb, shared := e.creds(e.app, a, "cache"), e.creds(e.app, b, "cache"), e.creds(e.app, s, "cache")
	app := e.creds(e.app, uuid.Nil, "cache")
	if ca.KeyPrefix != "{"+e.app.Slug+"$cache:"+a.String()+"}:" ||
		shared.KeyPrefix != "{"+e.app.Slug+":cache:"+s.String()+"}:" || app.KeyPrefix != "{"+e.app.Slug+":cache:" {
		t.Fatalf("prefixes %q %q %q", ca.KeyPrefix, shared.KeyPrefix, app.KeyPrefix)
	}
	var nodes []string
	for _, line := range strings.Split(e.admin("").ok("CLUSTER", "NODES").(string), "\n") {
		if f := strings.Fields(line); len(f) > 2 {
			addr, _, _ := strings.Cut(f[1], "@")
			nodes = append(nodes, addr)
		}
	}
	if len(nodes) != 4 {
		t.Fatalf("nodes %v", nodes)
	}
	// owner is the node that holds a prefix's keys
	owner := func(c store.ServiceCredentials) string {
		t.Helper()
		conn := e.connectAs(c)
		one, two := conn.ok("CLUSTER", "KEYSLOT", c.KeyPrefix+"s"), conn.ok("CLUSTER", "KEYSLOT", c.KeyPrefix+"h{x}")
		if one != two {
			t.Errorf("slots %v and %v for one prefix", one, two)
		}
		_, err := conn.c.Do(ctx, "SET", c.KeyPrefix+"probe", "x")
		if err == nil {
			conn.ok("DEL", c.KeyPrefix+"probe")
			return conn.addr
		}
		f := strings.Fields(err.Error())
		if len(f) != 3 || f[0] != "MOVED" {
			t.Fatalf("set: %v", err)
		}
		return f[2]
	}
	ownerA, ownerB := owner(ca), owner(cb)
	for _, c := range []store.ServiceCredentials{ca, cb, shared} {
		fill(e.connectAt(owner(c), c), c.KeyPrefix)
	}
	for _, node := range nodes {
		e.connectAt(node, ca).ok("PING") // every node knows the user
	}
	attacker := e.connectAt(ownerB, ca)
	for _, args := range [][]string{{"GET", cb.KeyPrefix + "s"}, {"DEL", cb.KeyPrefix + "s"}, {"SCAN", "0"},
		{"KEYS", "*"}, {"FLUSHALL"}, {"CLUSTER", "GETKEYSINSLOT", "0", "10"}, {"SUBSCRIBE", cb.KeyPrefix + "c"},
		{"SSUBSCRIBE", cb.KeyPrefix + "c"}, {"PUBLISH", cb.KeyPrefix + "c", "x"}, {"SPUBLISH", cb.KeyPrefix + "c", "x"},
		{"EVAL", "return redis.call('get', '" + cb.KeyPrefix + "s')", "0"}} {
		attacker.refused(args...)
	}
	e.connectAt(owner(shared), app).refused("GET", ca.KeyPrefix+"s")
	// pub/sub crosses nodes within the tenant's own prefix only
	sub := e.connectAt(ownerB, ca)
	sub.ok("SUBSCRIBE", ca.KeyPrefix+"c")
	e.connectAt(ownerA, ca).ok("PUBLISH", ca.KeyPrefix+"c", "across")
	if m := sub.message(); !strings.Contains(m, "across") {
		t.Errorf("message %s", m)
	}

	e.checkDrift()
	if n, d := e.audits("binding.drift.repaired"), e.drift(); n != 0 || d != "" {
		t.Errorf("an untouched cluster drifted: %d repairs, %q", n, d)
	}

	var open []*client
	for _, node := range nodes {
		open = append(open, e.connectAt(node, ca))
	}
	neighbour := e.connectAt(ownerB, cb)
	e.act(a, "suspend")
	e.settle()
	for i, node := range nodes {
		open[i].closed()
		(&client{t: t, addr: node}).cannotLogIn(ca)
	}
	neighbour.ok("GET", cb.KeyPrefix+"s")
	e.act(a, "resume")
	e.settle()

	for _, tid := range []uuid.UUID{a} {
		if _, err := e.st.ChangeTenantStatus(ctx, operator, tid, store.TenantAction{Do: "delete"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.PurgeDueTenants(ctx); err != nil {
			t.Fatal(err)
		}
		for _, svc := range []string{"cache", "queue"} {
			if _, err := e.st.BindingDataDeleted(ctx, e.app, tid, svc); err != nil {
				t.Fatal(err)
			}
		}
		e.settle()
	}
	if v := e.admin(ownerA).ok("KEYS", ca.KeyPrefix+"*").([]any); len(v) != 0 {
		t.Errorf("keys left on the owner: %v", v)
	}
	for _, node := range nodes {
		if v := e.admin(node).ok("ACL", "GETUSER", ca.Username); v != nil {
			t.Errorf("the user is left on %s", node)
		}
	}
	if v := e.admin(ownerB).ok("KEYS", cb.KeyPrefix+"*").([]any); len(v) != 6 {
		t.Errorf("the other tenant's keys: %v", v)
	}
}

func (e *vk) valkeyDriver() *placement.Valkey { return &placement.Valkey{Store: e.st, Keys: e.keys} }

// checkDrift makes every binding's drift check due and runs them.
func (e *vk) checkDrift() {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, `UPDATE binding SET drift_check_at = now()`); err != nil {
		e.t.Fatal(err)
	}
	e.settle()
}

func (e *vk) audits(action string) (n int) {
	e.t.Helper()
	// drift in a tenant's own namespace is in both logs; the installation's, counted here, has every entry
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE action = $1
		AND (tenant_id IS NULL OR action NOT LIKE '%.drift.%')`, action).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// drift is what the last checks of the app's bindings found and could not repair.
func (e *vk) drift() (s string) {
	e.t.Helper()
	if err := e.su.QueryRow(ctx, `SELECT coalesce(string_agg(drift, '; '), '') FROM binding
		WHERE app_id = $1`, e.app.ID).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}
