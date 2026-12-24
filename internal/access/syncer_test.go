// SPDX-License-Identifier: Apache-2.0

package access_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/access"
	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/fga/fgatest"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

var (
	ctx      = context.Background()
	operator = store.Scope{Operator: true}
)

// gate stands before the fake OpenFGA and fails the writes that name a marked subject.
type gate struct {
	mu       sync.Mutex
	subject  string // "": none
	status   int
	code     string
	attempts int
}

func (g *gate) set(subject string, status int, code string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.subject, g.status, g.code, g.attempts = subject, status, code, 0
}

func (g *gate) tried() int { g.mu.Lock(); defer g.mu.Unlock(); return g.attempts }

type env struct {
	t      *testing.T
	st     *store.Store
	su     *pgx.Conn
	gate   *gate
	svc    *access.Service
	syncer *access.Syncer
	rows   *rowCounts // of the store's statements
}

// newEnv is a control plane whose permissions are mirrored into the OpenFGA of MATURA_TEST_OPENFGA_URL, or without it
// into a fake one.
func newEnv(t *testing.T) *env {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	rows := &rowCounts{}
	cfg.ConnConfig.Tracer = rows
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	su, err := pgx.Connect(ctx, urls.Super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { su.Close(ctx) })
	e := &env{t: t, st: store.New(pool), su: su, gate: &gate{}, rows: rows}
	openfga := os.Getenv("MATURA_TEST_OPENFGA_URL")
	if openfga == "" {
		openfga = fgatest.New(t).URL
	}
	target, err := url.Parse(openfga)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		g := e.gate
		g.mu.Lock()
		if g.subject != "" && strings.HasSuffix(r.URL.Path, "/write") && bytes.Contains(body, []byte(g.subject)) {
			g.attempts++
			status, code := g.status, g.code
			g.mu.Unlock()
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"code":"`+code+`","message":"refused by the test"}`)
			return
		}
		g.mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	e.svc = &access.Service{Client: &fga.Client{URL: front.URL}, Store: e.st, StoreName: "matura-" + ids.New().String()}
	e.syncer = &access.Syncer{Service: e.svc, SkipAfter: 3}
	return e
}

func (e *env) user() uuid.UUID {
	e.t.Helper()
	id := ids.New()
	u, err := e.st.UpsertUser(ctx, store.UserProfile{ID: id, Email: id.String() + "@example.test", EmailVerified: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return u.ID
}

func (e *env) tenant(slug string, owner uuid.UUID) uuid.UUID {
	e.t.Helper()
	tn, err := e.st.CreateTenant(ctx, operator, store.NewTenant{Slug: slug, Name: slug}, owner)
	if err != nil {
		e.t.Fatal(err)
	}
	return tn.ID
}

func (e *env) add(tid, user uuid.UUID, role string) {
	e.t.Helper()
	if _, err := e.st.AddMember(ctx, operator, tid, user, role); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) round() {
	e.t.Helper()
	if err := e.syncer.Round(ctx); err != nil {
		e.t.Fatalf("sync round: %v", err)
	}
}

func (e *env) state() store.FGAState {
	e.t.Helper()
	st, err := e.st.FGAState(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) has(user, relation, object string, want bool) {
	e.t.Helper()
	all := e.tuples()
	if all[fga.TupleKey{User: user, Relation: relation, Object: object}] != want {
		e.t.Errorf("tuple %s#%s@%s present: %v, want %v\n%v", object, relation, user, !want, want, all)
	}
}

func (e *env) tuples() map[fga.TupleKey]bool {
	e.t.Helper()
	storeID, _, err := e.svc.Ready(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	all := map[fga.TupleKey]bool{}
	for token := ""; ; {
		page, next, err := e.svc.Client.Read(ctx, storeID, nil, token)
		if err != nil {
			e.t.Fatal(err)
		}
		for _, k := range page {
			all[k] = true
		}
		if token = next; token == "" {
			return all
		}
	}
}

// TestFullSyncRemovesWhatHasEnded: a sync that starts over deletes the tuples of facts that ended while no cursor was
// kept, and leaves what apps wrote alone.
func TestFullSyncRemovesWhatHasEnded(t *testing.T) {
	e := newEnv(t)
	owner, ana, bo := e.user(), e.user(), e.user()
	tid := e.tenant("acme", owner)
	e.add(tid, ana, "admin")
	e.add(tid, bo, "member")
	e.round()
	member := func(u uuid.UUID, role string, want bool) {
		t.Helper()
		e.has(fga.UserSubject(tid, u), role, fga.TenantObject(tid), want)
	}
	member(ana, "admin", true)
	member(bo, "member", true)

	// what else may be stored: facts of Matura's types whose records are gone, and tuples of an app's own types, one
	// with a relation name Matura uses too
	storeID, base, err := e.svc.Ready(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone := ids.New()
	stale := []fga.TupleKey{
		{User: fga.UserSubject(tid, gone), Relation: "member", Object: fga.GroupObject(tid, gone)},
		{User: fga.UserSubject(tid, bo), Relation: "assignee", Object: fga.RoleObject(tid, "docs", "editor", nil)},
		{User: fga.TenantObject(tid), Relation: "tenant", Object: fga.WorkspaceObject(tid, gone)},
	}
	for range 250 { // more than one page of a read and more than one write
		stale = append(stale, fga.TupleKey{User: fga.UserSubject(tid, ids.New()), Relation: "member",
			Object: fga.GroupObject(tid, gone)})
	}
	for rest := stale; len(rest) > 0; {
		n := min(len(rest), fga.MaxWrite)
		if err := e.svc.Client.Write(ctx, storeID, base, rest[:n], nil); err != nil {
			t.Fatal(err)
		}
		rest = rest[n:]
	}
	notes, err := fga.ParseModel([]byte(`"model\n  schema 1.1\n\ntype user\n\ntype document\n  relations\n    define member: [user]\n"`))
	if err != nil {
		t.Fatal(err)
	}
	model, err := e.svc.Client.WriteModel(ctx, storeID, fga.ForApp("notes", notes))
	if err != nil {
		t.Fatal(err)
	}
	apps := fga.TupleKey{User: fga.UserSubject(tid, ana), Relation: "member", Object: "notes.document:" + tid.String() + "/d1"}
	if err := e.svc.Client.Write(ctx, storeID, model, []fga.TupleKey{apps}, nil); err != nil {
		t.Fatal(err)
	}

	// no cursor is kept, and meanwhile ana is lowered and bo removed
	if err := e.st.SetFGACursor(ctx, nil); err != nil {
		t.Fatal(err)
	}
	role := "member"
	if _, err := e.st.UpdateMember(ctx, operator, tid, ana, store.MemberPatch{TenantRole: &role}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.RemoveMember(ctx, operator, tid, bo); err != nil {
		t.Fatal(err)
	}
	e.round()
	member(ana, "admin", false)
	member(ana, "member", true)
	member(bo, "member", false)
	member(owner, "owner", true)
	left := e.tuples()
	for _, k := range stale {
		if left[k] {
			t.Errorf("a stale tuple is left: %+v", k)
			break
		}
	}
	e.has(apps.User, apps.Relation, apps.Object, true)
	if e.state().Cursor == nil {
		t.Error("no cursor after the full sync")
	}
}

// TestRefusedChangeIsSkipped: a change OpenFGA refuses for good is skipped after a few attempts, counted and audited,
// and the changes after it are applied; one that fails because OpenFGA is unwell is tried until it succeeds.
func TestRefusedChangeIsSkipped(t *testing.T) {
	e := newEnv(t)
	owner := e.user()
	tid := e.tenant("acme", owner)
	e.round() // the full sync
	e.round()
	bad, next := e.user(), e.user()

	// a 503, and a refusal that only says the model is gone, never skip
	for _, f := range []struct {
		status int
		code   string
	}{{503, "unavailable"}, {400, "authorization_model_not_found"}} {
		u := e.user()
		e.gate.set(u.String(), f.status, f.code)
		e.add(tid, u, "member")
		before := e.state()
		for range 8 {
			if err := e.syncer.Round(ctx); err == nil {
				t.Fatalf("%s: the round succeeded", f.code)
			}
		}
		if now := e.state(); now.Skipped != 0 || e.gate.tried() != 8 || now.Cursor == nil || before.Cursor == nil {
			t.Fatalf("%s: skipped %d after %d attempts", f.code, now.Skipped, e.gate.tried())
		}
		e.gate.set("", 0, "")
		e.round()
		e.has(fga.UserSubject(tid, u), "member", fga.TenantObject(tid), true)
	}

	e.gate.set(bad.String(), 400, "validation_error")
	e.add(tid, bad, "member")
	e.add(tid, next, "admin")
	for i := range 2 {
		if err := e.syncer.Round(ctx); err == nil {
			t.Fatalf("attempt %d: the round succeeded", i+1)
		}
		e.has(fga.UserSubject(tid, next), "admin", fga.TenantObject(tid), false)
	}
	e.round() // the third attempt skips it and goes on
	e.has(fga.UserSubject(tid, next), "admin", fga.TenantObject(tid), true)
	e.has(fga.UserSubject(tid, bad), "member", fga.TenantObject(tid), false)
	if st := e.state(); st.Skipped != 1 || e.gate.tried() != 3 {
		t.Fatalf("skipped %d after %d attempts", st.Skipped, e.gate.tried())
	}
	e.round()
	if st := e.state(); st.Skipped != 1 {
		t.Fatalf("counted again: %d", st.Skipped)
	}
	var audited int
	if err := e.su.QueryRow(ctx, `SELECT count(*) FROM audit_event WHERE tenant_id IS NULL
		AND action = 'fga.change_skipped'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("audited %d times (%v)", audited, err)
	}
}

// TestUnreadableChangeIsSkipped: a change whose payload cannot be read is treated like a refused one.
func TestUnreadableChangeIsSkipped(t *testing.T) {
	e := newEnv(t)
	owner := e.user()
	tid := e.tenant("acme", owner)
	e.round()
	e.round()
	bad, next := e.user(), e.user()
	e.add(tid, bad, "member")
	e.add(tid, next, "member")
	tag, err := e.su.Exec(ctx, `UPDATE outbox SET payload = '{"tenant_id":"not an id"}'
		WHERE type LIKE 'matura.membership.%' AND payload ->> 'user_id' = $1`, bad.String())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("spoiling the change: %d %v", tag.RowsAffected(), err)
	}
	for range 2 {
		if err := e.syncer.Round(ctx); err == nil {
			t.Fatal("the round succeeded")
		}
	}
	e.round()
	e.has(fga.UserSubject(tid, next), "member", fga.TenantObject(tid), true)
	if st := e.state(); st.Skipped != 1 {
		t.Fatalf("skipped %d", st.Skipped)
	}
}
