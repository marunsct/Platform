// SPDX-License-Identifier: Apache-2.0

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/access"
	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/store"
)

// front stands before e's OpenFGA: it counts the reads that begin at the start of the store, gives them in small pages,
// and holds back the writes of models that name a marked type.
type front struct {
	mu     sync.Mutex
	passes int
	held   string        // the type; "": none
	free   chan struct{} // closed to let them go
	waits  chan struct{} // gets one for each held
}

func newFront(t *testing.T, e *env) *front {
	t.Helper()
	f := &front{free: make(chan struct{}), waits: make(chan struct{}, 10)}
	target, err := url.Parse(e.svc.Client.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		f.mu.Lock()
		if strings.HasSuffix(r.URL.Path, "/read") && !bytes.Contains(body, []byte("continuation_token")) {
			f.passes++
		}
		hold := f.held != "" && strings.HasSuffix(r.URL.Path, "/authorization-models") && bytes.Contains(body, []byte(f.held))
		f.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/read") {
			f.page(w, r, body, proxy)
			return
		}
		if hold {
			f.waits <- struct{}{}
			<-f.free
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	e.svc.Client = &fga.Client{URL: srv.URL}
	return f
}

// page answers a read with 7 tuples, from an offset, as OpenFGA's memory datastore does: deleting tuples between two
// pages moves the later ones.
func (f *front) page(w http.ResponseWriter, r *http.Request, body []byte, all http.Handler) {
	var ask struct {
		From string `json:"continuation_token"`
	}
	_ = json.Unmarshal(body, &ask)
	from, _ := strconv.Atoi(ask.From)
	type tuples []struct {
		Key fga.TupleKey `json:"key"`
	}
	var got struct {
		Tuples tuples `json:"tuples"`
		Next   string `json:"continuation_token"`
	}
	var every tuples
	for next := "{}"; next != ""; { // a real server answers in pages of its own
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(next)), int64(len(next))
		rec := httptest.NewRecorder()
		all.ServeHTTP(rec, r)
		got.Tuples, got.Next = nil, ""
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		every, next = append(every, got.Tuples...), ""
		if got.Next != "" {
			b, _ := json.Marshal(map[string]string{"continuation_token": got.Next})
			next = string(b)
		}
	}
	got.Tuples, got.Next = every, ""
	slices.SortFunc(got.Tuples, func(a, b struct {
		Key fga.TupleKey `json:"key"`
	}) int {
		return strings.Compare(a.Key.Object+a.Key.Relation+a.Key.User, b.Key.Object+b.Key.Relation+b.Key.User)
	})
	end := min(from+7, len(got.Tuples))
	if end < len(got.Tuples) {
		got.Next = strconv.Itoa(end)
	}
	got.Tuples = got.Tuples[min(from, end):end]
	_ = json.NewEncoder(w).Encode(got)
}

func (f *front) begun() int { f.mu.Lock(); defer f.mu.Unlock(); return f.passes }

// rowCounts notes the most rows one statement returned, but for those that are given the keys to look up.
type rowCounts struct {
	mu   sync.Mutex
	most int64
	sql  string
}

type statementKey struct{}

func (c *rowCounts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementKey{}, q.SQL)
}

func (c *rowCounts) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sql, _ := ctx.Value(statementKey{}).(string)
	if strings.Contains(sql, "unnest(") {
		return
	}
	if n := q.CommandTag.RowsAffected(); q.CommandTag.Select() && n > c.most {
		c.most, c.sql = n, sql
	}
}

// app is an app whose model has one type, and an editor role.
func (e *env) app(slug, typ string) store.App {
	e.t.Helper()
	model, _ := json.Marshal("model\n  schema 1.1\n\ntype user\n\ntype " + typ + "\n  relations\n    define reader: [user]\n")
	a, _, err := e.st.ApplyApp(ctx, operator, store.Manifest{Slug: slug, Name: slug,
		Auth:        store.ManifestAuth{RedirectURIs: []string{"http://localhost:8000/callback"}, PublicClient: true},
		Roles:       []store.RoleDef{{Name: "editor", Permissions: []string{"page.read"}}},
		DefaultRole: "editor", OwnerRole: "editor",
		Tenancy:       store.Tenancy{Modes: []string{"shared"}, Managers: []string{"app"}},
		Authorization: &store.Authorization{Model: model}})
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.su.Exec(ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// facts is what Matura's records say, as tuples, read all at once.
func (e *env) facts() map[fga.TupleKey]bool {
	e.t.Helper()
	out := map[fga.TupleKey]bool{}
	const live = `(SELECT id FROM tenant WHERE status NOT IN ('deleting', 'deleted'))`
	each := func(sql string, dest []any, add func()) {
		e.t.Helper()
		rows, err := e.su.Query(ctx, sql)
		if err != nil {
			e.t.Fatal(err)
		}
		if _, err := pgx.ForEachRow(rows, dest, func() error { add(); return nil }); err != nil {
			e.t.Fatal(err)
		}
	}
	var tid, a, b uuid.UUID
	var in *uuid.UUID
	var role, app, kind string
	each(`SELECT tenant_id, user_id, tenant_role FROM membership WHERE status = 'active' AND tenant_id IN `+live,
		[]any{&tid, &a, &role}, func() {
			out[fga.TupleKey{User: fga.UserSubject(tid, a), Relation: role, Object: fga.TenantObject(tid)}] = true
		})
	each(`SELECT tenant_id, id FROM workspace WHERE status <> 'deleted' AND tenant_id IN `+live, []any{&tid, &a}, func() {
		out[fga.TupleKey{User: fga.TenantObject(tid), Relation: "tenant", Object: fga.WorkspaceObject(tid, a)}] = true
	})
	each(`SELECT tenant_id, group_id, user_id FROM scim_group_member WHERE tenant_id IN `+live, []any{&tid, &a, &b}, func() {
		out[fga.TupleKey{User: fga.UserSubject(tid, b), Relation: "member", Object: fga.GroupObject(tid, a)}] = true
	})
	each(`SELECT g.tenant_id, a.slug, g.role, g.workspace_id, g.subject_type, g.subject_id FROM role_grant g
		JOIN app a ON a.id = g.app_id WHERE g.status = 'active' AND g.tenant_id IN `+live,
		[]any{&tid, &app, &role, &in, &kind, &a}, func() {
			who := fga.UserSubject(tid, a)
			if kind == "group" {
				who = fga.GroupMembers(tid, a)
			}
			out[fga.TupleKey{User: who, Relation: "assignee", Object: fga.RoleObject(tid, app, role, in)}] = true
		})
	return out
}

func (e *env) same(when string) {
	e.t.Helper()
	want, got := e.facts(), e.tuples()
	missing, extra := 0, 0
	for k := range want {
		if !got[k] {
			missing++
		}
	}
	for k := range got {
		if !want[k] {
			extra++
		}
	}
	if missing+extra > 0 || len(want) < 100 {
		e.t.Errorf("%s: of %d facts %d are missing, and %d tuples are no fact", when, len(want), missing, extra)
	}
}

// TestFullSyncReadsPages: a full sync mirrors every fact of many organisations, small and large, without one statement
// that returns more than a page, and one after it removes exactly what has ended.
func TestFullSyncReadsPages(t *testing.T) {
	e := newEnv(t)
	newFront(t, e)
	e.syncer.Batch = 10
	appID := e.app("notes", "page").ID.String()
	e.exec(`SET session_replication_role = replica`) // no foreign keys, and no events: only a full sync finds these
	e.exec(`INSERT INTO app_user (id, email, email_verified, status, version)
		SELECT md5('u' || n)::uuid, n || '@acme.test', true, 'active', 1 FROM generate_series(1, 300) n`)
	e.exec(`INSERT INTO tenant (id, slug, name, kind, status, version) SELECT md5('t' || n)::uuid, 't' || n, 'T', 'company',
		CASE n WHEN 7 THEN 'deleting' WHEN 8 THEN 'deleted' ELSE 'active' END, 1 FROM generate_series(1, 50) n`)
	e.exec(`INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
		SELECT md5('t' || CASE WHEN n <= 60 THEN 1 ELSE n % 50 + 1 END)::uuid, md5('u' || n)::uuid,
		CASE WHEN n % 5 = 0 THEN 'admin' ELSE 'member' END, CASE WHEN n % 7 = 0 THEN 'removed' ELSE 'active' END, 1
		FROM generate_series(1, 300) n`)
	e.exec(`INSERT INTO workspace (id, tenant_id, name, status, version) SELECT md5('w' || n)::uuid, md5('t' || n % 50 + 1)::uuid,
		'w', CASE WHEN n % 9 = 0 THEN 'deleted' WHEN n % 9 = 1 THEN 'archived' ELSE 'active' END, 1 FROM generate_series(1, 120) n`)
	e.exec(`INSERT INTO role_grant (id, tenant_id, app_id, workspace_id, subject_type, subject_id, role, status, version)
		SELECT md5('g' || n)::uuid, md5('t' || n % 50 + 1)::uuid, $1, CASE WHEN n % 3 = 0 THEN md5('w' || n)::uuid END,
		CASE WHEN n % 4 = 0 THEN 'group' ELSE 'user' END, md5('u' || n / 3)::uuid, 'editor',
		CASE WHEN n % 11 = 0 THEN 'revoked' ELSE 'active' END, 1 FROM generate_series(1, 300) n`, appID)
	e.exec(`INSERT INTO scim_group_member (tenant_id, group_id, user_id) SELECT md5('t' || n % 50 + 1)::uuid,
		md5('s' || n % 5)::uuid, md5('u' || n)::uuid FROM generate_series(1, 120) n`)
	e.round()
	e.same("the first sync")
	if e.rows.most > 10 {
		t.Errorf("a statement returned %d rows for pages of 10:\n%s", e.rows.most, e.rows.sql)
	}

	resync := func(when string) {
		t.Helper()
		if err := e.st.SetFGACursor(ctx, nil); err != nil {
			t.Fatal(err)
		}
		e.round()
		e.same(when)
	}
	resync("a sync that finds everything there")
	e.exec(`UPDATE membership SET status = 'removed' WHERE user_id = md5('u1')::uuid`)
	e.exec(`UPDATE membership SET tenant_role = 'admin' WHERE user_id = md5('u2')::uuid`)
	e.exec(`UPDATE workspace SET status = 'deleted' WHERE id = md5('w2')::uuid`)
	e.exec(`UPDATE role_grant SET status = 'revoked' WHERE id IN (md5('g1')::uuid, md5('g3')::uuid, md5('g4')::uuid, md5('g12')::uuid)`)
	e.exec(`DELETE FROM scim_group_member WHERE user_id = md5('u3')::uuid`)
	e.exec(`UPDATE tenant SET status = 'deleted' WHERE id = md5('t9')::uuid`)
	resync("a sync after facts ended without a change")
	// more to delete than a pass holds
	defer access.SetScan(20, 5)()
	e.exec(`UPDATE membership SET status = 'removed' WHERE user_id IN (SELECT md5('u' || n)::uuid FROM generate_series(1, 150) n)`)
	resync("a sync that deletes on the way")
}

// TestDeletedOrganisationsShareOnePass: deleting organisations takes what Matura mirrors of them out of OpenFGA without
// reading the whole store, and what their apps wrote with one pass for all of them, at most once an hour.
func TestDeletedOrganisationsShareOnePass(t *testing.T) {
	e := newEnv(t)
	f := newFront(t, e)
	e.syncer.Batch = 3
	owner := e.user()
	notes := e.app("notes", "page")
	var tenants []uuid.UUID
	for _, slug := range []string{"one", "two", "three", "four", "five", "six", "stays"} {
		tenants = append(tenants, e.tenant(slug, owner))
	}
	settle := func() {
		t.Helper()
		for last := int64(-1); ; {
			e.round()
			now := *e.state().Cursor
			if now == last {
				return
			}
			last = now
		}
	}
	settle()
	storeID, model, _, err := e.svc.AppModel(ctx, notes)
	if err != nil {
		t.Fatal(err)
	}
	written := func(tid uuid.UUID) fga.TupleKey {
		return fga.TupleKey{User: fga.UserSubject(tid, owner), Relation: "reader", Object: "notes.page:" + tid.String() + "/p"}
	}
	for _, tid := range tenants {
		if err := e.svc.Client.Write(ctx, storeID, model, []fga.TupleKey{written(tid)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(tids ...uuid.UUID) {
		t.Helper()
		for _, tid := range tids {
			e.exec(`UPDATE tenant SET status = 'pending_deletion', purge_after = now() WHERE id = $1`, tid)
		}
		if n, err := e.st.PurgeDueTenants(ctx); err != nil || n != len(tids) {
			t.Fatalf("purged %d of %d: %v", n, len(tids), err)
		}
	}
	holds := func(tid uuid.UUID) (own, apps bool) {
		all := e.tuples()
		for k := range all {
			own = own || fga.InTenant(k.Object, tid) && k != written(tid)
		}
		return own, all[written(tid)]
	}

	before := f.begun()
	remove(tenants[:5]...)
	settle()
	if n := f.begun() - before; n != 1 {
		t.Errorf("deleting five organisations read the store %d times", n)
	}
	for i, tid := range tenants {
		if own, apps := holds(tid); own != (i >= 5) || apps != (i >= 5) {
			t.Errorf("organisation %d: its facts %v, what its app wrote %v", i+1, own, apps)
		}
	}

	// one more within the hour: its facts go now, the rest when the hour is over
	six := tenants[5]
	remove(six)
	before = f.begun()
	settle()
	if n := f.begun() - before; n != 0 {
		t.Errorf("the store was read %d times within the hour", n)
	}
	if own, apps := holds(six); own || !apps {
		t.Errorf("before the pass: its facts %v, what its app wrote %v", own, apps)
	}
	e.exec(`UPDATE fga_state SET sweep_due = now()`)
	before = f.begun()
	settle()
	if n := f.begun() - before; n != 1 {
		t.Errorf("the pass that was due read the store %d times", n)
	}
	if own, apps := holds(six); own || apps {
		t.Errorf("after the pass: its facts %v, what its app wrote %v", own, apps)
	}
	if own, apps := holds(tenants[6]); !own || !apps {
		t.Errorf("the organisation that stays: its facts %v, what its app wrote %v", own, apps)
	}
}

// TestASlowModelHoldsUpOneApp: while OpenFGA takes its time over one app's model, the checks of other apps go on, and
// those of the app wait for the one write and no longer than they may.
func TestASlowModelHoldsUpOneApp(t *testing.T) {
	e := newEnv(t)
	f := newFront(t, e)
	slow, other := e.app("slow", "tortoise"), e.app("other", "hare")
	if _, _, err := e.svc.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.held = "tortoise"
	f.mu.Unlock()
	model := func(ctx context.Context, a store.App) chan error {
		done := make(chan error, 1)
		go func() {
			_, id, types, err := e.svc.AppModel(ctx, a)
			if err == nil && (id == "" || len(types) == 0) {
				err = errors.New("no model")
			}
			done <- err
		}()
		return done
	}
	first := model(ctx, slow)
	<-f.waits
	free := sync.OnceFunc(func() { close(f.free) })
	defer free()
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	for name, c := range map[string]struct {
		done chan error
		want error
	}{"another app": {model(ctx, other), nil}, "a caller with little time": {model(short, slow), context.DeadlineExceeded}} {
		select {
		case err := <-c.done:
			if !errors.Is(err, c.want) {
				t.Errorf("%s: %v, want %v", name, err, c.want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s waits for the slow model", name)
		}
	}
	second := model(ctx, slow)
	free()
	for _, done := range []chan error{first, second} {
		if err := <-done; err != nil {
			t.Errorf("the slow app: %v", err)
		}
	}
	if len(f.waits) != 0 {
		t.Errorf("the slow model was written %d more times", len(f.waits))
	}
}
