// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
)

// codeOf takes the code out of a sign-up link's address.
func codeOf(t *testing.T, link map[string]any) string {
	t.Helper()
	raw, _ := link["url"].(string)
	u, err := url.Parse(raw)
	if err != nil || u.Path != "/portal/join" || u.Query().Get("code") == "" {
		t.Fatalf("sign-up link %q has no code", raw)
	}
	return u.Query().Get("code")
}

func preview(t *testing.T, srv string, code string) (int, map[string]any) {
	t.Helper()
	res, err := http.Get(srv + "/signup/preview?code=" + url.QueryEscape(code))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("preview is cacheable: %q", res.Header.Get("Cache-Control"))
	}
	return res.StatusCode, out
}

func problemType(out map[string]any) string {
	s, _ := out["type"].(string)
	return strings.TrimPrefix(s, "https://matura.dev/problems/")
}

func sqlAsOperator(t *testing.T, pool *pgxpool.Pool, q string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, q, args...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

type signupOrg struct {
	srv          string
	owner, admin client
	tid          string
	op           client
}

func newSignupOrg(t *testing.T, srv *httptest.Server) signupOrg {
	t.Helper()
	o := signupOrg{srv: srv.URL, op: client{t: t, srv: srv, user: ids.New(), op: true}}
	o.op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	o.op.must(http.StatusOK, "PUT", "/admin/v1/apps/agentcanvas", canvasManifest)
	o.owner = client{t: t, srv: srv, user: ids.New()}
	o.admin = client{t: t, srv: srv, user: ids.New()}
	o.admin.must(http.StatusOK, "GET", "/v1/me", nil)
	o.tid = o.owner.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	o.owner.must(http.StatusOK, "PUT", "/v1/tenants/"+o.tid+"/apps/devflow", nil)
	o.owner.must(http.StatusOK, "PUT", "/v1/tenants/"+o.tid+"/apps/agentcanvas", nil)
	o.owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+o.tid+"/members",
		map[string]any{"user_id": o.admin.user, "tenant_role": "admin"})
	return o
}

func (o signupOrg) link(c client, body map[string]any) map[string]any {
	return c.must(http.StatusCreated, "POST", "/v1/tenants/"+o.tid+"/signup-links", body)
}

func (o signupOrg) member(c client) map[string]any {
	for _, m := range o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/members", nil)["items"].([]any) {
		if m := m.(map[string]any); m["user_id"] == c.user.String() {
			return m
		}
	}
	return nil
}

// TestSignupLinks: making, previewing, joining and ending sign-up links (access features §4.2).
func TestSignupLinks(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	o := newSignupOrg(t, srv)
	member := client{t: t, srv: srv, user: ids.New()}
	member.must(http.StatusOK, "GET", "/v1/me", nil)
	o.owner.asOperator().must(http.StatusCreated, "POST", "/v1/tenants/"+o.tid+"/members", map[string]any{"user_id": member.user})

	// nobody has a link yet; members do not see or make them
	list := o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)
	if list["allowed"] != true || len(list["items"].([]any)) != 0 {
		t.Fatalf("a new organisation: %v", list)
	}
	member.must(http.StatusForbidden, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)
	member.must(http.StatusForbidden, "POST", "/v1/tenants/"+o.tid+"/signup-links", map[string]any{"label": "x"})

	// an admin makes one: member only, the defaults of the plan; with the earlier rule's default roles, asked for
	// (a link gives them only when asked: docs/review/2026-11-30-portals-roles-linking.md §2.5)
	l := o.link(o.admin, map[string]any{"label": "Demo, 3 December", "max_uses": 2,
		"app_roles": []map[string]any{{"app": "agentcanvas", "role": "viewer"}}, "grant_defaults": true})
	code := codeOf(t, l)
	if len(code) != 43 || l["state"] != "active" || l["used"] != 0.0 || l["email_verification"] != "required" ||
		l["grant_defaults"] != true || l["created_by"] != o.admin.user.String() {
		t.Fatalf("created: %v", l)
	}
	listed := o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)["items"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["url"] != l["url"] {
		t.Fatalf("the link can be copied again: %v", listed)
	}
	// roles a link may not give
	for _, bad := range []map[string]any{
		{"label": "x", "app_roles": []map[string]any{{"app": "agentcanvas", "role": "admin"}}}, // holds *
		{"label": "x", "app_roles": []map[string]any{{"app": "nope", "role": "viewer"}}},
		{"label": "x", "expires_in": 60},
		{"label": "x", "max_uses": 1001},
		{"label": ""},
		{"label": "x", "allowed_email_domains": []string{"not a domain"}},
	} {
		if code, out := o.owner.do("POST", "/v1/tenants/"+o.tid+"/signup-links", bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d %v", bad, code, out)
		}
	}
	if code, out := o.owner.do("POST", "/v1/tenants/"+o.tid+"/signup-links", map[string]any{"label": "x",
		"email_verification": "none"}); code != http.StatusForbidden || problemType(out) != "signup-unverified-off" {
		t.Fatalf("email_verification none: %d %v", code, out)
	}

	// the join page's preview
	code0, pv := preview(t, srv.URL, code)
	if code0 != http.StatusOK || pv["tenant_name"] != "Acme" || pv["registration"] != true || len(pv["social"].([]any)) != 0 {
		t.Fatalf("preview: %d %v", code0, pv)
	}
	if c, out := preview(t, srv.URL, "no-such-code"); c != http.StatusGone || problemType(out) != "signup-closed" {
		t.Fatalf("unknown code: %d %v", c, out)
	}

	// a new person joins: member, with the link's app role and the other app's default role
	ann := client{t: t, srv: srv, user: ids.New()}
	joined := ann.must(http.StatusOK, "POST", "/v1/signup:join", map[string]any{"code": code})
	if joined["joined"] != true || joined["tenant"].(map[string]any)["slug"] != "acme" ||
		joined["membership"].(map[string]any)["tenant_role"] != "member" {
		t.Fatalf("join: %v", joined)
	}
	if roles := rolesOf(o.owner, o.tid, ann.user.String()); roles["agentcanvas"] != "viewer" || roles["devflow"] != "operator" {
		t.Fatalf("roles after joining: %v", roles)
	}
	if m := o.member(ann); m["source"] != "signup" || m["signup_link_id"] != l["id"] {
		t.Fatalf("member listing: %v", m)
	}
	if m := o.member(member); m["source"] != "other" || m["signup_link_id"] != nil {
		t.Fatalf("a member added otherwise: %v", m)
	}
	// joining again counts nothing
	if again := ann.must(http.StatusOK, "POST", "/v1/signup:join", map[string]any{"code": code}); again["joined"] != false {
		t.Fatalf("join again: %v", again)
	}
	// unconfirmed addresses and other domains are refused, and audited
	unconfirmed := client{t: t, srv: srv, user: ids.New(), unverified: true}
	if c, out := unconfirmed.do("POST", "/v1/signup:join", map[string]any{"code": code}); c != http.StatusForbidden ||
		problemType(out) != "email-not-verified" {
		t.Fatalf("unconfirmed: %d %v", c, out)
	}
	domains := o.link(o.owner, map[string]any{"label": "Customer", "allowed_email_domains": []string{"Customer.Test"}})
	if c, out := member.do("POST", "/v1/signup:join", map[string]any{"code": codeOf(t, domains)}); c != http.StatusOK || out["joined"] != false {
		t.Fatalf("an existing member with another domain is told they are in: %d %v", c, out)
	}
	other := client{t: t, srv: srv, user: ids.New()}
	if c, out := other.do("POST", "/v1/signup:join", map[string]any{"code": codeOf(t, domains)}); c != http.StatusForbidden ||
		problemType(out) != "signup-domain" {
		t.Fatalf("another domain: %d %v", c, out)
	}
	customer := client{t: t, srv: srv, user: ids.New(), email: "cara@customer.test"}
	customer.must(http.StatusOK, "POST", "/v1/signup:join", map[string]any{"code": codeOf(t, domains)})
	// a link made without grant_defaults gives no default role, even before the organisation's change
	if roles := rolesOf(o.owner, o.tid, customer.user.String()); domains["grant_defaults"] != false || len(roles) != 0 {
		t.Fatalf("a link without grant_defaults: %v, roles %v", domains["grant_defaults"], roles)
	}

	// the second use of two; then it is used up, for the preview and the join alike
	bob := client{t: t, srv: srv, user: ids.New()}
	bob.must(http.StatusOK, "POST", "/v1/signup:join", map[string]any{"code": code})
	carl := client{t: t, srv: srv, user: ids.New()}
	if c, out := carl.do("POST", "/v1/signup:join", map[string]any{"code": code}); c != http.StatusGone || problemType(out) != "signup-closed" {
		t.Fatalf("used up: %d %v", c, out)
	}
	if c, _ := preview(t, srv.URL, code); c != http.StatusGone {
		t.Fatalf("preview of a used-up link: %d", c)
	}
	for _, it := range o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)["items"].([]any) {
		if it := it.(map[string]any); it["id"] == l["id"] && (it["state"] != "used-up" || it["url"] != nil || it["used"] != 2.0 ||
			it["members"] != 2.0) {
			t.Fatalf("a used-up link: %v", it)
		}
	}

	// sign-up members create no organisation
	if me := ann.must(http.StatusOK, "GET", "/v1/me", nil); me["can_create_tenant"] != false {
		t.Fatalf("a sign-up member: %v", me)
	}
	if c, out := ann.do("POST", "/v1/tenants", map[string]any{"slug": "anns", "name": "Ann's"}); c != http.StatusForbidden ||
		problemType(out) != "tenant-signup-closed" {
		t.Fatalf("a sign-up member creating an organisation: %d %v", c, out)
	}
	if me := member.must(http.StatusOK, "GET", "/v1/me", nil); me["can_create_tenant"] != true {
		t.Fatalf("a member added otherwise: %v", me)
	}

	// expiry needs no job
	exp := o.link(o.owner, map[string]any{"label": "Old"})
	sqlAsOperator(t, pool, `UPDATE signup_link SET expires_at = now() - interval '1 minute' WHERE id = $1`, exp["id"])
	if c, _ := preview(t, srv.URL, codeOf(t, exp)); c != http.StatusGone {
		t.Fatalf("an expired link: %d", c)
	}

	// ending with remove_members: the sign-up members go, one promoted since stays; the removed cannot come back
	o.owner.must(http.StatusOK, "PATCH", "/v1/tenants/"+o.tid+"/members/"+bob.user.String(), map[string]any{"tenant_role": "admin"})
	ended := o.owner.must(http.StatusOK, "DELETE", "/v1/tenants/"+o.tid+"/signup-links/"+l["id"].(string)+"?remove_members=true", nil)
	if ended["removed"] != 1.0 || o.member(ann) != nil || o.member(bob) == nil {
		t.Fatalf("ended with removal: %v; ann %v, bob %v", ended, o.member(ann), o.member(bob))
	}
	fresh := o.link(o.owner, map[string]any{"label": "Again"})
	if c, out := ann.do("POST", "/v1/signup:join", map[string]any{"code": codeOf(t, fresh)}); c != http.StatusForbidden ||
		problemType(out) != "signup-removed" {
		t.Fatalf("a removed person: %d %v", c, out)
	}
	o.owner.must(http.StatusOK, "DELETE", "/v1/tenants/"+o.tid+"/signup-links/"+fresh["id"].(string), nil)
	if c, _ := preview(t, srv.URL, codeOf(t, fresh)); c != http.StatusGone {
		t.Fatalf("an ended link: %d", c)
	}

	// the audit log names links and refusals, never the code
	_, _, body := o.owner.raw("GET", "/v1/tenants/"+o.tid+"/audit?limit=200", nil)
	for _, want := range []string{"signup_link.created", "signup.joined", "signup.refused", "signup_link.revoked",
		"email-not-verified", "domain", "removed"} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("audit log lacks %s", want)
		}
	}
	for _, secret := range []string{code, codeOf(t, fresh), codeOf(t, domains)} {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatal("a sign-up code is in the audit log")
		}
	}
}

// TestSignupLinkResponseIsNotReplayed: the link's address is a secret, so an idempotent retry does not replay it.
func TestSignupLinkResponseIsNotReplayed(t *testing.T) {
	srv := setup(t)
	o := newSignupOrg(t, srv)
	post := func() (int, []byte) {
		b, _ := json.Marshal(map[string]any{"label": "Demo"})
		req, _ := http.NewRequest("POST", srv.URL+"/v1/tenants/"+o.tid+"/signup-links", bytes.NewReader(b))
		req.Header.Set("X-Matura-Dev-User", o.owner.user.String())
		req.Header.Set("X-Matura-Dev-Email", emailOf(o.owner))
		req.Header.Set("Idempotency-Key", "make-link-1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, out
	}
	first, body := post()
	if first != http.StatusCreated {
		t.Fatalf("first: %d %s", first, body)
	}
	code := codeOf(t, func() map[string]any { var m map[string]any; _ = json.Unmarshal(body, &m); return m }())
	again, body := post()
	if again != http.StatusConflict || bytes.Contains(body, []byte(code)) {
		t.Fatalf("retry: %d %s", again, body)
	}
}

// TestSignupLinkLimits: the use cap holds under concurrent joins, a full organisation counts nothing, and at most ten
// links work at once.
func TestSignupLinkLimits(t *testing.T) {
	srv := setup(t)
	o := newSignupOrg(t, srv)
	l := o.link(o.owner, map[string]any{"label": "Rush", "max_uses": 3})
	code := codeOf(t, l)
	var wg sync.WaitGroup
	var mu sync.Mutex
	statuses := map[int]int{}
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := client{t: t, srv: srv, user: ids.New()}
			got, _ := c.do("POST", "/v1/signup:join", map[string]any{"code": code})
			mu.Lock()
			statuses[got]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if statuses[http.StatusOK] != 3 || statuses[http.StatusGone] != 5 {
		t.Fatalf("concurrent joins at the cap: %v", statuses)
	}

	// a full organisation: 402, and the link counts nothing
	o.op.must(http.StatusOK, "PUT", "/admin/v1/plans/tiny", map[string]any{"name": "Tiny", "limits": map[string]any{"max_members": 5}})
	o.op.must(http.StatusOK, "PUT", "/admin/v1/tenants/"+o.tid+"/plan", map[string]any{"plan": "tiny"})
	seats := o.link(o.owner, map[string]any{"label": "Seats"}) // owner, admin and three joined: five
	late := client{t: t, srv: srv, user: ids.New()}
	if c, out := late.do("POST", "/v1/signup:join", map[string]any{"code": codeOf(t, seats)}); c != http.StatusPaymentRequired ||
		problemType(out) != "plan-limit" {
		t.Fatalf("no free seat: %d %v", c, out)
	}
	for _, it := range o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil)["items"].([]any) {
		if it := it.(map[string]any); it["id"] == seats["id"] && it["used"] != 0.0 {
			t.Fatalf("a refused join was counted: %v", it)
		}
	}
	// the plan can leave sign-up links out
	o.op.must(http.StatusOK, "PUT", "/admin/v1/plans/tiny", map[string]any{"name": "Tiny", "limits": map[string]any{
		"features": map[string]any{"self_signup": false}}})
	if c, out := o.owner.do("POST", "/v1/tenants/"+o.tid+"/signup-links", map[string]any{"label": "x"}); c != http.StatusForbidden ||
		problemType(out) != "self-signup-off" {
		t.Fatalf("a plan without sign-up links: %d %v", c, out)
	}
	if c, _ := preview(t, srv.URL, codeOf(t, seats)); c != http.StatusGone {
		t.Fatalf("a link of a plan without sign-up links: %d", c)
	}
	if got := o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil); got["allowed"] != false {
		t.Fatalf("allowed: %v", got)
	}
	o.op.must(http.StatusOK, "PUT", "/admin/v1/plans/tiny", map[string]any{"name": "Tiny", "limits": map[string]any{}})

	// at most ten links that work (one works now: the used-up one does not count)
	for i := range 9 {
		o.link(o.owner, map[string]any{"label": "L" + string(rune('a'+i))})
	}
	if c, out := o.owner.do("POST", "/v1/tenants/"+o.tid+"/signup-links", map[string]any{"label": "eleven"}); c != http.StatusUnprocessableEntity {
		t.Fatalf("an eleventh link: %d %v", c, out)
	}
}

// TestSelfSignupSwitches: the operator's switch closes every link at once; the override lets sign-up members create
// organisations.
func TestSelfSignupSwitches(t *testing.T) {
	var server *api.Server
	srv, _, _, _ := setupPool(t, func(s *api.Server) { server = s })
	o := newSignupOrg(t, srv)
	code := codeOf(t, o.link(o.owner, map[string]any{"label": "Demo"}))
	ann := client{t: t, srv: srv, user: ids.New()}
	ann.must(http.StatusOK, "POST", "/v1/signup:join", map[string]any{"code": code})

	if got := o.op.must(http.StatusOK, "GET", "/admin/v1/tenants/"+o.tid+"/signup-links", nil); got["active_links"] != 1.0 ||
		got["members"] != 1.0 {
		t.Fatalf("operator's counts: %v", got)
	}
	o.owner.must(http.StatusForbidden, "GET", "/admin/v1/tenants/"+o.tid+"/signup-links", nil)
	server.SetSelfSignup(api.SelfSignup{On: true, MembersCreateTenants: true})
	if me := ann.must(http.StatusOK, "GET", "/v1/me", nil); me["can_create_tenant"] != true {
		t.Fatalf("with MATURA_SIGNUP_MEMBERS_CREATE_TENANTS=on: %v", me)
	}
	ann.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "anns", "name": "Ann's"})
	server.SetSelfSignup(api.SelfSignup{On: true})
	// owning an organisation of their own, Ann's memberships are no longer all from links
	if me := ann.must(http.StatusOK, "GET", "/v1/me", nil); me["can_create_tenant"] != true {
		t.Fatalf("an owner of their own: %v", me)
	}

	server.SetSelfSignup(api.SelfSignup{On: false})
	if c, _ := preview(t, srv.URL, code); c != http.StatusGone {
		t.Fatalf("switched off, preview: %d", c)
	}
	bob := client{t: t, srv: srv, user: ids.New()}
	if c, out := bob.do("POST", "/v1/signup:join", map[string]any{"code": code}); c != http.StatusGone {
		t.Fatalf("switched off, join: %d %v", c, out)
	}
	if c, out := o.owner.do("POST", "/v1/tenants/"+o.tid+"/signup-links", map[string]any{"label": "x"}); c != http.StatusForbidden ||
		problemType(out) != "self-signup-off" {
		t.Fatalf("switched off, make: %d %v", c, out)
	}
	if got := o.owner.must(http.StatusOK, "GET", "/v1/tenants/"+o.tid+"/signup-links", nil); got["allowed"] != false {
		t.Fatalf("switched off, list: %v", got)
	}
}
