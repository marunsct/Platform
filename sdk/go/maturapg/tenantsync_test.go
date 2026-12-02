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
	ports        map[string]int    // tenant -> the port its credentials name instead
	credentialOf map[string]string // tenant -> answer its credentials call with this tenant's
	snapshotOf   map[string]string // tenant -> its snapshot holds this tenant's memberships
	noPlacement  string            // the placement call fails for this tenant
}

func newDirectory(t *testing.T) (*directory, map[string][2]*fakeTenant, []*fakeTenant) {
	f := newFakeMatura(t)
	d := &directory{fakeMatura: f, users: map[string]object{}, workspaces: map[string][]object{},
		memberships: map[string][]object{}, ports: map[string]int{}, credentialOf: map[string]string{},
		snapshotOf: map[string]string{}}
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	d.client = matura.NewClient(srv.URL, f.app, "secret")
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
	switch parts[4] {
	case "snapshot":
		defer d.dmu.Unlock()
		tid := r.URL.Query().Get("tenant")
		head := len(d.feed)
		if tid == "" {
			d.mu.Lock()
			defer d.mu.Unlock()
			reply(200, object{"cursor": head, "tenants": d.order})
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
		reply(200, object{"cursor": head, "tenant": d.record(tid), "workspaces": d.workspaces[tid],
			"memberships": members, "users": users})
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
