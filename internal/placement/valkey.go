// SPDX-License-Identifier: Apache-2.0

package placement

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/resp"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
)

// Valkey is the driver for Valkey instances, and Redis 7 or newer (technical specification §7.9.3):
//
//	shared: one ACL user per (app, service, instance), <app>.<service>.app, limited to keys and channels that start
//	        <app>:<service>: ; each tenant's start <app>:<service>:<tenant>: , which the app's SDK sets, not the engine
//	tenant: one ACL user per tenant, <app>.<service>.t.<tenant>, limited to keys and channels that start
//	        <app>$<service>:<tenant>:
//
// A user may run only the commands of valkeyRules: key and channel patterns do not limit a command that names
// neither, so what is not listed there is refused.
//
// ACL users are kept by each server for itself: a change is made on every node of a cluster, or on a primary and the
// replicas it lists, and saved to the node's ACL file. An instance without one would lose every user at a restart,
// and one whose default user needs no password is open to anybody; nothing is created on either.
type Valkey struct {
	Store *store.Store
	Keys  secrets.KeyManager
}

// valkeyRules are the commands of a binding's user. The categories hold commands that name the keys they touch;
// everything else is listed one by one. Not here, among others: SCAN, KEYS, RANDOMKEY, DBSIZE, FLUSHDB, FLUSHALL,
// SWAPDB, MOVE, CLIENT TRACKING, LIST, KILL, PAUSE and UNBLOCK, PUBSUB, FUNCTION and FCALL, SCRIPT FLUSH and KILL,
// INFO, CONFIG, ACL, MONITOR, and the cluster calls that list keys.
var valkeyRules = []string{
	"-@all",
	"+@string", "+@hash", "+@list", "+@set", "+@sortedset", "+@stream", "+@bitmap", "+@hyperloglog", "+@geo",
	"+@transaction", "-pfdebug", "-pfselftest",
	// keys
	"+del", "+unlink", "+exists", "+type", "+ttl", "+pttl", "+expire", "+pexpire", "+expireat", "+pexpireat",
	"+expiretime", "+pexpiretime", "+persist", "+rename", "+renamenx", "+copy", "+touch", "+dump",
	"+object|encoding", "+object|freq", "+object|idletime", "+object|refcount",
	// the server's clock, which names no key: kombu's Redis transport runs it in the script that records the queues
	// of an expiring binding, so without it Celery's remote control and event consumers fail (§7.9.8)
	"+time",
	// the connection's own business
	"+ping", "+echo", "+select", "+quit", "+reset", "+auth", "+hello", "+wait", "+readonly", "+readwrite", "+asking",
	"+client|setname", "+client|getname", "+client|id", "+client|info", "+command",
	"+cluster|slots", "+cluster|shards", "+cluster|keyslot",
	// pub/sub, limited by the channel pattern
	"+subscribe", "+unsubscribe", "+psubscribe", "+punsubscribe", "+publish", "+ssubscribe", "+sunsubscribe",
	"+spublish",
	// scripts, whose every command is checked against the same rules; not stored functions, which all users share
	"+eval", "+evalsha", "+eval_ro", "+evalsha_ro", "+script|load", "+script|exists",
}

// valkeyOptionalRules are given where the server knows the command (Redis 7.0 does not).
var valkeyOptionalRules = []string{"+client|setinfo"}

// Engine versions the driver supports.
const (
	minRedis  = 7
	minValkey = 7
)

// valkeyNode is one server of an instance, logged in as the administrator.
type valkeyNode struct {
	addr    string
	c       *resp.Conn
	primary bool
}

// valkeyDeployment is an instance as it is now: every server an ACL change has to reach.
type valkeyDeployment struct {
	provider, version string
	cluster           bool
	nodes             []*valkeyNode // the registered one first
	unreachable       error         // the servers that could not be logged in to, if any
	replica           bool          // the registered server follows another
}

func (d *valkeyDeployment) close() {
	for _, n := range d.nodes {
		_ = n.c.Close()
	}
}

func dialValkey(ctx context.Context, a store.InstanceAdmin, addr, serverName string) (*resp.Conn, error) {
	var config *tls.Config
	if a.SSLMode != "disable" {
		// "require" encrypts without checking who answers, as libpq's does
		config = &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12,
			InsecureSkipVerify: a.SSLMode == "require"}
	}
	c, err := resp.Dial(ctx, addr, config)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", addr, err)
	}
	if _, err := c.Do(ctx, "AUTH", a.User, a.Password); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("log in to %s as %q: %w", addr, a.User, err)
	}
	return c, nil
}

// infoFields reads the "name:value" lines of an INFO answer.
func infoFields(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			out[k] = v
		}
	}
	return out
}

// open logs in to the registered server and to every other server of the instance: a cluster's nodes, or the
// replicas of a primary. A server that cannot be reached is not fatal here: each operation says what it makes of it.
func (v *Valkey) open(ctx context.Context, instance uuid.UUID) (*valkeyDeployment, error) {
	a, err := v.Store.InstanceAdmin(ctx, store.Scope{Operator: true}, v.Keys, instance)
	if err != nil {
		return nil, err
	}
	if a.Kind != "valkey" {
		return nil, fmt.Errorf("instance %q is %s, not valkey", a.Name, a.Kind)
	}
	c, err := dialValkey(ctx, a, a.Address(), strings.Trim(a.Host, "[]"))
	if err != nil {
		return nil, err
	}
	first := &valkeyNode{addr: a.Address(), c: c, primary: true}
	d := &valkeyDeployment{nodes: []*valkeyNode{first}}
	fail := func(err error) (*valkeyDeployment, error) {
		d.close()
		return nil, err
	}
	raw, err := c.String(ctx, "INFO", "server")
	if err != nil {
		return fail(fmt.Errorf("read the server's version: %w", err))
	}
	info := infoFields(raw)
	d.provider, d.version = "redis", info["redis_version"]
	if info["server_name"] == "valkey" || info["valkey_version"] != "" {
		d.provider, d.version = "valkey", info["valkey_version"]
	}
	d.cluster = info["redis_mode"] == "cluster" || info["server_mode"] == "cluster"
	add := func(host, port, serverName string, primary bool) {
		addr := net.JoinHostPort(host, port)
		other, err := dialValkey(ctx, a, addr, serverName)
		if err != nil {
			d.unreachable = errors.Join(d.unreachable, err)
			return
		}
		d.nodes = append(d.nodes, &valkeyNode{addr: addr, c: other, primary: primary})
	}
	if d.cluster {
		raw, err := c.String(ctx, "CLUSTER", "NODES")
		if err != nil {
			return fail(fmt.Errorf("list the cluster's nodes: %w", err))
		}
		for _, n := range parseClusterNodes(raw) {
			switch {
			case n.myself:
				first.primary = n.primary
			case n.host == "":
				d.unreachable = errors.Join(d.unreachable, fmt.Errorf("a cluster node announces no address"))
			default:
				add(n.host, n.port, n.serverName, n.primary)
			}
		}
		return d, nil
	}
	if raw, err = c.String(ctx, "INFO", "replication"); err != nil {
		return fail(fmt.Errorf("read the server's replicas: %w", err))
	}
	info = infoFields(raw)
	d.replica = info["role"] != "master" && info["role"] != "primary"
	for i := 0; ; i++ {
		line, ok := info["slave"+strconv.Itoa(i)]
		if !ok {
			return d, nil
		}
		fields := map[string]string{}
		for _, f := range strings.Split(line, ",") {
			k, val, _ := strings.Cut(f, "=")
			fields[k] = val
		}
		add(fields["ip"], fields["port"], fields["ip"], false)
	}
}

type clusterNode struct {
	host, port, serverName string
	myself, primary        bool
}

// parseClusterNodes reads CLUSTER NODES: "<id> <ip:port@bus[,hostname]> <flags> …". Nodes still joining are left out;
// failed ones are not, since they hold users of their own and may come back.
func parseClusterNodes(raw string) []clusterNode {
	var out []clusterNode
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		flags := strings.Split(f[2], ",")
		if slices.Contains(flags, "handshake") {
			continue
		}
		addr, extra, _ := strings.Cut(f[1], ",")
		addr, _, _ = strings.Cut(addr, "@")
		n := clusterNode{myself: slices.Contains(flags, "myself"), primary: slices.Contains(flags, "master")}
		if i := strings.LastIndex(addr, ":"); i > 0 && !slices.Contains(flags, "noaddr") {
			n.host, n.port = strings.Trim(addr[:i], "[]"), addr[i+1:]
		}
		n.serverName = n.host
		if name, _, _ := strings.Cut(extra, ","); name != "" && !strings.Contains(name, "=") {
			n.serverName = name // the announced host name is what its certificate names
		}
		out = append(out, n)
	}
	return out
}

// major is the first number of a version such as "7.4.12".
func major(version string) int {
	s, _, _ := strings.Cut(version, ".")
	n, _ := strconv.Atoi(s)
	return n
}

func (d *valkeyDeployment) unsupported() string {
	switch {
	case d.provider == "redis" && major(d.version) < minRedis:
		return "Redis 7 or newer is required"
	case d.provider == "valkey" && major(d.version) < minValkey:
		return "Valkey 7.2 or newer is required"
	case d.replica:
		return "the registered server is a replica; register the primary"
	}
	return ""
}

// pairs reads an answer of alternating names and values, as RESP2 gives a map.
func pairs(v any) map[string]any {
	items, _ := v.([]any)
	out := map[string]any{}
	for i := 0; i+1 < len(items); i += 2 {
		if k, ok := items[i].(string); ok {
			out[k] = items[i+1]
		}
	}
	return out
}

func stringsOf(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, i := range items {
		if s, ok := i.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// getUser is ACL GETUSER; found is false for a user the server does not have.
func (n *valkeyNode) getUser(ctx context.Context, name string) (u map[string]any, found bool, err error) {
	v, err := n.c.Do(ctx, "ACL", "GETUSER", name)
	if err != nil {
		return nil, false, fmt.Errorf("read user %q on %s: %w", name, n.addr, err)
	}
	if v == nil {
		return nil, false, nil
	}
	return pairs(v), true, nil
}

// exposed is why a server must hold no tenant's data, or "": without a password the default user lets anybody who
// reaches the server read everything, and without an ACL file the users Matura creates are lost at a restart.
func (n *valkeyNode) exposed(ctx context.Context) (string, error) {
	u, found, err := n.getUser(ctx, "default")
	if err != nil {
		return "", err
	}
	if found {
		flags := stringsOf(u["flags"])
		commands, _ := u["commands"].(string)
		if slices.Contains(flags, "on") && slices.Contains(flags, "nopass") && commands != "-@all" {
			return fmt.Sprintf("the default user of %s needs no password, so anybody who reaches it can read every "+
				"app's data: give it a password or turn it off", n.addr), nil
		}
	}
	v, err := n.c.Do(ctx, "CONFIG", "GET", "aclfile")
	if err != nil {
		return "", fmt.Errorf("read the configuration of %s: %w", n.addr, err)
	}
	if c := stringsOf(v); len(c) < 2 || c[1] == "" {
		return fmt.Sprintf("%s has no ACL file (the aclfile setting), so the users Matura creates would be lost when it "+
			"restarts", n.addr), nil
	}
	return "", nil
}

// ready refuses a deployment a binding's user must not be created or changed on.
func (d *valkeyDeployment) ready(ctx context.Context) error {
	if why := d.unsupported(); why != "" {
		return errors.New(why)
	}
	if d.unreachable != nil {
		return fmt.Errorf("every server of the instance has to be reached: %w", d.unreachable)
	}
	for _, n := range d.nodes {
		why, err := n.exposed(ctx)
		if err != nil {
			return err
		}
		if why != "" {
			return errors.New(why)
		}
	}
	return nil
}

// save writes the server's users to its ACL file. A server without one has nothing to write: Observe reports it.
func (n *valkeyNode) save(ctx context.Context) error {
	v, err := n.c.Do(ctx, "CONFIG", "GET", "aclfile")
	if err != nil {
		return fmt.Errorf("read the configuration of %s: %w", n.addr, err)
	}
	if c := stringsOf(v); len(c) < 2 || c[1] == "" {
		return nil
	}
	if _, err := n.c.Do(ctx, "ACL", "SAVE"); err != nil {
		return fmt.Errorf("save the users of %s to its ACL file: %w", n.addr, err)
	}
	return nil
}

// hashed is a password as ACL rules take it, so that no password is sent to be logged or shown.
func hashed(password string) string {
	sum := sha256.Sum256([]byte(password))
	return "#" + hex.EncodeToString(sum[:])
}

var aclHash = regexp.MustCompile(`#[0-9a-f]{64}`)

// rulesFor are the rules of a user limited to the keys and channels that start with prefix.
func (n *valkeyNode) rulesFor(ctx context.Context, prefix, password string, enabled bool) ([]string, error) {
	state := "off"
	if enabled {
		state = "on"
	}
	rules := []string{"reset", state, hashed(password), "~" + prefix + "*", "&" + prefix + "*"}
	rules = append(rules, valkeyRules...)
	for _, r := range valkeyOptionalRules {
		v, err := n.c.Do(ctx, "COMMAND", "INFO", strings.TrimPrefix(r, "+"))
		if err != nil {
			return nil, fmt.Errorf("ask %s which commands it has: %w", n.addr, err)
		}
		if items, ok := v.([]any); ok && len(items) == 1 && items[0] != nil {
			rules = append(rules, r)
		}
	}
	return rules, nil
}

// setUser makes a user be exactly what the rules say, in one command: a rule refused leaves the user as it was.
// Connections the user has open stay open.
func (n *valkeyNode) setUser(ctx context.Context, name string, rules []string) error {
	if _, err := n.c.Do(ctx, append([]string{"ACL", "SETUSER", name}, rules...)...); err != nil {
		return fmt.Errorf("set user %q on %s: %s", name, n.addr, aclHash.ReplaceAllString(err.Error(), "#…"))
	}
	return nil
}

// put sets a user on one server and saves it.
func (n *valkeyNode) put(ctx context.Context, name, prefix, password string, enabled bool) error {
	rules, err := n.rulesFor(ctx, prefix, password, enabled)
	if err != nil {
		return err
	}
	if err := n.setUser(ctx, name, rules); err != nil {
		return err
	}
	return n.save(ctx)
}

// Check logs in to every server of the instance and reports whether it can be used for bindings.
func (v *Valkey) Check(ctx context.Context, instance uuid.UUID) (store.ServerCheck, error) {
	d, err := v.open(ctx, instance)
	if errors.Is(err, store.ErrNotFound) {
		return store.ServerCheck{}, err
	}
	if err != nil {
		return store.ServerCheck{Error: err.Error()}, nil
	}
	defer d.close()
	c := store.ServerCheck{ServerVersion: d.version, Provider: d.provider, Cluster: d.cluster}
	problem := func() string {
		if err := d.ready(ctx); err != nil {
			return err.Error()
		}
		for _, n := range d.nodes {
			me, err := n.c.String(ctx, "ACL", "WHOAMI")
			if err != nil {
				return err.Error()
			}
			// what provisioning, suspension, rotation, drops and the drift pass run
			for _, cmd := range [][]string{{"ACL", "SETUSER", "x"}, {"ACL", "GETUSER", "x"}, {"ACL", "DELUSER", "x"},
				{"ACL", "SAVE"}, {"CLIENT", "KILL", "USER", "x"}, {"CLIENT", "LIST"}, {"SELECT", "0"}, {"SCAN", "0"},
				{"UNLINK", "x"}, {"INFO", "keyspace"}, {"CONFIG", "GET", "aclfile"}, {"COMMAND", "INFO", "get"}} {
				answer, err := n.c.String(ctx, append([]string{"ACL", "DRYRUN", me}, cmd...)...)
				if err != nil {
					return fmt.Sprintf("the admin user cannot check its permissions on %s: %v", n.addr, err)
				}
				if answer != "OK" {
					return fmt.Sprintf("the admin user lacks a permission on %s: %s", n.addr, answer)
				}
			}
		}
		return ""
	}()
	c.Error, c.OK = problem, problem == ""
	return c, nil
}

// Admit refuses what an ACL user cannot be made for.
func (v *Valkey) Admit(j store.PlacementJob) error {
	if !slices.Contains(store.ValkeyModes, j.Mode) {
		return fmt.Errorf("unknown valkey mode %q", j.Mode)
	}
	return nil
}

// valkeyUser is the name of a binding's user. "." is in no slug or service name.
func valkeyUser(j store.PlacementJob) string {
	name := j.AppSlug + "." + j.Service
	if j.Mode == "shared" {
		return name + ".app"
	}
	return name + ".t." + strings.ReplaceAll(j.TenantID.String(), "-", "")
}

// userPrefix is what a user's patterns allow: its tenant's prefix, or for the shared mode's user the namespace every
// shared tenant's prefix is in.
func userPrefix(mode, app, service, keyPrefix string) string {
	if mode != "shared" {
		return keyPrefix
	}
	return store.ValkeyNamespace(app, service, mode, strings.HasPrefix(keyPrefix, "{"))
}

// Ensure creates the binding's user on every server of the instance. A user that exists is set again, which keeps its
// open connections.
func (v *Valkey) Ensure(ctx context.Context, instance uuid.UUID, j store.PlacementJob,
	login Login) (store.Provisioned, error) {
	out := store.Provisioned{RolePassword: login.Password}
	d, err := v.open(ctx, instance)
	if err != nil {
		return out, err
	}
	defer d.close()
	if err := d.ready(ctx); err != nil {
		return out, err
	}
	out.Role, out.Provider = valkeyUser(j), d.provider
	out.KeyPrefix = store.ValkeyKeyPrefix(j.AppSlug, j.Service, j.Mode, j.TenantID, d.cluster)
	out.Label = out.KeyPrefix
	prefix := userPrefix(j.Mode, j.AppSlug, j.Service, out.KeyPrefix)
	for _, n := range d.nodes {
		if err := n.put(ctx, out.Role, prefix, login.Password, true); err != nil {
			return out, err
		}
	}
	return out, nil
}

// Suspend turns a tenant's user off and closes its connections, on every server that can be reached; it fails while
// one cannot.
func (v *Valkey) Suspend(ctx context.Context, j store.RoleJob) error {
	d, err := v.open(ctx, j.DBServerID)
	if err != nil {
		return err
	}
	defer d.close()
	failed := d.unreachable
	for _, n := range d.nodes {
		failed = errors.Join(failed, n.disable(ctx, j.Role))
	}
	return failed
}

func (n *valkeyNode) disable(ctx context.Context, user string) error {
	if _, found, err := n.getUser(ctx, user); err != nil || !found { // one already gone has nothing left to close
		return err
	}
	// first, so that no session starts while the others are ended
	if err := n.setUser(ctx, user, []string{"off"}); err != nil {
		return err
	}
	if _, err := n.c.Do(ctx, "CLIENT", "KILL", "USER", user); err != nil {
		return fmt.Errorf("close the connections of user %q on %s: %w", user, n.addr, err)
	}
	list, err := n.c.String(ctx, "CLIENT", "LIST")
	if err != nil {
		return fmt.Errorf("list the connections of %s: %w", n.addr, err)
	}
	if strings.Contains(list, " user="+user+" ") {
		return fmt.Errorf("connections of user %q on %s have not closed yet", user, n.addr)
	}
	// last: a file that cannot be written must not hold up the suspension, only its record
	return n.save(ctx)
}

// Resume lets a tenant's user log in again, making it where a server no longer has it.
func (v *Valkey) Resume(ctx context.Context, j store.RoleJob) error {
	prefix, err := v.Store.BindingPrefix(ctx, j.PlacementID)
	if err != nil {
		return err
	}
	if prefix == "" {
		return fmt.Errorf("binding %s names no key prefix", j.PlacementID)
	}
	password, _, perr := v.Store.BindingPasswords(ctx, v.Keys, j.PlacementID)
	d, err := v.open(ctx, j.DBServerID)
	if err != nil {
		return err
	}
	defer d.close()
	failed := d.unreachable
	for _, n := range d.nodes {
		_, found, err := n.getUser(ctx, j.Role)
		switch {
		case err != nil:
		case perr == nil:
			err = n.put(ctx, j.Role, prefix, password, true)
		case !found: // its password cannot be opened: it cannot be made again
			err = perr
		default:
			if err = n.setUser(ctx, j.Role, []string{"on"}); err == nil {
				err = n.save(ctx)
			}
		}
		failed = errors.Join(failed, err)
	}
	return failed
}

// Rotate gives a user a new password in place, on every server of the instance. Open connections are not affected.
func (v *Valkey) Rotate(ctx context.Context, instance uuid.UUID, change func(SetPasswords) error) error {
	d, err := v.open(ctx, instance)
	if err != nil {
		return err
	}
	defer d.close()
	if d.unreachable != nil {
		return fmt.Errorf("every server of the instance has to be reached: %w", d.unreachable)
	}
	return change(func(user, owner, password, _ string) error {
		if owner != "" {
			return errors.New("a valkey binding has one login")
		}
		ctx, cancel := context.WithTimeout(ctx, passwordTimeout)
		defer cancel()
		// everything that could refuse, before any server is changed: SETUSER on a missing user would make one
		for _, n := range d.nodes {
			_, found, err := n.getUser(ctx, user)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%s has no user %q; the drift check makes it again", n.addr, user)
			}
			if err := n.save(ctx); err != nil {
				return err
			}
		}
		for _, n := range d.nodes {
			if err := n.setUser(ctx, user, []string{"resetpass", hashed(password)}); err != nil {
				return err
			}
			if err := n.save(ctx); err != nil {
				return err
			}
		}
		return nil
	})
}

// Drop removes a retired tenant's user, which closes its connections, and then every key under the tenant's prefix.
// The shared mode's user belongs to the app's other tenants and stays.
func (v *Valkey) Drop(ctx context.Context, j store.PlacementJob) error {
	if j.DBServerID == nil || j.RoleName == nil || j.KeyPrefix == nil || *j.KeyPrefix == "" {
		return nil
	}
	d, err := v.open(ctx, *j.DBServerID)
	if err != nil {
		return err
	}
	defer d.close()
	if d.unreachable != nil {
		return fmt.Errorf("every server of the instance has to be reached: %w", d.unreachable)
	}
	if j.Mode != "shared" {
		for _, n := range d.nodes {
			if _, err := n.c.Do(ctx, "ACL", "DELUSER", *j.RoleName); err != nil {
				return fmt.Errorf("delete user %q on %s: %w", *j.RoleName, n.addr, err)
			}
			if err := n.save(ctx); err != nil {
				return err
			}
		}
	}
	// a prefix that does not end a tenant's namespace would sweep other tenants' keys
	if !strings.HasSuffix(*j.KeyPrefix, j.TenantID.String()+":") &&
		!strings.HasSuffix(*j.KeyPrefix, j.TenantID.String()+"}:") {
		return fmt.Errorf("key prefix %q is not the tenant's", *j.KeyPrefix)
	}
	for _, n := range d.nodes {
		if !n.primary {
			continue
		}
		if err := n.unlink(ctx, *j.KeyPrefix); err != nil {
			return err
		}
	}
	return nil
}

// globEscape makes a string match only itself in a MATCH pattern.
var globEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

// unlink removes every key that starts with prefix, in every numbered database that holds keys.
func (n *valkeyNode) unlink(ctx context.Context, prefix string) error {
	raw, err := n.c.String(ctx, "INFO", "keyspace")
	if err != nil {
		return fmt.Errorf("list the databases of %s: %w", n.addr, err)
	}
	var dbs []string
	for name := range infoFields(raw) {
		if db, ok := strings.CutPrefix(name, "db"); ok {
			dbs = append(dbs, db)
		}
	}
	sort.Strings(dbs)
	for _, db := range dbs {
		if _, err := n.c.Do(ctx, "SELECT", db); err != nil {
			return fmt.Errorf("select database %s of %s: %w", db, n.addr, err)
		}
		for cursor := "0"; ; {
			v, err := n.c.Do(ctx, "SCAN", cursor, "MATCH", globEscape.Replace(prefix)+"*", "COUNT", "1000")
			if err != nil {
				return fmt.Errorf("scan %s: %w", n.addr, err)
			}
			answer, _ := v.([]any)
			if len(answer) != 2 {
				return fmt.Errorf("scan %s: an unexpected answer", n.addr)
			}
			if keys := stringsOf(answer[1]); len(keys) > 0 {
				// on a cluster the prefix is a hash tag, so these share a slot
				if _, err := n.c.Do(ctx, append([]string{"UNLINK"}, keys...)...); err != nil {
					return fmt.Errorf("unlink keys on %s: %w", n.addr, err)
				}
			}
			if cursor, _ = answer[0].(string); cursor == "0" {
				break
			}
			if cursor == "" {
				return fmt.Errorf("scan %s: an unexpected cursor", n.addr)
			}
		}
	}
	return nil
}

// Observe looks, on every server, for the binding's user and at what it may do. A missing user holds no data, so it
// is made again, with the password Matura holds. To compare permissions as the server words them, it sets up a user
// that cannot log in with the rules the binding's should have, reads it and deletes it.
func (v *Valkey) Observe(ctx context.Context, j store.DriftJob) ([]Finding, error) {
	if j.KeyPrefix == nil || *j.KeyPrefix == "" {
		return nil, fmt.Errorf("binding %s names no key prefix", j.BindingID)
	}
	prefix := userPrefix(j.Mode, j.AppSlug, j.Service, *j.KeyPrefix)
	current, pending, perr := v.Store.BindingPasswords(ctx, v.Keys, j.BindingID)
	d, err := v.open(ctx, j.Instance)
	if err != nil {
		return nil, err
	}
	defer d.close()
	var found []Finding
	enabled := j.Mode == "shared" || !j.LoginDisabled
	for _, n := range d.nodes {
		addr := n.addr
		why, err := n.exposed(ctx)
		if err != nil {
			return nil, err
		}
		if why != "" {
			found = append(found, Finding{What: why})
		}
		// repair makes the user again, on this server, from what Matura holds
		allow := enabled
		repair := func(what string) {
			f := Finding{What: what}
			if perr == nil {
				f.Repair = func(ctx context.Context) error {
					d, err := v.open(ctx, j.Instance)
					if err != nil {
						return err
					}
					defer d.close()
					for _, n := range d.nodes {
						if n.addr == addr {
							return n.put(ctx, j.Role, prefix, current, allow)
						}
					}
					return fmt.Errorf("%s cannot be reached", addr)
				}
			}
			found = append(found, f)
		}
		u, ok, err := n.getUser(ctx, j.Role)
		if err != nil {
			return nil, err
		}
		if !ok {
			repair(fmt.Sprintf("user %q is missing on %s", j.Role, addr))
			continue
		}
		flags := stringsOf(u["flags"])
		switch on := slices.Contains(flags, "on"); {
		case j.Mode == "shared" && !on:
			allow = false // somebody turned it off: a repair of what else differs leaves it off
			found = append(found, Finding{What: fmt.Sprintf("user %q cannot log in on %s", j.Role, addr)})
		case on != enabled:
			what := "user %q cannot log in on %s, though its tenant is not suspended"
			if j.LoginDisabled {
				what = "user %q of a suspended tenant can log in on %s"
			}
			found = append(found, Finding{What: fmt.Sprintf(what, j.Role, addr), Access: true})
		}
		rules, err := n.rulesFor(ctx, prefix, current, false)
		if err != nil {
			return nil, err
		}
		probe := j.Role + ".check"
		if err := n.setUser(ctx, probe, rules); err != nil {
			return nil, err
		}
		want, _, err := n.getUser(ctx, probe)
		if _, derr := n.c.Do(ctx, "ACL", "DELUSER", probe); err == nil {
			err = derr
		}
		if err != nil {
			return nil, err
		}
		delete(want, "flags")
		delete(u, "flags")
		held, expected := stringsOf(u["passwords"]), stringsOf(want["passwords"])
		delete(want, "passwords")
		delete(u, "passwords")
		wrongPassword := slices.Contains(flags, "nopass")
		if perr == nil {
			next := []string{strings.TrimPrefix(hashed(pending), "#")} // a change under way may have reached it
			wrongPassword = wrongPassword || !slices.Equal(held, expected) && !(pending != "" && slices.Equal(held, next))
		}
		switch {
		case fmt.Sprint(u) != fmt.Sprint(want): // fmt prints maps with their keys sorted
			repair(fmt.Sprintf("user %q may do other than its binding says on %s", j.Role, addr))
		case wrongPassword:
			repair(fmt.Sprintf("user %q has other passwords than Matura gave it on %s", j.Role, addr))
		}
	}
	if len(found) == 0 && d.unreachable != nil {
		return nil, d.unreachable
	}
	return found, nil
}
