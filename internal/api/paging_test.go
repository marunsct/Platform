// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// pages reads a list to its end, a page of limit at a time, calling between after each page but the last, and
// returns every item and how many pages it took.
func pages(c client, path string, limit int, between func(page int)) ([]map[string]any, int) {
	c.t.Helper()
	var all []map[string]any
	cursor := ""
	for n := 1; ; n++ {
		q := url.Values{"limit": {fmt.Sprint(limit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		out := c.must(http.StatusOK, "GET", path+sep+q.Encode(), nil)
		for _, it := range out["items"].([]any) {
			all = append(all, it.(map[string]any))
		}
		next, _ := out["next_cursor"].(string)
		if next == "" {
			return all, n
		}
		if n > 1000 {
			c.t.Fatal("the list does not end")
		}
		if between != nil {
			between(n)
		}
		cursor = next
	}
}

// TestMembersPaged: 250 members come in three pages of 100, in email order, without a repeat or a gap while people
// join between the pages; ?q= narrows the list; a cursor of another list or a bad limit is refused.
func TestMembersPaged(t *testing.T) {
	srv := setup(t)
	owner := client{t: t, srv: srv, user: ids.New(), email: "aaa-owner@example.test"}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid + "/members"
	add := func(email string) client {
		c := client{t: t, srv: srv, user: ids.New(), email: email}
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", base, map[string]any{"user_id": c.user, "tenant_role": "member"})
		return c
	}
	for i := range 249 {
		add(fmt.Sprintf("p%03d@example.test", i*2)) // p000, p002, …: room for people who join in between
	}

	// the default page is 100, with a cursor for the rest
	first := owner.must(http.StatusOK, "GET", base, nil)
	if got := len(first["items"].([]any)); got != store.DefaultPageLimit || first["next_cursor"] == nil {
		t.Fatalf("default page: %d items, next %v", got, first["next_cursor"])
	}

	var joined []string
	all, n := pages(owner, base, 100, func(page int) {
		// one who sorts before the page just read (the next pages must not show it twice or shift) and one after
		joined = append(joined, add(fmt.Sprintf("p%03d@example.test", page*2+1)).user.String(),
			add(fmt.Sprintf("p%03d@example.test", 497-page*2)).user.String())
	})
	if n != 3 {
		t.Fatalf("%d pages", n)
	}
	seen := map[string]bool{}
	var emails []string
	for _, m := range all {
		id := m["user_id"].(string)
		if seen[id] {
			t.Fatalf("%v is listed twice", m["email"])
		}
		seen[id] = true
		emails = append(emails, m["email"].(string))
	}
	if !slices.IsSorted(emails) {
		t.Fatalf("not in email order: %v", emails)
	}
	if !seen[owner.user.String()] || len(all) < 250 {
		t.Fatalf("%d members listed", len(all))
	}
	for i := range 249 {
		if !slices.Contains(emails, fmt.Sprintf("p%03d@example.test", i*2)) {
			t.Fatalf("p%03d is missing", i*2)
		}
	}
	// those who joined after the pages they sort into were read appear once at most; those ahead of the reader appear
	if !seen[joined[len(joined)-1]] {
		t.Fatal("a member who joined ahead of the reader is missing")
	}

	// q matches email and display name, case-insensitively, and treats % and _ as themselves
	if got := owner.must(http.StatusOK, "GET", base+"?q=P01", nil)["items"].([]any); len(got) != 5 { // p010 … p018
		t.Fatalf("q=P01: %v", got)
	}
	if got := owner.must(http.StatusOK, "GET", base+"?q=%25", nil)["items"].([]any); len(got) != 0 {
		t.Fatalf("q=%%: %d members", len(got))
	}

	// a member reads the list too (the route needs no admin role)
	member := add("zzz@example.test")
	if got := member.must(http.StatusOK, "GET", base+"?q=zzz", nil)["items"].([]any); len(got) != 1 {
		t.Fatalf("member's search: %v", got)
	}

	// refusals, and a limit above the most is the most
	owner.must(http.StatusBadRequest, "GET", base+"?limit=0", nil)
	owner.must(http.StatusBadRequest, "GET", base+"?limit=ten", nil)
	owner.must(http.StatusBadRequest, "GET", base+"?cursor=not-a-cursor", nil)
	if out := owner.must(http.StatusOK, "GET", base+"?limit=5000", nil); len(out["items"].([]any)) != len(all)+3 ||
		out["next_cursor"] != nil {
		t.Fatalf("limit above the most: %d items", len(out["items"].([]any)))
	}
	wsCursor := first["next_cursor"].(string)
	owner.must(http.StatusBadRequest, "GET", "/v1/tenants/"+tid+"/workspaces?cursor="+url.QueryEscape(wsCursor), nil)
}

// TestInvitationsPaged: 501 invitations are no longer cut at 500 without a sign: the list pages, newest first, and the
// pages hold every one.
func TestInvitationsPaged(t *testing.T) {
	srv, st, _ := setupFull(t)
	st.SetInvitationLimits(store.InvitationLimits{}) // more than an organisation sends in a day
	owner := client{t: t, srv: srv, user: ids.New()}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid + "/invitations"
	for from := 0; from < 501; from += 500 {
		var csv strings.Builder
		csv.WriteString("email\n")
		for i := from; i < min(from+500, 501); i++ {
			fmt.Fprintf(&csv, "inv%03d@example.test\n", i)
		}
		req, _ := http.NewRequest("POST", srv.URL+base+":bulk", strings.NewReader(csv.String()))
		req.Header.Set("Content-Type", "text/csv")
		req.Header.Set("X-Matura-Dev-User", owner.user.String())
		req.Header.Set("X-Matura-Dev-Email", owner.user.String()[24:]+"@example.test")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("bulk: %d %s", res.StatusCode, body)
		}
	}
	first := owner.must(http.StatusOK, "GET", base+"?limit=500", nil)
	if len(first["items"].([]any)) != 500 || first["next_cursor"] == nil {
		t.Fatalf("500 of 501 without a next_cursor: %d", len(first["items"].([]any)))
	}
	all, _ := pages(owner, base, 200, nil)
	seen := map[string]bool{}
	for _, inv := range all {
		if seen[inv["email"].(string)] {
			t.Fatalf("%v twice", inv["email"])
		}
		seen[inv["email"].(string)] = true
	}
	if len(seen) != 501 {
		t.Fatalf("%d invitations listed", len(seen))
	}
	if err := newestFirst(all); err != nil {
		t.Fatal(err)
	}
}

// newestFirst checks a list's order the way the store sorts it: by created_at, newest first, and by id, largest first,
// where two share a time (a bulk import writes many rows in one transaction, so they do). The times are compared as
// times: JSON writes them with trailing zeros left off ("…05.123Z" is earlier than "…05.1231Z"), so the strings do not
// sort the way the times do.
func newestFirst(items []map[string]any) error {
	for i := 1; i < len(items); i++ {
		a, errA := time.Parse(time.RFC3339Nano, items[i-1]["created_at"].(string))
		b, errB := time.Parse(time.RFC3339Nano, items[i]["created_at"].(string))
		if errA != nil || errB != nil {
			return fmt.Errorf("created_at at %d: %v %v", i, errA, errB)
		}
		switch {
		case a.Before(b):
			return fmt.Errorf("not newest first at %d: %s is before %s", i, a.Format(time.RFC3339Nano), b.Format(time.RFC3339Nano))
		case a.Equal(b) && items[i-1]["id"].(string) <= items[i]["id"].(string):
			return fmt.Errorf("not largest id first within one time at %d", i)
		}
	}
	return nil
}

// TestNewestFirstComparesTimes: the first TestInvitationsPaged compared the created_at strings and failed now and then,
// whenever a time with trailing zeros left off was followed by one that shares its start. Two such times are in the
// right order as times and in the wrong order as strings.
func TestNewestFirstComparesTimes(t *testing.T) {
	list := []map[string]any{
		{"id": "b", "created_at": "2026-12-02T10:00:05.1231Z"},
		{"id": "a", "created_at": "2026-12-02T10:00:05.123Z"},
		{"id": "9", "created_at": "2026-12-02T10:00:05.123Z"},
	}
	if err := newestFirst(list); err != nil {
		t.Fatal(err)
	}
	if as, bs := list[0]["created_at"].(string), list[1]["created_at"].(string); as >= bs {
		t.Fatal("the strings sort the same way as the times: this test no longer shows the old mistake")
	}
	if newestFirst([]map[string]any{list[1], list[0]}) == nil {
		t.Fatal("an older entry before a newer one passed")
	}
	if newestFirst([]map[string]any{list[2], list[1]}) == nil {
		t.Fatal("a smaller id before a larger one at the same time passed")
	}
}

// TestOtherListsPaged: tenants, workspaces and grants page the same way.
func TestOtherListsPaged(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	owner := client{t: t, srv: srv, user: ids.New()}
	var tids []string
	for i := range 3 {
		tids = append(tids, owner.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": fmt.Sprintf("org-%d", i), "name": "Org"})["id"].(string))
	}
	if got, n := pages(owner, "/v1/tenants", 2, nil); len(got) != 3 || n != 2 {
		t.Fatalf("tenants: %d in %d pages", len(got), n)
	}
	base := "/v1/tenants/" + tids[0]
	owner.must(http.StatusOK, "PUT", base+"/apps/devflow", nil)
	for i := range 4 {
		owner.must(http.StatusCreated, "POST", base+"/workspaces", map[string]any{"name": fmt.Sprintf("WS %d", i)})
	}
	ws, n := pages(owner, base+"/workspaces", 2, nil)
	if len(ws) != 5 || n != 3 || ws[0]["is_default"] != true {
		t.Fatalf("workspaces: %d in %d pages, first %v", len(ws), n, ws[0])
	}
	for _, w := range ws {
		owner.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": "devflow", "user_id": owner.user,
			"role": "operator", "workspace_id": w["id"]})
	}
	gs, _ := pages(owner, base+"/grants?app=devflow", 2, nil)
	if len(gs) < 5 {
		t.Fatalf("grants: %d", len(gs))
	}
	ids := map[string]bool{}
	for _, g := range gs {
		ids[g["id"].(string)] = true
	}
	if len(ids) != len(gs) {
		t.Fatal("a grant is listed twice")
	}
}

// TestSnapshotPaged: a tenant's snapshot comes a page at a time, and the pages together are the whole snapshot; the
// index names the tenants that left; a tenant that turned the app off answers its row only; without a limit, a
// snapshot above the cap is refused with too-many-rows rather than cut.
func TestSnapshotPaged(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/secrets", map[string]any{"label": "backend"})
	df := appClient{t: t, srv: srv, clientID: "devflow", pass: sec["secret"].(string)}
	owner := client{t: t, srv: srv, user: ids.New()}
	acme := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	beta := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "beta", "name": "Beta"})["id"].(string)
	for _, tid := range []string{acme, beta} {
		owner.must(http.StatusOK, "PUT", "/v1/tenants/"+tid+"/apps/devflow", nil)
	}
	for range 3 {
		c := client{t: t, srv: srv, user: ids.New()}
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/members",
			map[string]any{"user_id": c.user, "tenant_role": "member"})
		owner.must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/grants",
			map[string]any{"app": "devflow", "user_id": c.user, "role": "operator"})
	}

	code, whole := df.get("/v1/apps/devflow/snapshot?tenant=" + acme)
	if code != http.StatusOK || whole["next_page"] != nil || whole["app_status"] != "enabled" {
		t.Fatalf("whole: %d %v", code, whole)
	}
	count := func(s map[string]any) map[string]int {
		out := map[string]int{}
		for _, k := range []string{"workspaces", "users", "memberships", "grants"} {
			out[k] = len(s[k].([]any))
		}
		return out
	}
	want := count(whole)
	got := map[string]int{}
	page, pagesRead := "", 0
	for {
		q := "?tenant=" + acme + "&limit=2"
		if page != "" {
			q += "&page=" + url.QueryEscape(page)
		}
		code, s := df.get("/v1/apps/devflow/snapshot" + q)
		if code != http.StatusOK {
			t.Fatalf("page %d: %d %v", pagesRead, code, s)
		}
		pagesRead++
		rows := 0
		for k, n := range count(s) {
			got[k] += n
			rows += n
		}
		if rows > 2 || s["tenant"] == nil || len(s["roles"].([]any)) == 0 {
			t.Fatalf("page %d: %v", pagesRead, s)
		}
		next, _ := s["next_page"].(string)
		if next == "" {
			break
		}
		page = next
	}
	if fmt.Sprint(got) != fmt.Sprint(want) || pagesRead < 5 {
		t.Fatalf("pages: %v in %d pages, whole: %v", got, pagesRead, want)
	}
	if code, _ := df.get("/v1/apps/devflow/snapshot?tenant=" + beta + "&page=" + url.QueryEscape(page)); code != http.StatusBadRequest {
		t.Fatalf("another tenant's page: %d", code)
	}

	// beta turns devflow off: the index names it as left, and its own snapshot is its row only
	owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+beta+"/apps/devflow", nil)
	_, index := df.get("/v1/apps/devflow/snapshot")
	left := index["tenants_left"].([]any)
	if len(index["tenants"].([]any)) != 1 || len(left) != 1 || index["as_of_version"].(float64) <= 0 {
		t.Fatalf("index: %v", index)
	}
	if l := left[0].(map[string]any); l["app_status"] != "disabled" || l["tenant"].(map[string]any)["id"] != beta ||
		l["app_version"].(float64) <= 0 {
		t.Fatalf("left: %v", l)
	}
	code, s := df.get("/v1/apps/devflow/snapshot?tenant=" + beta)
	if code != http.StatusOK || s["app_status"] != "disabled" || s["tenant"] == nil || len(s["memberships"].([]any)) != 0 {
		t.Fatalf("a tenant that turned the app off: %d %v", code, s)
	}
	if code, _ := df.get("/v1/apps/devflow/snapshot?tenant=" + uuid.NewString()); code != http.StatusNotFound {
		t.Fatalf("a tenant that never had the app: %d", code)
	}

	// without a limit, above the cap: refused, never cut
	defer func(n int) { store.SnapshotCap = n }(store.SnapshotCap)
	store.SnapshotCap = 3
	code, s = df.get("/v1/apps/devflow/snapshot?tenant=" + acme)
	if code != http.StatusUnprocessableEntity || !strings.HasSuffix(fmt.Sprint(s["type"]), "too-many-rows") {
		t.Fatalf("above the cap: %d %v", code, s)
	}
	if code, _ := df.get("/v1/apps/devflow/snapshot?tenant=" + acme + "&limit=3"); code != http.StatusOK {
		t.Fatalf("a page of the cap: %d", code)
	}
}

// TestSnapshotUsers: ?users= gives the rows of the named members of the tenant, and of nobody else.
func TestSnapshotUsers(t *testing.T) {
	srv := setup(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/secrets", map[string]any{"label": "backend"})
	df := appClient{t: t, srv: srv, clientID: "devflow", pass: sec["secret"].(string)}
	owner, stranger := client{t: t, srv: srv, user: ids.New()}, client{t: t, srv: srv, user: ids.New()}
	acme := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	beta := stranger.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "beta", "name": "Beta"})["id"].(string)
	owner.must(http.StatusOK, "PUT", "/v1/tenants/"+acme+"/apps/devflow", nil)
	stranger.must(http.StatusOK, "PUT", "/v1/tenants/"+beta+"/apps/devflow", nil)
	var members []string
	for range 3 {
		c := client{t: t, srv: srv, user: ids.New()}
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+acme+"/members",
			map[string]any{"user_id": c.user, "tenant_role": "member"})
		members = append(members, c.user.String())
	}
	owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+acme+"/members/"+members[2], nil)

	asked := strings.Join([]string{members[0], members[1], members[2], stranger.user.String(), uuid.NewString()}, ",")
	code, s := df.get("/v1/apps/devflow/snapshot?tenant=" + acme + "&users=" + asked)
	if code != http.StatusOK || s["cursor"] == nil || s["tenant"] == nil || s["next_page"] != nil {
		t.Fatalf("users: %d %v", code, s)
	}
	var got []string
	for _, u := range s["users"].([]any) {
		got = append(got, u.(map[string]any)["id"].(string))
	}
	want := []string{members[0], members[1]}
	slices.Sort(want)
	if !slices.Equal(got, want) { // not who left, nor another tenant's member
		t.Fatalf("users %v, want %v", got, want)
	}
	for _, k := range []string{"workspaces", "memberships", "grants"} {
		if len(s[k].([]any)) != 0 {
			t.Fatalf("%s beside the users asked for: %v", k, s[k])
		}
	}
	many := strings.Repeat(","+members[0], 101)[1:]
	for query, status := range map[string]int{
		"?users=" + members[0]:                                 http.StatusBadRequest, // of no tenant
		"?tenant=" + acme + "&users=":                          http.StatusBadRequest,
		"?tenant=" + acme + "&users=x":                         http.StatusBadRequest,
		"?tenant=" + acme + "&users=" + many:                   http.StatusBadRequest,
		"?tenant=" + acme + "&limit=2&users=" + members[0]:     http.StatusBadRequest,
		"?tenant=" + acme + "&page=x&users=" + members[0]:      http.StatusBadRequest,
		"?tenant=" + uuid.NewString() + "&users=" + members[0]: http.StatusNotFound,
	} {
		if code, s := df.get("/v1/apps/devflow/snapshot" + query); code != status {
			t.Errorf("%s: %d %v, want %d", query, code, s, status)
		}
	}
	owner.must(http.StatusNoContent, "DELETE", "/v1/tenants/"+acme+"/apps/devflow", nil)
	code, s = df.get("/v1/apps/devflow/snapshot?tenant=" + acme + "&users=" + members[0])
	if code != http.StatusOK || s["app_status"] != "disabled" || len(s["users"].([]any)) != 0 {
		t.Fatalf("a tenant that turned the app off: %d %v", code, s)
	}
}

// TestListFilters: the filters and counts the portal's pages ask for, so that no page reads a whole organisation.
func TestListFilters(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", launchable("notes", "https://notes.example.com/login"))
	owner := client{t: t, srv: srv, user: ids.New(), email: "aa@example.test"}
	tid := owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	base := "/v1/tenants/" + tid
	owner.must(http.StatusOK, "PUT", base+"/apps/notes", nil)
	var people []client
	for i := range 5 {
		c := client{t: t, srv: srv, user: ids.New(), email: fmt.Sprintf("p%d@example.test", i)}
		c.must(http.StatusOK, "GET", "/v1/me", nil)
		owner.asOperator().must(http.StatusCreated, "POST", base+"/members", map[string]any{"user_id": c.user, "tenant_role": "member"})
		owner.must(http.StatusCreated, "POST", base+"/grants", map[string]any{"app": "notes", "user_id": c.user, "role": "viewer"})
		people = append(people, c)
	}
	owner.must(http.StatusOK, "PATCH", base+"/members/"+people[0].user.String(), map[string]any{"tenant_role": "admin"})
	owner.must(http.StatusOK, "PATCH", base+"/members/"+people[1].user.String(), map[string]any{"status": "deactivated"})
	two := people[3].user.String() + "," + people[2].user.String()
	field := func(out map[string]any, name string) string {
		var got []string
		for _, it := range out["items"].([]any) {
			got = append(got, fmt.Sprint(it.(map[string]any)[name]))
		}
		return strings.Join(got, " ")
	}
	for query, want := range map[string]string{
		"role=admin":                        "p0@example.test",
		"status=deactivated":                "p1@example.test",
		"status=active&role=member":         "p2@example.test p3@example.test p4@example.test",
		"source=signup":                     "",
		"user_id=" + two:                    "p2@example.test p3@example.test",
		"q=p0&status=active&limit=1":        "p0@example.test",
		"user_id=" + two + "&q=p3&limit=10": "p3@example.test",
	} {
		if got := field(owner.must(http.StatusOK, "GET", base+"/members?"+query, nil), "email"); got != want {
			t.Errorf("members?%s: %q, want %q", query, got, want)
		}
	}
	// the count is of all that match, not of the page, and only on request
	out := people[4].must(http.StatusOK, "GET", base+"/members?status=active&limit=1&count=true", nil)
	if out["count"] != 5.0 || len(out["items"].([]any)) != 1 {
		t.Fatalf("count: %v", out)
	}
	if out := owner.must(http.StatusOK, "GET", base+"/members", nil); out["count"] != nil {
		t.Fatalf("a count nobody asked for: %v", out["count"])
	}
	if got := owner.must(http.StatusOK, "GET", base+"/grants?user_id="+two, nil)["items"].([]any); len(got) != 2 {
		t.Fatalf("grants of two people: %v", got)
	}
	if app := owner.must(http.StatusOK, "GET", base+"/apps", nil)["items"].([]any)[0].(map[string]any); app["roles_granted"] != 5.0 {
		t.Fatalf("roles granted: %v", app)
	}
	many := strings.Repeat(two+",", 50) + two
	for _, bad := range []string{"/members?role=king", "/members?status=removed", "/members?source=x", "/members?count=yes",
		"/members?user_id=x", "/members?user_id=" + many, "/grants?user_id=" + two + ",", "/grants?earlier_rule=x",
		"/invitations?state=lost", "/invitations?expires_before=soon"} {
		owner.must(http.StatusBadRequest, "GET", base+bad, nil)
	}

	// invitations by state, by address and by expiry; a pending one past its expiry is expired
	invite := func(email string) string {
		return owner.must(http.StatusCreated, "POST", base+"/invitations", map[string]any{"email": email})["id"].(string)
	}
	soon, late, gone, revoked := invite("soon@else.test"), invite("late@else.test"), invite("gone@else.test"), invite("revoked@else.test")
	owner.must(http.StatusNoContent, "DELETE", base+"/invitations/"+revoked, nil)
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `SELECT set_config('matura.scope', 'operator', true)`)
		for id, in := range map[string]string{soon: "1 day", gone: "-1 day"} {
			if err == nil {
				_, err = tx.Exec(t.Context(), `UPDATE invitation SET expires_at = now() + $2::text::interval WHERE id = $1`, id, in)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out = owner.must(http.StatusOK, "GET", base+"/invitations?state=pending&limit=1&count=true", nil)
	if fmt.Sprint(out["count"], out["states"]) != "2 map[accepted:0 expired:1 pending:2 revoked:1]" || field(out, "id") != late {
		t.Fatalf("pending: %v", out)
	}
	in2days := url.QueryEscape(time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339))
	out = owner.must(http.StatusOK, "GET", base+"/invitations?state=pending&count=true&expires_before="+in2days, nil)
	if out["count"] != 1.0 || field(out, "id") != soon {
		t.Fatalf("expiring: %v", out)
	}
	if out := owner.must(http.StatusOK, "GET", base+"/invitations?state=expired", nil); field(out, "id") != gone || out["count"] != nil {
		t.Fatalf("expired: %v", out)
	}
	if got := field(owner.must(http.StatusOK, "GET", base+"/invitations?q=REVOKED@", nil), "id"); got != revoked {
		t.Fatalf("by address: %v", got)
	}
}
