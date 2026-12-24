// SPDX-License-Identifier: Apache-2.0

package maturapg_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturapg"
)

// The contract tables in every tenant's storage (plan 24-contract), on a real PostgreSQL: each change reaches the
// storage of its tenant and no other, one storage that cannot be written neither blocks the rest nor loses its
// changes, and storage that is new or has moved gets a full copy.

type object = map[string]any

// directory is fakeMatura with a directory per tenant, the change feed and snapshots.
type directory struct {
	*fakeMatura
	client *matura.Client

	dmu          sync.Mutex
	feed         []object
	version      int64
	pruned       int
	users        map[string]object
	workspaces   map[string][]object
	memberships  map[string][]object
	ports        map[string]int                       // tenant -> the port its credentials name instead
	credentialOf map[string]string                    // tenant -> answer its credentials call with this tenant's
	snapshotOf   map[string]string                    // tenant -> its snapshot holds this tenant's memberships
	noPlacement  string                               // the placement call fails for this tenant
	asks         []string                             // the query of each snapshot call
	paged        bool                                 // a tenant's users come on a second page
	manyRows     bool                                 // a snapshot without a limit is too large, and users= is not known
	slow         func(tenant string, r *http.Request) // called before a tenant's snapshot is answered
}

func newEmptyDirectory(t *testing.T) *directory {
	f := newFakeMatura(t)
	d := &directory{fakeMatura: f, users: map[string]object{}, workspaces: map[string][]object{},
		memberships: map[string][]object{}, ports: map[string]int{}, credentialOf: map[string]string{},
		snapshotOf: map[string]string{}}
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	d.client = matura.NewClient(srv.URL, f.app, "secret")
	return d
}

func newDirectory(t *testing.T) (*directory, map[string][2]*fakeTenant, []*fakeTenant) {
	d := newEmptyDirectory(t)
	by := map[string][2]*fakeTenant{}
	var all []*fakeTenant
	for _, m := range []string{"shared", "schema", "database"} {
		pair := [2]*fakeTenant{d.add(m), d.add(m)}
		by[m] = pair
		all = append(all, pair[0], pair[1])
	}
	for _, tn := range all {
		d.migrate(tn)
	}
	return d, by, all
}

// next is the next version.
func (d *directory) next() int64 { d.version++; return d.version }

func (d *directory) emit(typ, obj string, payload object, tenant string) *matura.Event {
	n := len(d.feed) + 1
	if payload["version"] == nil {
		payload["version"] = d.next()
	}
	e := object{"id": fmt.Sprintf("evt_%s_%d", d.app, n), "sequence": strconv.Itoa(n), "type": "matura." + typ,
		"data": object{"object": obj, "version": payload["version"], obj: payload}}
	if tenant != "" {
		e["tenantid"] = tenant
	}
	d.feed = append(d.feed, e)
	raw, _ := json.Marshal(e)
	var out matura.Event
	if err := json.Unmarshal(raw, &out); err != nil {
		d.t.Fatal(err)
	}
	return &out
}

func (d *directory) add(mode string) *fakeTenant {
	tn := d.tenant(mode)
	d.set(tn, func(t *fakeTenant) { t.state = "provisioned" })
	d.dmu.Lock()
	d.emit("tenant.created", "tenant", d.record(tn.id), tn.id)
	d.dmu.Unlock()
	d.member(tn.id, "")
	return tn
}

func (d *directory) record(tid string) object {
	return object{"id": tid, "slug": "s" + tid, "name": "N " + tid, "status": "active", "version": 1}
}

func (d *directory) member(tid, user string) string {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	if user == "" {
		user = newUUID()
		d.users[user] = object{"id": user, "email": user + "@x.test", "status": "active", "version": d.next()}
		d.emit("user.created", "user", d.users[user], "")
	}
	m := object{"tenant_id": tid, "user_id": user, "tenant_role": "member", "status": "active", "version": d.next()}
	d.memberships[tid] = append(d.memberships[tid], m)
	d.emit("membership.added", "membership", m, tid)
	return user
}

func (d *directory) workspace(tid, name string) *matura.Event {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	w := object{"id": newUUID(), "tenant_id": tid, "name": name, "status": "active", "version": d.next()}
	d.workspaces[tid] = append(d.workspaces[tid], w)
	return d.emit("workspace.created", "workspace", w, tid)
}

func (d *directory) rename(user, name string) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	u := object{"id": user, "email": user + "@x.test", "display_name": name, "status": "active", "version": d.next()}
	d.users[user] = u
	d.emit("user.updated", "user", u, "")
}

func (d *directory) emitPlacement(tn *fakeTenant) *matura.Event {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	return d.emit("placement.updated", "placement", object{"id": newUUID(), "tenant_id": tn.id, "mode": tn.mode,
		"manager": "platform", "state": "ready"}, tn.id)
}

func (d *directory) role(name string) *matura.Event {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	return d.emit("app.role.created", "app_role", object{"name": name, "permissions": []string{"x.read"}}, "")
}

func (d *directory) members(tid string) []string {
	var out []string
	for _, m := range d.memberships[tid] {
		out = append(out, m["user_id"].(string))
	}
	return out
}

func (d *directory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.URL.Path, "/")
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	d.dmu.Lock()
	if tid := r.URL.Query().Get("tenant"); parts[4] == "snapshot" {
		d.asks = append(d.asks, r.URL.RawQuery)
		if slow := d.slow; slow != nil && tid != "" {
			d.dmu.Unlock()
			slow(tid, r)
			d.dmu.Lock()
		}
	}
	switch parts[4] {
	case "snapshot":
		defer d.dmu.Unlock()
		tid := r.URL.Query().Get("tenant")
		head := len(d.feed)
		if tid == "" {
			d.mu.Lock()
			defer d.mu.Unlock()
			var tenants []string
			for _, id := range d.order {
				if d.tenants[id].state != "deleted" {
					tenants = append(tenants, id)
				}
			}
			reply(200, object{"cursor": head, "tenants": tenants})
			return
		}
		q := r.URL.Query()
		if d.manyRows && !q.Has("limit") {
			reply(422, object{"type": "urn:matura:problem:too-many-rows"})
			return
		}
		members := d.memberships[tid]
		if other := d.snapshotOf[tid]; other != "" {
			members = d.memberships[other]
		}
		var users []object
		for _, m := range members {
			users = append(users, d.users[m["user_id"].(string)])
		}
		out := object{"cursor": head, "tenant": d.record(tid), "workspaces": d.workspaces[tid],
			"memberships": members, "users": users}
		switch {
		case q.Has("users"):
			asked := strings.Split(q.Get("users"), ",")
			out = object{"cursor": head, "tenant": d.record(tid), "users": slices.DeleteFunc(users,
				func(u object) bool { return !slices.Contains(asked, u["id"].(string)) })}
		case d.paged && q.Get("page") == "":
			delete(out, "users")
			out["next_page"] = "users"
		case d.paged:
			out = object{"cursor": head, "tenant": d.record(tid), "users": users}
		}
		reply(200, out)
	case "changes":
		defer d.dmu.Unlock()
		after, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		if after < d.pruned {
			reply(410, object{"detail": "cursor expired"})
			return
		}
		end := min(after+3, len(d.feed)) // small pages: a run takes several
		reply(200, object{"items": d.feed[after:end], "next_cursor": strconv.Itoa(end),
			"has_more": end < len(d.feed)})
	default:
		tid := parts[5]
		other, port, lost := d.credentialOf[tid], d.ports[tid], d.noPlacement == tid && len(parts) <= 6
		d.dmu.Unlock()
		if lost {
			reply(503, object{})
			return
		}
		if len(parts) <= 6 || (other == "" && port == 0) {
			d.fakeMatura.ServeHTTP(w, r)
			return
		}
		if other != "" {
			r.URL.Path = strings.Replace(r.URL.Path, tid, other, 1)
			d.fakeMatura.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		d.fakeMatura.ServeHTTP(rec, r)
		var out object
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if rec.Code == 200 {
			out["host"], out["port"] = "127.0.0.1", port
		}
		reply(rec.Code, out)
	}
}

func (d *directory) change(fn func()) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	fn()
}

// ownerConn runs fn on the tenant's storage as the owner.
func (d *directory) ownerConn(tn *fakeTenant, fn func(ctx context.Context, c *pgx.Conn) error) {
	d.t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, d.dsn(tn.database, tn.owner, d.passwords[tn.owner]))
	must(d.t, err)
	defer c.Close(ctx)
	if tn.schema != "" {
		_, err = c.Exec(ctx, `SET search_path = `+tn.schema)
		must(d.t, err)
	}
	must(d.t, fn(ctx, c))
}

func (d *directory) migrate(tn *fakeTenant) {
	d.ownerConn(tn, func(ctx context.Context, c *pgx.Conn) error {
		return maturapg.NewContract().Create(ctx, c, tn.mode == "shared")
	})
	d.set(tn, func(t *fakeTenant) { t.state = "ready" })
}

func (d *directory) column(tn *fakeTenant, sql string, args ...any) []string {
	d.t.Helper()
	var out []string
	d.ownerConn(tn, func(ctx context.Context, c *pgx.Conn) error {
		rows, err := c.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	slices.Sort(out)
	return slices.Compact(out)
}

func (d *directory) names(tn *fakeTenant) []string {
	return d.column(tn, `SELECT name FROM matura_workspace`)
}

func (d *directory) sync(contract *maturapg.Contract) *maturapg.TenantSync {
	if contract == nil {
		contract = maturapg.NewContract()
	}
	return &maturapg.TenantSync{Client: d.client, App: d.app, Contract: contract}
}

// isolated: every storage holds its own tenants' rows, with their members' profiles, and nobody else's.
func (d *directory) isolated(by map[string][2]*fakeTenant) {
	d.t.Helper()
	groups := [][]*fakeTenant{{by["shared"][0], by["shared"][1]}}
	for _, m := range []string{"schema", "database"} {
		groups = append(groups, []*fakeTenant{by[m][0]}, []*fakeTenant{by[m][1]})
	}
	for _, g := range groups {
		var ids, users []string
		for _, tn := range g {
			ids = append(ids, tn.id)
			users = append(users, d.members(tn.id)...)
		}
		slices.Sort(ids)
		slices.Sort(users)
		users = slices.Compact(users)
		for what, want := range map[string][]string{`SELECT id::text FROM matura_tenant`: ids,
			`SELECT tenant_id::text FROM matura_membership`: ids, `SELECT id::text FROM matura_user`: users} {
			if got := d.column(g[0], what); !slices.Equal(got, want) {
				d.t.Fatalf("%s %s: %s = %v, want %v", g[0].mode, g[0].database, what, got, want)
			}
		}
		for _, tid := range d.column(g[0], `SELECT tenant_id::text FROM matura_workspace`) {
			if !slices.Contains(ids, tid) {
				d.t.Fatalf("CROSSED: a workspace of %s in the storage of %v", tid, ids)
			}
		}
	}
}

func catchUp(t *testing.T, s *maturapg.TenantSync) *maturapg.SyncReport {
	t.Helper()
	report, err := s.CatchUp(bg, 0)
	must(t, err)
	return report
}

func clean(t *testing.T, r *maturapg.SyncReport) {
	t.Helper()
	if !r.OK() || len(r.Waiting) != 0 {
		t.Fatalf("applied %d, waiting %v, failed %v", r.Applied, r.Waiting, r.Failed)
	}
}

func TestTenantSyncRoutes(t *testing.T) {
	d, by, all := newDirectory(t)
	var ran int
	var mu sync.Mutex
	contract := maturapg.NewContract()
	contract.On("membership", func(_ context.Context, _ maturapg.Executor, e *matura.Event) error {
		mu.Lock()
		defer mu.Unlock()
		if e.ID != "" {
			ran++
		}
		return nil
	})
	s := d.sync(contract)
	first := catchUp(t, s)
	clean(t, first)
	if len(first.Copied) != len(all) {
		t.Fatalf("copied %v", first.Copied)
	}
	d.isolated(by)

	known := d.members(by["database"][0].id)[0]
	d.member(by["schema"][0].id, known)
	d.rename(known, "In two")
	for _, tn := range all {
		d.member(tn.id, "")
		d.workspace(tn.id, "w "+tn.id)
	}
	d.role("editor")
	ran = 0
	clean(t, catchUp(t, s))
	d.isolated(by)
	for _, tn := range all {
		if !slices.Contains(d.names(tn), "w "+tn.id) {
			t.Fatalf("%s: %v", tn.mode, d.names(tn))
		}
		if got := d.column(tn, `SELECT name FROM matura_app_role`); !slices.Equal(got, []string{"editor"}) {
			t.Fatalf("%s: roles %v", tn.mode, got)
		}
	}
	for _, tn := range []*fakeTenant{by["database"][0], by["schema"][0]} {
		got := d.column(tn, `SELECT display_name FROM matura_user WHERE id = $1`, known)
		if !slices.Equal(got, []string{"In two"}) {
			t.Fatalf("%s: %v", tn.mode, got)
		}
	}
	if ran != 7 {
		t.Fatalf("the membership hook ran %d times for 7 events", ran)
	}
	// a member known before arrives with their profile, although it changed before this storage had them
	d.member(by["database"][1].id, known)
	clean(t, catchUp(t, s))
	got := d.column(by["database"][1], `SELECT display_name FROM matura_user WHERE id = $1`, known)
	if !slices.Equal(got, []string{"In two"}) {
		t.Fatalf("the new member's profile: %v", got)
	}
}

func TestTenantSyncPrunesEveryInbox(t *testing.T) {
	d, _, all := newDirectory(t)
	s := d.sync(maturapg.NewContract())
	clean(t, catchUp(t, s))
	add := func(id string, days int) {
		for _, tn := range all {
			d.column(tn, `INSERT INTO matura_inbox VALUES ($1, now() - make_interval(days => $2))
				ON CONFLICT DO NOTHING RETURNING event_id`, id, days)
		}
	}
	ids := func(tn *fakeTenant) []string { return d.column(tn, `SELECT event_id FROM matura_inbox`) }
	add("old", 8)
	add("fresh", 6)
	s.ForgetPruning() // an hour has passed
	clean(t, catchUp(t, s))
	for _, tn := range all {
		if got := ids(tn); !slices.Contains(got, "fresh") || slices.Contains(got, "old") {
			t.Fatalf("%s: inbox %v", tn.mode, got)
		}
	}
	add("older", 8)
	clean(t, catchUp(t, s))
	if got := ids(all[0]); !slices.Contains(got, "older") {
		t.Fatalf("pruned again within the hour: %v", got)
	}
}

func TestTenantSyncUnavailableStorage(t *testing.T) {
	d, by, all := newDirectory(t)
	bad, good := by["shared"][0], by["shared"][1]
	broken := true
	var mu sync.Mutex
	seen := map[string]bool{}
	contract := maturapg.NewContract()
	contract.On("matura.workspace.created", func(_ context.Context, _ maturapg.Executor, e *matura.Event) error {
		var w struct {
			TenantID string `json:"tenant_id"`
			Name     string `json:"name"`
		}
		if err := e.Decode(&w); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if broken && w.TenantID == bad.id {
			return errors.New("the app's hook fails")
		}
		seen[w.Name] = true
		return nil
	})
	s := d.sync(contract)
	s.RetryAfter = time.Nanosecond
	clean(t, catchUp(t, s))

	unreachable, suspended := by["database"][0], by["schema"][0]
	d.change(func() { d.ports[unreachable.id] = 1 })
	d.set(suspended, func(t *fakeTenant) { t.suspended = true })
	unready := d.add("database")
	s = d.sync(contract) // no credentials held
	// the first TenantSync wrote nothing the new one needs: every place in the feed is in the storage
	for _, round := range []string{"one", "two"} {
		for _, tn := range append(slices.Clone(all), unready) {
			d.workspace(tn.id, round+" "+tn.id)
		}
		r := catchUp(t, s)
		if r.Failed[unreachable.id] == "" || !strings.Contains(r.Waiting[suspended.id], "suspended") ||
			!strings.Contains(r.Waiting[unready.id], "migrate") || r.Failed[bad.id] == "" || r.Failed[good.id] != "" {
			t.Fatalf("waiting %v, failed %v", r.Waiting, r.Failed)
		}
		for _, tn := range all {
			want := tn != unreachable && tn != suspended && tn != bad
			if got := slices.Contains(d.names(tn), round+" "+tn.id); got != want {
				t.Fatalf("%s %s %s: written %v, want %v", round, tn.mode, tn.id, got, want)
			}
		}
	}
	d.change(func() { delete(d.ports, unreachable.id) })
	d.set(suspended, func(t *fakeTenant) { t.suspended = false })
	d.migrate(unready)
	mu.Lock()
	broken = false
	clear(seen)
	mu.Unlock()
	r := catchUp(t, s)
	clean(t, r)
	if !slices.Equal(r.Copied, []string{unready.id}) {
		t.Fatalf("copied %v", r.Copied)
	}
	// a storage that was written before is replayed from the feed, hooks included; the new one is copied
	for _, tn := range []*fakeTenant{unreachable, suspended, bad, unready} {
		for _, round := range []string{"one", "two"} {
			name := round + " " + tn.id
			if !slices.Contains(d.names(tn), name) || (tn != unready && !seen[name]) {
				t.Fatalf("lost %s: stored %v, hook %v", name, d.names(tn), seen[name])
			}
		}
	}
}

func TestTenantSyncUnlocatedSharedTenant(t *testing.T) {
	d, by, _ := newDirectory(t)
	s := d.sync(nil)
	clean(t, catchUp(t, s))
	lost, found := by["shared"][0], by["shared"][1]
	d.change(func() { d.noPlacement = lost.id })
	d.workspace(lost.id, "meanwhile")
	d.workspace(found.id, "other")
	r := catchUp(t, s)
	if r.Failed[lost.id] == "" || !slices.Contains(d.names(found), "other") {
		t.Fatalf("failed %v, %v", r.Failed, d.names(found))
	}
	d.change(func() { d.noPlacement = "" })
	clean(t, catchUp(t, s))
	if !slices.Contains(d.names(lost), "meanwhile") {
		t.Fatalf("lost: %v", d.names(lost))
	}
}

func TestTenantSyncCopies(t *testing.T) {
	d, by, _ := newDirectory(t)
	s := d.sync(nil)
	clean(t, catchUp(t, s))
	moved := by["database"][0]
	// moved to an empty database: copied again, although no event says so
	name := d.app + "_moved"
	d.database(name, moved.user)
	d.set(moved, func(t *fakeTenant) { t.database = name })
	d.migrate(moved)
	r := catchUp(t, s)
	clean(t, r)
	if !slices.Equal(r.Copied, []string{moved.id}) ||
		!slices.Equal(d.column(moved, `SELECT user_id::text FROM matura_membership`), d.members(moved.id)) {
		t.Fatalf("moved: copied %v", r.Copied)
	}
	// a place in the feed older than what the feed keeps
	behind := by["schema"][1]
	d.workspace(behind.id, "missed")
	d.change(func() {
		d.feed[len(d.feed)-1]["data"].(object)["workspace"] = object{}
		d.pruned = len(d.feed)
	})
	r = catchUp(t, s)
	clean(t, r)
	if !slices.Contains(r.Copied, behind.id) || !slices.Contains(d.names(behind), "missed") {
		t.Fatalf("expired: copied %v, %v", r.Copied, d.names(behind))
	}
}

func TestTenantSyncNeverCrosses(t *testing.T) {
	d, by, _ := newDirectory(t)
	s := d.sync(nil)
	clean(t, catchUp(t, s))
	one, two := by["database"][0], by["database"][1]
	forged := d.workspace(one.id, "forged")
	d.change(func() { d.feed = d.feed[:len(d.feed)-1] })
	forged.TenantID = two.id
	if _, err := s.Apply(bg, forged); !errors.Is(err, matura.ErrNotRouted) {
		t.Fatalf("a contradictory event: %v", err)
	}
	// maturad answers one tenant's credentials call with another's storage
	d.change(func() { d.credentialOf[one.id] = two.id })
	d.workspace(one.id, "crossed")
	s = d.sync(nil)
	r := catchUp(t, s)
	if r.Failed[one.id] == "" || slices.Contains(d.names(two), "crossed") {
		t.Fatalf("crossed credentials: %v", r.Failed)
	}
	d.change(func() { delete(d.credentialOf, one.id); d.snapshotOf[one.id] = two.id })
	r, err := s.Refresh(bg, one.id)
	must(t, err)
	if r.Failed[one.id] == "" || len(r.Copied) != 0 {
		t.Fatalf("a foreign snapshot: copied %v, failed %v", r.Copied, r.Failed)
	}
	d.change(func() { delete(d.snapshotOf, one.id) })
	d.isolated(by)

	// storage the app manages: one URL for two tenants, together and one at a time
	for _, tn := range []*fakeTenant{one, two} {
		d.set(tn, func(t *fakeTenant) { t.manager = "app" })
	}
	url := d.dsn(one.database, one.owner, d.passwords[one.owner])
	s = d.sync(nil)
	s.AppManaged = func(matura.Placement) (string, error) { return url, nil }
	r = catchUp(t, s)
	if r.Failed[one.id] == "" || r.Failed[two.id] == "" {
		t.Fatalf("one storage for two tenants: %v", r.Failed)
	}
	r, err = s.Apply(bg, d.workspace(two.id, "wrong place"))
	must(t, err)
	if r.Failed[two.id] == "" || slices.Contains(d.names(one), "wrong place") {
		t.Fatalf("another tenant's storage: %v", r.Failed)
	}
}

func TestTenantSyncWebhooks(t *testing.T) {
	d, by, all := newDirectory(t)
	s := d.sync(nil)
	s.WebhookTimeout, s.RetryAfter = 2*time.Second, time.Minute
	clean(t, catchUp(t, s))
	down, up := by["database"][0], by["database"][1]
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts connections and never answers
	must(t, err)
	defer silent.Close()
	d.change(func() { d.ports[down.id] = silent.Addr().(*net.TCPAddr).Port })
	s = d.sync(nil)
	s.WebhookTimeout, s.RetryAfter = 2*time.Second, time.Minute
	handler := maturapg.NewTenantWebhookHandler("whsec_t", s)
	send := func(e *matura.Event) int {
		t.Helper()
		body, err := json.Marshal(e)
		must(t, err)
		now := time.Now()
		req := httptest.NewRequest(http.MethodPost, "/matura/events", bytes.NewReader(body))
		req.Header.Set("Matura-Signature", matura.Sign([]byte("whsec_t"), now, body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		_, _ = io.Copy(io.Discard, rec.Body)
		return rec.Code
	}
	for i, limit := range []time.Duration{4 * time.Second, time.Second} {
		started := time.Now()
		if code := send(d.workspace(down.id, fmt.Sprintf("late %d", i))); code != 204 || time.Since(started) > limit {
			t.Fatalf("a webhook for a storage that does not answer: %d after %s", code, time.Since(started))
		}
	}
	if code := send(d.workspace(up.id, "now")); code != 204 || !slices.Contains(d.names(up), "now") {
		t.Fatalf("another tenant's webhook: %d %v", code, d.names(up))
	}
	if code := send(d.role("viewer")); code != 204 {
		t.Fatalf("an app-wide event: %d", code)
	}
	for _, tn := range all {
		if tn != down && !slices.Equal(d.column(tn, `SELECT name FROM matura_app_role`), []string{"viewer"}) {
			t.Fatalf("%s misses the role", tn.mode)
		}
	}
	wrong := d.workspace(up.id, "contradiction")
	wrong.TenantID = down.id
	if code := send(wrong); code != 400 {
		t.Fatalf("a contradictory event: %d", code)
	}
	d.change(func() { delete(d.ports, down.id) })
	clean(t, catchUp(t, d.sync(nil)))
	for _, want := range []string{"late 0", "late 1"} {
		if !slices.Contains(d.names(down), want) {
			t.Fatalf("lost %s: %v", want, d.names(down))
		}
	}
	d.isolated(by)
}

// questions is how often placements were asked for, and the queries of the snapshot calls, since the last time.
func (d *directory) questions() (placements int, snapshots []string) {
	d.mu.Lock()
	for what, n := range d.calls {
		if strings.HasPrefix(what, "placement ") {
			placements += n
			delete(d.calls, what)
		}
	}
	d.mu.Unlock()
	d.change(func() { snapshots, d.asks = d.asks, nil })
	return placements, snapshots
}

func (d *directory) version0(tn *fakeTenant) []string {
	return d.column(tn, `SELECT id::text FROM matura_user WHERE version = 0`)
}

// TestTenantSyncManyStorages: an event for every storage asks maturad for no placement once a catch-up has read them,
// and a catch-up connects to each storage once, however many pages the feed has.
func TestTenantSyncManyStorages(t *testing.T) {
	d, by, all := newDirectory(t)
	for range 10 {
		tn := d.add("schema")
		d.migrate(tn)
		all = append(all, tn)
	}
	var dials atomic.Int64
	s := d.sync(nil)
	s.WebhookTimeout = 20 * time.Second
	s.Configure = func(*pgx.ConnConfig) { dials.Add(1) }
	clean(t, catchUp(t, s))
	d.questions()
	person := d.members(all[0].id)[0]
	d.rename(person, "By webhook")
	var renamed matura.Event
	raw, err := json.Marshal(d.feed[len(d.feed)-1])
	must(t, err)
	must(t, json.Unmarshal(raw, &renamed))
	for _, e := range []*matura.Event{&renamed, d.role("viewer")} {
		r, err := s.Apply(bg, e)
		must(t, err)
		clean(t, r)
	}
	if n, snapshots := d.questions(); n != 0 || len(snapshots) != 0 {
		t.Errorf("two webhooks asked for %d placements and %v", n, snapshots)
	}
	if got := d.column(all[0], `SELECT display_name FROM matura_user WHERE id = $1`, person); got[0] != "By webhook" {
		t.Errorf("the profile: %v", got)
	}
	// the tenant's own event ends what is held of it
	moving, err := s.Apply(bg, d.emitPlacement(all[0]))
	must(t, err)
	clean(t, moving)
	if n, _ := d.questions(); n != 1 {
		t.Errorf("a placement event asked for %d placements, want its own", n)
	}

	storages := len(all) - 1 // the two shared tenants have one
	for i := range 12 {      // four pages, each for every storage
		d.rename(person, fmt.Sprint("name ", i))
	}
	dials.Store(0)
	clean(t, catchUp(t, s))
	if n := int(dials.Load()); n != storages {
		t.Errorf("%d connections for %d storages", n, storages)
	}
	// a role with few connections is not kept connected
	d.set(by["database"][0], func(t *fakeTenant) { t.limit = 3 })
	for i := range 12 {
		d.rename(person, fmt.Sprint("again ", i))
	}
	dials.Store(0)
	clean(t, catchUp(t, s))
	if n := int(dials.Load()); n <= storages {
		t.Errorf("%d connections: the limited role was kept connected", n)
	}
}

// TestTenantSyncNewMembers: a new member's profile is one question, however many members the tenant has.
func TestTenantSyncNewMembers(t *testing.T) {
	d, by, _ := newDirectory(t)
	big, shared := by["database"][0], by["shared"][0]
	for range 300 {
		d.member(big.id, "")
	}
	d.change(func() { d.paged = true })
	s := d.sync(nil)
	clean(t, catchUp(t, s))
	if got := d.column(big, `SELECT id::text FROM matura_user`); len(got) != 301 || len(d.version0(big)) != 0 {
		t.Fatalf("%d members copied", len(got))
	}
	d.questions()
	known := d.members(shared.id)[0]
	d.member(big.id, known) // their profile is older than the storage's place in the feed
	clean(t, catchUp(t, s))
	_, asks := d.questions()
	want := []string{"limit=1000", "tenant=" + big.id + "&users=" + known} // the index, and the one user
	if !slices.Equal(asks, want) || len(d.version0(big)) != 0 {
		t.Fatalf("asked %v, want %v; without a profile %v", asks, want, d.version0(big))
	}
	// by webhook
	d.member(big.id, d.members(shared.id)[0])
	other := d.members(by["shared"][1].id)[0]
	d.member(big.id, other)
	var joined matura.Event
	raw, err := json.Marshal(d.feed[len(d.feed)-1])
	must(t, err)
	must(t, json.Unmarshal(raw, &joined))
	r, err := s.Apply(bg, &joined)
	must(t, err)
	clean(t, r)
	if _, asks := d.questions(); !slices.Equal(asks, []string{"tenant=" + big.id + "&users=" + other}) ||
		len(d.version0(big)) != 0 {
		t.Fatalf("asked %v", asks)
	}
	// a maturad that cannot be asked for users leaves the place in the feed where it is
	third := d.members(by["schema"][0].id)[0]
	d.member(big.id, third)
	d.change(func() {
		d.slow = func(string, *http.Request) { panic(http.ErrAbortHandler) }
	})
	if r := catchUp(t, s); r.Failed[big.id] == "" || !slices.Equal(d.version0(big), []string{third}) {
		t.Fatalf("failed %v, without a profile %v", r.Failed, d.version0(big))
	}
	// one that does not know the call is read page by page
	d.change(func() { d.slow, d.manyRows = nil, true })
	clean(t, catchUp(t, s))
	if got := d.version0(big); len(got) != 0 {
		t.Fatalf("without a profile: %v", got)
	}
}

// TestTenantSyncCopiesGoOn: copies made are not made again when a run could not make them all.
func TestTenantSyncCopiesGoOn(t *testing.T) {
	d := newEmptyDirectory(t)
	var ids []string
	tenants := map[string]*fakeTenant{}
	for range 3 {
		tn := d.add("shared")
		d.migrate(tn)
		ids = append(ids, tn.id)
		tenants[tn.id] = tn
	}
	slices.Sort(ids)
	first, second, third := tenants[ids[0]], tenants[ids[1]], tenants[ids[2]]
	d.change(func() { d.paged = true })
	streams := func() []string {
		return d.column(first, `SELECT stream FROM matura_sync_cursor WHERE stream IN ('changes', 'copy-floor')`)
	}

	// the process ends in the second copy
	ctx, cancel := context.WithCancel(bg)
	d.change(func() {
		d.slow = func(tenant string, r *http.Request) {
			if tenant == second.id && r.URL.Query().Get("page") != "" {
				cancel()
				<-r.Context().Done()
			}
		}
	})
	r, err := d.sync(nil).CatchUp(ctx, 0)
	if err == nil || !slices.Equal(r.Copied, []string{first.id}) || !slices.Equal(streams(), []string{"copy-floor"}) {
		t.Fatalf("interrupted: copied %v, places %v, %v", r.Copied, streams(), err)
	}
	d.workspace(first.id, "after its copy")

	// the second copy takes longer than a step may
	d.change(func() {
		d.slow = func(tenant string, r *http.Request) {
			if tenant == second.id {
				<-r.Context().Done()
			}
		}
	})
	s := d.sync(nil)
	s.Timeout = 2 * time.Second
	r = catchUp(t, s)
	if !slices.Equal(r.Copied, []string{third.id}) || r.Failed[second.id] == "" || len(r.Failed) != 1 {
		t.Fatalf("a slow copy: copied %v, failed %v", r.Copied, r.Failed)
	}
	if !slices.Equal(streams(), []string{"changes"}) || !slices.Contains(d.names(first), "after its copy") {
		t.Fatalf("places %v, the first tenant's workspaces %v", streams(), d.names(first))
	}
	d.change(func() { d.slow = nil })
	r = catchUp(t, s)
	clean(t, r)
	if !slices.Equal(r.Copied, []string{second.id}) {
		t.Fatalf("copied %v, want the second alone", r.Copied)
	}
}

// TestTenantSyncWebhooksBesideACatchUp: a catch-up that takes long does not hold up webhooks.
func TestTenantSyncWebhooksBesideACatchUp(t *testing.T) {
	d, by, _ := newDirectory(t)
	s := d.sync(nil)
	s.Concurrency = 1
	clean(t, catchUp(t, s))
	fresh, up := d.add("database"), by["database"][0]
	d.migrate(fresh)
	arrived, gate := make(chan struct{}), make(chan struct{})
	arrive := sync.OnceFunc(func() { close(arrived) })
	d.change(func() {
		d.slow = func(tenant string, _ *http.Request) {
			if tenant == fresh.id {
				arrive()
				<-gate
			}
		}
	})
	done := make(chan *maturapg.SyncReport)
	go func() {
		r, _ := s.CatchUp(bg, 0)
		done <- r
	}()
	<-arrived
	r, err := s.Apply(bg, d.workspace(up.id, "meanwhile"))
	names := d.names(up)
	close(gate)
	clean(t, <-done)
	must(t, err)
	clean(t, r)
	if !slices.Contains(names, "meanwhile") {
		t.Fatalf("the webhook waited: %v", names)
	}
}

// TestTenantSyncDeletedSharedTenant: a tenant deleted from shared storage is marked deleted there, by webhook and by the
// feed, and its hook runs once.
func TestTenantSyncDeletedSharedTenant(t *testing.T) {
	d, by, _ := newDirectory(t)
	ran := map[string]int{}
	contract := maturapg.NewContract()
	contract.On("matura.tenant.deleted", func(_ context.Context, _ maturapg.Executor, e *matura.Event) error {
		ran[e.TenantID]++
		return nil
	})
	s := d.sync(contract)
	clean(t, catchUp(t, s))
	last := d.add("shared")
	d.migrate(last)
	clean(t, catchUp(t, s))
	for i, gone := range by["shared"] {
		d.set(gone, func(t *fakeTenant) { t.state = "deleted" })
		var e *matura.Event
		d.change(func() {
			row := d.record(gone.id)
			row["status"], row["version"] = "deleted", d.next()
			e = d.emit("tenant.deleted", "tenant", row, gone.id)
		})
		if i == 0 { // the other comes by the feed alone
			r, err := s.Apply(bg, e)
			must(t, err)
			clean(t, r)
		}
		r := catchUp(t, s)
		clean(t, r)
		if len(r.Copied) != 0 || ran[gone.id] != 1 {
			t.Fatalf("copied %v, the hook ran %d times", r.Copied, ran[gone.id])
		}
		if got := d.column(last, `SELECT status FROM matura_tenant WHERE id = $1`, gone.id); !slices.Equal(got,
			[]string{"deleted"}) {
			t.Fatalf("its row says %v", got)
		}
	}
	if got := d.column(last, `SELECT status FROM matura_tenant WHERE id = $1`, last.id); !slices.Equal(got, []string{"active"}) {
		t.Fatalf("the tenant that stays: %v", got)
	}
	// the last one of a storage leaves nobody to ask for credentials: that is no fault
	d.set(last, func(t *fakeTenant) { t.state = "deleted" })
	d.change(func() {
		row := d.record(last.id)
		row["status"], row["version"] = "deleted", d.next()
		d.emit("tenant.deleted", "tenant", row, last.id)
	})
	clean(t, catchUp(t, d.sync(contract)))
}
