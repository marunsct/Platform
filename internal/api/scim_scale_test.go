// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// databaseWork counts the statements a server runs and the rows they return or change.
type databaseWork struct{ statements, rows atomic.Int64 }

func (d *databaseWork) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	d.statements.Add(1)
	return ctx
}

func (d *databaseWork) TraceQueryEnd(_ context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	d.rows.Add(q.CommandTag.RowsAffected())
}

// directory is an organisation whose directory holds many people, u1 to u<n>: person(i) is the id of one.
type directory struct {
	scim  scimClient
	owner client
	tid   string
	work  *databaseWork
	su    *pgxpool.Pool
	store *store.Store
}

func newDirectory(t *testing.T, people int) directory {
	t.Helper()
	urls := testdb.NewURLs(t, true)
	cfg, err := pgxpool.ParseConfig(urls.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	d := directory{work: &databaseWork{}}
	cfg.ConnConfig.Tracer = d.work
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if d.su, err = pgxpool.New(context.Background(), urls.Super); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.su.Close)
	keys, err := secrets.NewLocal("BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=")
	if err != nil {
		t.Fatal(err)
	}
	d.store = store.New(pool)
	srv := httptest.NewServer(api.New(d.store, api.DevAuthenticator{}, secrets.NewRing(keys), nil).Handler())
	t.Cleanup(srv.Close)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	d.owner = client{t: t, srv: srv, user: ids.New()}
	d.tid = d.owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	d.owner.must(http.StatusOK, "PUT", "/v1/tenants/"+d.tid+"/apps/devflow", nil)
	tok := d.owner.must(http.StatusCreated, "POST", "/v1/tenants/"+d.tid+"/scim/tokens", map[string]any{"name": "idp"})
	d.scim = scimClient{t: t, base: tok["scim_base_url"].(string), token: tok["token"].(string)}
	for _, q := range []string{
		`INSERT INTO app_user (id, email, email_verified, status, version)
			SELECT md5('u' || n)::uuid, 'u' || n || '@acme.test', true, 'active', 1 FROM generate_series(1, $2) n
			WHERE $1::uuid IS NOT NULL`,
		`INSERT INTO membership (tenant_id, user_id, tenant_role, status, version)
			SELECT $1, md5('u' || n)::uuid, 'member', 'active', 1 FROM generate_series(1, $2) n`,
		`INSERT INTO scim_user (tenant_id, user_id, user_name, email, version)
			SELECT $1, md5('u' || n)::uuid, 'u' || n || '@acme.test', 'u' || n || '@acme.test', 1
			FROM generate_series(1, $2) n`,
	} {
		if _, err := d.su.Exec(context.Background(), q, d.tid, people); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func (d directory) person(t *testing.T, n int) string {
	t.Helper()
	var id string
	if err := d.su.QueryRow(context.Background(), `SELECT md5('u' || $1::int)::uuid::text`, n).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// group makes a group and puts u1 to u<members> into it.
func (d directory) group(t *testing.T, name string, members int) string {
	t.Helper()
	gid := d.scim.must(http.StatusCreated, "POST", "/Groups", scimGroupBody(name, ""))["id"].(string)
	if _, err := d.su.Exec(context.Background(), `INSERT INTO scim_group_member (tenant_id, group_id, user_id)
		SELECT $1, $2, md5('u' || n)::uuid FROM generate_series(1, $3) n`, d.tid, gid, members); err != nil {
		t.Fatal(err)
	}
	if _, err := d.su.Exec(context.Background(), `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	return gid
}

func (d directory) members(t *testing.T, gid string) (n int) {
	t.Helper()
	if err := d.su.QueryRow(context.Background(), `SELECT count(*) FROM scim_group_member WHERE group_id = $1`, gid).
		Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSCIMGroupMemberPatchIsSmall: a PATCH that adds or removes members reads and writes those members, however many
// the group has, and gives and takes the roles the group is mapped to.
func TestSCIMGroupMemberPatchIsSmall(t *testing.T) {
	const size = 10000
	d := newDirectory(t, size+10)
	gid := d.group(t, "Everyone", size)
	// mapped once the members are there, without the 10,000 grants that would make
	if _, err := d.su.Exec(context.Background(), `INSERT INTO scim_group_mapping (id, tenant_id, group_name, app_id, role, version)
		SELECT gen_random_uuid(), $1, 'everyone', id, 'operator', 1 FROM app WHERE slug = 'devflow'`, d.tid); err != nil {
		t.Fatal(err)
	}
	one, two := d.person(t, size+1), d.person(t, size+2)
	value := func(ids ...string) []any {
		out := []any{}
		for _, id := range ids {
			out = append(out, map[string]any{"value": id})
		}
		return out
	}
	ops := func(list ...any) map[string]any {
		return map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": list}
	}
	for _, c := range []struct {
		name    string
		body    map[string]any
		members int
		roles   map[string][]string
	}{
		{"add one", scimPatch("add", "members", value(one)), size + 1, map[string][]string{one: {"devflow:operator"}}},
		{"add one again", scimPatch("Add", "members", value(one)), size + 1, map[string][]string{one: {"devflow:operator"}}},
		{"remove one by filter", scimPatch("remove", `members[value eq "`+one+`"]`, nil), size, map[string][]string{one: {}}},
		{"add two without a path", ops(map[string]any{"op": "add", "value": map[string]any{"members": value(one, two)}}),
			size + 2, map[string][]string{one: {"devflow:operator"}, two: {"devflow:operator"}}},
		{"remove one from a list, in capitals", scimPatch("Remove", "members", value(strings.ToUpper(two))), size + 1,
			map[string][]string{one: {"devflow:operator"}, two: {}}},
		{"remove one and add the other", ops(map[string]any{"op": "remove", "path": "members", "value": value(one)},
			map[string]any{"op": "add", "path": "members", "value": value(two)}), size + 1,
			map[string][]string{one: {}, two: {"devflow:operator"}}},
		{"add and remove the same one", ops(map[string]any{"op": "add", "path": "members", "value": value(one)},
			map[string]any{"op": "remove", "path": `members[value eq "` + one + `"]`}), size + 1,
			map[string][]string{one: {}, two: {"devflow:operator"}}},
	} {
		_, _, h := d.scim.call("GET", "/Groups/"+gid+"?excludedAttributes=members", nil)
		before := h.Get("ETag")
		was := d.members(t, gid)
		d.work.statements.Store(0)
		d.work.rows.Store(0)
		start := time.Now()
		code, out, h := d.scim.call("PATCH", "/Groups/"+gid, c.body)
		took := time.Since(start)
		if code != http.StatusNoContent {
			t.Fatalf("%s: %d %v", c.name, code, out)
		}
		st, rows := d.work.statements.Load(), d.work.rows.Load()
		t.Logf("%s: %v, %d statements, %d rows", c.name, took.Round(100*time.Microsecond), st, rows)
		if st > 80 || rows > 100 {
			t.Errorf("%s: %d statements and %d rows in a group of %d", c.name, st, rows, size)
		}
		if n := d.members(t, gid); n != c.members {
			t.Errorf("%s: %d members, want %d", c.name, n, c.members)
		}
		if changed := h.Get("ETag") != before; changed != (was != c.members || c.name == "remove one and add the other") {
			t.Errorf("%s: ETag %s then %s", c.name, before, h.Get("ETag"))
		}
		for uid, want := range c.roles {
			if got := grantedRoles(t, d.owner, d.tid, uid); strings.Join(got, " ") != strings.Join(want, " ") {
				t.Errorf("%s: %s has %v, want %v", c.name, uid, got, want)
			}
		}
	}

	// what the general way refuses is refused the same way
	stranger := ids.New().String()
	if code, out, _ := d.scim.call("PATCH", "/Groups/"+gid, scimPatch("add", "members", value(stranger))); code != 400 ||
		!strings.Contains(fmt.Sprint(out["detail"]), stranger) {
		t.Errorf("a stranger: %d %v", code, out)
	}
	if code, out, _ := d.scim.call("PATCH", "/Groups/"+gid, scimPatch("add", "members", value("nobody"))); code != 400 {
		t.Errorf("not an id: %d %v", code, out)
	}
	if code, _, _ := d.scim.call("PATCH", "/Groups/"+ids.New().String(), scimPatch("add", "members", value(one))); code != 404 {
		t.Errorf("no such group: %d", code)
	}
	if code, _, _ := d.scim.call("PATCH", "/Groups/"+gid, scimPatch("add", "members", value(one)), "If-Match", `W/"1"`); code != 412 {
		t.Errorf("stale If-Match: %d", code)
	}
	if n := d.members(t, gid); n != size+1 {
		t.Errorf("refused changes left %d members", n)
	}
	// asked for attributes, the answer is the group
	out := d.scim.must(http.StatusOK, "PATCH", "/Groups/"+gid+"?attributes=displayName", scimPatch("add", "members", value(one)))
	if out["displayName"] != "Everyone" || out["members"] != nil || d.members(t, gid) != size+2 {
		t.Errorf("with attributes: %v", out)
	}
}

// TestSCIMGroupMemberPatchesMeet: PATCHes of members of one group at the same time all count, however often the group
// changes meanwhile.
func TestSCIMGroupMemberPatchesMeet(t *testing.T) {
	const many = 12
	d := newDirectory(t, many)
	gid := d.group(t, "Engineering", 0)
	bodies := make([]map[string]any, many)
	for i := range bodies {
		bodies[i] = scimPatch("add", "members", []any{map[string]any{"value": d.person(t, i+1)}})
	}
	codes := make(chan int, many)
	var wg sync.WaitGroup
	for _, body := range bodies {
		wg.Go(func() {
			code, _, _ := d.scim.call("PATCH", "/Groups/"+gid, body)
			codes <- code
		})
	}
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusNoContent {
			t.Errorf("status %d", code)
		}
	}
	if n := d.members(t, gid); n != many {
		t.Errorf("%d members, want %d", n, many)
	}
}

// TestSCIMLargeGroupBody: a group with every one of 20,000 members in the request is taken; a body over the limit for
// groups is refused, and people keep the smaller limit.
func TestSCIMLargeGroupBody(t *testing.T) {
	const size = 20000
	d := newDirectory(t, size)
	rows, err := d.su.Query(context.Background(), `SELECT md5('u' || n)::uuid::text FROM generate_series(1, $1) n`, size)
	if err != nil {
		t.Fatal(err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	// as Okta writes a member
	list := make([]any, len(people))
	for i, id := range people {
		list[i] = map[string]any{"value": id, "display": fmt.Sprintf("u%d@acme.test", i+1)}
	}
	body := map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:Group"}, "displayName": "Everyone",
		"members": list}
	// most are members already, so that the test does not wait for 20,000 changes to be recorded one by one
	gid := d.group(t, "Everyone", size-10)
	d.scim.must(http.StatusOK, "PUT", "/Groups/"+gid+"?attributes=displayName", body)
	if n := d.members(t, gid); n != size {
		t.Errorf("%d members, want %d", n, size)
	}

	// a POST with a key has its body read before the handler does; 2 MB in a few members
	few := scimGroupBody("A few", "")
	for _, id := range people[:4] {
		few["members"] = append(few["members"].([]any), map[string]any{"value": id, "display": strings.Repeat("x", 1<<19)})
	}
	d.scim.must(http.StatusCreated, "POST", "/Groups", few, "Idempotency-Key", "a-few")

	big := map[string]any{"displayName": strings.Repeat("x", 9<<20)}
	for _, c := range []struct {
		method, path, limit string
		body                map[string]any
	}{
		{"POST", "/Groups", "8 MB", big},
		{"PUT", "/Groups/" + gid, "8 MB", big},
		{"PATCH", "/Groups/" + gid, "8 MB", scimPatch("replace", "displayName", big["displayName"])},
		{"POST", "/Users", "1 MB", map[string]any{"userName": strings.Repeat("x", 2<<20)}},
	} {
		if code, out, _ := d.scim.call(c.method, c.path, c.body); code != http.StatusRequestEntityTooLarge ||
			!strings.Contains(fmt.Sprint(out["detail"]), c.limit) {
			t.Errorf("%s %s: %d %v", c.method, c.path, code, out)
		}
	}
}

// TestSCIMRemoveOneNamedMember: a directory may name the member to remove as one object, not a list. That one leaves;
// only a removal that names nobody empties the group (RFC 7644 §3.5.2.2).
func TestSCIMRemoveOneNamedMember(t *testing.T) {
	d := newDirectory(t, 6)
	gid := d.group(t, "Everyone", 5)
	who := func(n int) map[string]any { return map[string]any{"value": d.person(t, n)} }
	rename := func(op map[string]any) map[string]any { // with a rename, the whole group is read and written
		return map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": []any{op,
			map[string]any{"op": "replace", "path": "externalId", "value": "x-1"}}}
	}
	for _, c := range []struct {
		name          string
		body          map[string]any
		code, members int
	}{
		{"one object", scimPatch("remove", "members", who(1)), 204, 4},
		{"one object beside another change", rename(map[string]any{"op": "remove", "path": "members", "value": who(2)}), 204, 3},
		{"an empty list", scimPatch("remove", "members", []any{}), 204, 3},
		{"neither an object nor a list", scimPatch("remove", "members", true), 400, 3},
		{"nobody named", scimPatch("remove", "members", nil), 204, 0},
		{"one object added", scimPatch("add", "members", who(1)), 204, 1},
	} {
		if code, out, _ := d.scim.call("PATCH", "/Groups/"+gid, c.body); code != c.code {
			t.Errorf("%s: %d %v", c.name, code, out)
		}
		if n := d.members(t, gid); n != c.members {
			t.Fatalf("%s: %d members, want %d", c.name, n, c.members)
		}
	}
}
