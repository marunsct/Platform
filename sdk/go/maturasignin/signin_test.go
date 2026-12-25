// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturatest"
)

const ending = 20 * time.Second // a token with this life is due for a refresh at once

// both runs a test with the session in the cookie, and in a store.
func both(t *testing.T, test func(t *testing.T, a *testApp)) {
	t.Run("cookie", func(t *testing.T) { test(t, newApp(t, nil)) })
	t.Run("store", func(t *testing.T) { test(t, newApp(t, withStore)) })
}

func withStore(o *Options) { o.Store = &strictStore{NewMemoryStore()} }

// strictStore fails when the context has ended, as a database does.
type strictStore struct{ Store }

func (s *strictStore) Get(ctx context.Context, id string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return s.Store.Get(ctx, id)
}

func (s *strictStore) Set(ctx context.Context, id, sid string, contents []byte, ttl time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return s.Store.Set(ctx, id, sid, contents, ttl)
}

const inAcme = "ada@example.test in acme"

// S1, S2, S3
func TestSignIn(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.browser()
		b.get("/notes?q=a%20b&x=//y").wantTo(t, "/auth/sign-in?return_to=%2Fnotes%3Fq%3Da%2520b%26x%3D%2F%2Fy")
		last := b.open("/notes?q=a%20b&x=//y")
		last.wantBody(t, inAcme)
		if last.Request.URL.RequestURI() != "/notes?q=a%20b&x=//y" {
			t.Errorf("came back to %s", last.Request.URL)
		}
		landed := a.browser().land(plan{})
		landed.wantTo(t, "/notes")
		if landed.Header.Get("Cache-Control") != "no-store" {
			t.Error("the callback may be cached")
		}
		for _, c := range landed.Cookies() {
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || strings.Contains(c.Value, "ey") && strings.Contains(c.Value, ".ey") {
				t.Errorf("cookie %s", c)
			}
			if c.Name == a.kit.names.session && (c.MaxAge < 43190 || c.MaxAge > 43200) {
				t.Errorf("the session's Max-Age is %d", c.MaxAge)
			}
		}
		me := b.json("/auth/me")
		var got, want any
		_ = json.Unmarshal([]byte(me.body), &got)
		_ = json.Unmarshal([]byte(fmt.Sprintf(`{"user":{"id":%q,"email":"ada@example.test","name":"Ada"},"organisation":{"id":%q,"slug":"acme"},
			"organisation_roles":["member"],"roles":["reader"],"permissions":["note.read"],"step_up":false,"portal_url":"%s/portal/"}`,
			person, acme, a.realm.URL)), &want)
		if fmt.Sprint(got) != fmt.Sprint(want) || me.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("/me: %s", me)
		}
		me = b.json("/auth/me?permission=note.read&permission=note.write")
		if !strings.Contains(me.body, `"allowed":{"note.read":true,"note.write":false}`) {
			t.Errorf("/me with permission: %s", me)
		}
		b.json("/auth/me?"+strings.Repeat("permission=x&", 21)).want(t, 400, "too_many_permissions")
		b = a.browser()
		none := b.json("/auth/me")
		none.want(t, 401, "signed_out")
		if strings.TrimSpace(none.body) != `{"error":"signed_out","sign_in_url":"/auth/sign-in"}` {
			t.Errorf("signed out: %s", none)
		}
		if said := a.errs(); said != "" {
			t.Errorf("reported: %s", said)
		}
	})
}

func TestCookiesOnHTTPS(t *testing.T) {
	f := newRealm(t)
	k, err := New(Options{Issuer: f.issuer, ClientID: "notes", AppURL: "https://notes.example.com", SessionSecrets: [][]byte{testSecret}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	k.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/auth/sign-in", nil))
	if c := w.Header().Get("Set-Cookie"); !strings.HasPrefix(c, "__Host-matura_signin=v1.") || !strings.Contains(c, "; Secure") ||
		!strings.Contains(c, "; Path=/;") || strings.Contains(c, "Domain") {
		t.Errorf("%s", c)
	}
}

// S4, S6, S7, S20, and the refusals of the realm
func TestRefusedCallbacks(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.browser()
		a.realm.next(plan{})
		start := func() string { return b.get(b.get("/auth/sign-in").to()).to() }
		good := start()
		b.get("/auth/callback?code=x").want(t, 400, "state")
		b.get("/auth/callback?state=unknown&code=x").want(t, 400, "state")
		a.browser().get(good).want(t, 400, "state")
		one, two := start(), start()
		b.get(two).wantTo(t, "/") // three tabs at a time
		b.get(good).wantTo(t, "/")
		b.get(one).wantTo(t, "/")
		b.get(good).want(t, 400, "state") // used

		before := b.session()
		b.open("/notes").wantBody(t, inAcme)
		for name, c := range map[string]struct {
			plan   plan
			status int
			code   string
		}{
			"another issuer":       {plan{iss: "https://other.example"}, 400, "state"},
			"no issuer":            {plan{iss: "-"}, 400, "state"},
			"another audience":     {plan{audience: "billing"}, 500, "sign_in_failed"},
			"an unknown key":       {plan{stranger: true}, 500, "sign_in_failed"},
			"an ID token":          {plan{claims: map[string]any{"typ": "ID"}}, 500, "sign_in_failed"},
			"no refresh token":     {plan{status: 200, body: `{"access_token":"x"}`}, 500, "sign_in_failed"},
			"not JSON":             {plan{status: 200, body: `<html>`}, 500, "sign_in_failed"},
			"no organisation":      {plan{org: "-"}, 403, "no_organisation"},
			"a wrong secret":       {plan{status: 401, body: `{"error":"invalid_client"}`}, 500, "sign_in_failed"},
			"the realm is down":    {plan{status: 502}, 503, "unavailable"},
			"not a member":         {plan{refuse: "not_a_member"}, 403, "not_a_member"},
			"no factor, twice":     {plan{refuse: "mfa_required"}, 403, "step_up_failed"},
			"session over, twice":  {plan{refuse: "session_expired"}, 403, "access_denied"},
			"an unknown refusal":   {plan{refuse: "<script>alert(1)</script>"}, 403, "access_denied"},
			"a code that was used": {plan{status: 400, body: `{"error":"invalid_grant"}`}, 500, "sign_in_failed"},
		} {
			a.realm.next(c.plan)
			got := b.open("/auth/sign-in?return_to=/notes")
			if got.StatusCode != c.status || got.Header.Get("Matura-Error") != c.code || strings.Contains(got.body, "script") {
				t.Errorf("%s: %s", name, got)
			}
			if b.session() != before {
				t.Errorf("%s: the earlier session changed", name)
			}
		}
		a.realm.next(plan{claims: map[string]any{"padding": strings.Repeat("x", 12000)}})
		big := a.browser()
		got := big.open("/auth/sign-in?return_to=/notes")
		if a.kit.o.Store != nil {
			got.wantBody(t, inAcme)
			return
		}
		got.want(t, 500, "session_too_large")
		for _, c := range got.Cookies() {
			if a.kit.names.isSession(c.Name) {
				t.Errorf("a part was set: %s", c.Name)
			}
		}
	})
}

func TestASecondRequestOfOneSignIn(t *testing.T) {
	a := newApp(t, nil)
	b := a.browser()
	a.realm.next(plan{refuse: "mfa_required", refusals: 1})
	b.open("/auth/sign-in?return_to=/notes&organisation=globex").wantBody(t, "ada@example.test in acme")
	if q := a.realm.lastOf(&a.realm.requests); q.Get("acr_values") != "2" || q.Get("matura_tenant") != "globex" {
		t.Errorf("the second request: %v", q)
	}
	a.realm.next(plan{refuse: "session_expired", refusals: 1})
	a.browser().open("/auth/sign-in?return_to=/notes&organisation=@choose").wantBody(t, inAcme)
	if q := a.realm.lastOf(&a.realm.requests); q.Has("acr_values") || q.Has("matura_tenant") {
		t.Errorf("the second request: %v", q)
	}
}

func TestLargeSessionsAreSplit(t *testing.T) {
	a := newApp(t, nil)
	b := a.browser()
	b.land(plan{life: ending, claims: map[string]any{"padding": strings.Repeat("x", 3000)}}).wantTo(t, "/notes")
	name := a.kit.names.session
	if b.cookie(name) != "" || len(b.cookie(name+".0")) != partLength || b.cookie(name+".1") == "" {
		t.Fatal("the session is not in two parts")
	}
	a.realm.next(plan{})
	b.get("/notes").wantBody(t, inAcme) // refreshed, and smaller
	if b.cookie(name) == "" || b.cookie(name+".0") != "" || b.cookie(name+".1") != "" {
		t.Error("the parts were not cleared")
	}
	b.get("/notes").wantBody(t, inAcme)
}

// S5
func TestReturnTo(t *testing.T) {
	a := newApp(t, func(o *Options) { o.AfterSignIn = "/?start" })
	for _, to := range []string{"//other.example", "https://other.example", "/\\other.example", "", "/a\nb"} {
		b := a.browser()
		a.realm.next(plan{})
		at := b.get(b.get("/auth/sign-in?return_to=" + url.QueryEscape(to)).to()).to()
		b.get(at).wantTo(t, "/?start")
	}
	b := a.browser()
	at := b.get(b.get("/auth/sign-in?return_to=/a//b").to()).to()
	b.get(at).wantTo(t, "/a//b")
	a.browser().get("/auth/sign-in?organisation=Not+one").want(t, 403, "not_a_member")
}

// S8
func TestRefresh(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{life: ending})
		before := b.session()
		got := b.get("/cached")
		if got.StatusCode != 200 {
			t.Fatalf("%s\n%s", got, a.errs())
		}
		if a.kit.o.Store == nil && (got.Header.Get("Cache-Control") != "no-store" || b.session() == before) {
			t.Errorf("the new session: Cache-Control %q", got.Header.Get("Cache-Control"))
		}
		if a.kit.o.Store != nil && b.session() != before {
			t.Error("with a store the cookie stays")
		}
		if got = b.get("/cached"); got.Header.Get("Cache-Control") != "public, max-age=60" {
			t.Errorf("without a cookie the handler decides: %q", got.Header.Get("Cache-Control"))
		}
		b.json("/auth/me").want(t, 200, "")
		if n := a.realm.count(&a.realm.refreshes); n != 1 {
			t.Errorf("%d refreshes", n)
		}
		if q := a.realm.lastOf(&a.realm.refreshes); q.Get("matura_tenant") != acme {
			t.Errorf("the refresh: %v", q)
		}
	})
}

// S9
func TestTwoRequestsRefreshOnce(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{life: ending, short: true, atRefresh: func(string) { time.Sleep(50 * time.Millisecond) }})
		tabs := make([]*tab, 8)
		var wg sync.WaitGroup
		for i := range tabs {
			tabs[i] = b.copied()
			wg.Go(func() { tabs[i].get("/notes").wantBody(t, inAcme) })
		}
		wg.Wait()
		if n := a.realm.count(&a.realm.refreshes); n != 1 {
			t.Errorf("%d refreshes, want 1", n)
		}
		if a.kit.locks.held != nil && len(a.kit.locks.held) != 0 {
			t.Error("a lock was left behind")
		}
	})
}

// Two sessions do not wait for each other.
func TestTwoSessionsRefreshAtOnce(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		one, two := a.signedIn(plan{life: ending}), a.signedIn(plan{life: ending})
		var came sync.WaitGroup
		came.Add(2)
		a.realm.next(plan{atRefresh: func(string) {
			came.Done()
			done := make(chan struct{})
			go func() { came.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("one refresh waits for the other")
			}
		}})
		var wg sync.WaitGroup
		for _, b := range []*tab{one, two} {
			wg.Go(func() { b.get("/notes").wantBody(t, inAcme) })
		}
		wg.Wait()
	})
}

// A browser that goes away does not lose the session with the answer.
func TestARefreshOutlivesItsRequest(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{life: ending})
		arrived, goOn := make(chan struct{}), make(chan struct{})
		a.realm.next(plan{atRefresh: func(string) { close(arrived); <-goOn }})
		ctx, cancel := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, "GET", a.URL+"/notes", nil)
		gone := make(chan struct{})
		go func() {
			defer close(gone)
			if res, err := (&http.Client{Jar: b.copied().jar}).Do(req); err == nil {
				res.Body.Close()
				t.Error("the request was not cancelled")
			}
		}()
		<-arrived
		cancel()
		<-gone
		close(goOn)
		b.get("/notes").wantBody(t, inAcme)
		if n := a.realm.count(&a.realm.refreshes); n != 1 {
			t.Errorf("%d refreshes", n)
		}
	})
}

// S10 and the table of §13.4
func TestRefusedRefreshes(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		stored := a.kit.o.Store != nil
		for code, status := range map[string]int{"not_a_member": 403, "app_not_enabled": 403, "tenant_suspended": 403,
			"tenant_pending_deletion": 403, "something new": 403} {
			want := code
			if code == "something new" {
				want = "access_denied"
			}
			b := a.signedIn(plan{life: ending, refuse: ""})
			before := b.session()
			a.realm.next(plan{refuse: code})
			b.get("/notes").want(t, status, want)
			b.json("/notes").want(t, status, want)
			if b.session() != before {
				t.Errorf("%s: the session changed", code)
			}
			a.realm.next(plan{})
			b.get("/notes").wantBody(t, inAcme)
		}

		b := a.signedIn(plan{life: ending})
		a.realm.next(plan{refuse: "mfa_required"})
		b.get("/notes?a=b").wantTo(t, "/auth/sign-in?organisation="+acme+"&return_to=%2Fnotes%3Fa%3Db&step_up=1")
		b.json("/notes").want(t, 401, "step_up_required")

		a.realm.next(plan{refuse: "session_expired"})
		b.copied().json("/notes").want(t, 401, "signed_out")
		b = a.signedIn(plan{life: ending})
		a.realm.next(plan{refuse: "session_expired"})
		b.get("/notes").wantTo(t, "/auth/sign-in?organisation="+acme+"&return_to=%2Fnotes")
		if b.session() != "" {
			t.Error("the cookie stayed")
		}

		// the realm is away
		b = a.signedIn(plan{life: ending})
		a.realm.next(plan{status: 502})
		b.get("/notes").wantBody(t, inAcme)
		a.realm.next(plan{status: 401, body: `{"error":"invalid_client"}`})
		b.get("/notes").wantBody(t, inAcme)
		b = a.signedIn(plan{life: -5 * time.Second})
		a.realm.next(plan{status: 502})
		got := b.get("/notes")
		got.want(t, 503, "unavailable")
		if got.Header.Get("Retry-After") != "5" || b.session() == "" {
			t.Errorf("%s: Retry-After %q", got, got.Header.Get("Retry-After"))
		}
		a.realm.next(plan{})
		b.get("/notes").wantBody(t, inAcme)

		// the answer is for somebody or something else
		for _, claims := range []map[string]any{{"sub": "another"}, {"tid": globex, "tenant": "globex"}, {"aud": "billing"}} {
			b = a.signedIn(plan{life: ending})
			a.realm.next(plan{claims: claims})
			b.get("/notes").wantTo(t, "/auth/sign-in?return_to=%2Fnotes")
			if b.session() != "" {
				t.Errorf("%v: the session goes on", claims)
			}
		}

		// spent
		b = a.signedIn(plan{life: ending})
		lost := plan{status: 400, body: `{"error":"invalid_grant","error_description":"Token is not active"}`}
		a.realm.next(lost)
		b.copied().json("/notes").want(t, 401, "signed_out")
		if stored {
			b.get("/notes").wantTo(t, "/auth/sign-in?return_to=%2Fnotes")
			return
		}
		n := a.realm.count(&a.realm.refreshes)
		got = b.json("/notes")
		got.want(t, 401, "signed_out")
		if len(got.Cookies()) != 0 {
			t.Error("a program's request cleared the cookies")
		}
		if a.realm.count(&a.realm.refreshes) != n {
			t.Error("a refresh token known to be spent was sent again")
		}
		b.get("/notes?a=b").wantTo(t, "/notes?a=b")
		if b.session() == "" || b.cookie(a.kit.names.retry) != "1" {
			t.Error("the first time the session stays, with the retry cookie")
		}
		b.get("/notes?a=b").wantTo(t, "/auth/sign-in?return_to=%2Fnotes%3Fa%3Db")
		if b.session() != "" {
			t.Error("the second time the session is cleared")
		}
	})
}

// S11, S12
func TestSwitch(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{})
		b.post("/auth/switch", url.Values{"organisation": {"globex"}, "return_to": {"/notes?x"}}, page).wantTo(t, "/notes?x")
		b.get("/notes").wantBody(t, "ada@example.test in globex")
		b.post("/auth/switch", url.Values{"organisation": {acme}}, data).wantBody(t, `{"organisation":{"id":"`+acme+`","slug":"acme"}}`)
		b.post("/auth/switch", url.Values{"organisation": {"globex"}, "return_to": {"//other.example"}}, page).wantTo(t, "/")

		before := b.session()
		for _, org := range []string{"initech", "Not one", ""} {
			b.post("/auth/switch", url.Values{"organisation": {org}}, page).want(t, 403, "not_a_member")
			b.post("/auth/switch", url.Values{"organisation": {org}}, data).want(t, 403, "not_a_member")
		}
		if b.session() != before {
			t.Error("a refused switch changed the session")
		}
		b.get("/notes").wantBody(t, "ada@example.test in globex")

		b.do("POST", "/auth/switch", nil, "Origin", a.URL, "Content-Type", "application/json").want(t, 403, "not_a_member")
		b.do("POST", "/auth/switch", url.Values{"organisation": {"acme"}}, "Origin", a.URL, "Content-Type", "text/plain").want(t, 403, "not_a_member")

		const choose = "/auth/sign-in?organisation=%40choose&return_to=%2Fnotes"
		b.post("/auth/switch", url.Values{"organisation": {"@choose"}, "return_to": {"/notes"}}, page).wantTo(t, choose)
		got := b.post("/auth/switch", url.Values{"organisation": {"@choose"}, "return_to": {"/notes"}}, data)
		var to struct{ Redirect string }
		if _ = json.Unmarshal([]byte(got.body), &to); to.Redirect != choose {
			t.Errorf("%s", got)
		}

		a.realm.next(plan{status: 503})
		b.post("/auth/switch", url.Values{"organisation": {"acme"}}, data).want(t, 503, "unavailable")
		a.realm.next(plan{refuse: "mfa_required"})
		b.post("/auth/switch", url.Values{"organisation": {"acme"}, "return_to": {"/notes"}}, page).
			wantTo(t, "/auth/sign-in?organisation=acme&return_to=%2Fnotes&step_up=1")
		got = b.post("/auth/switch", url.Values{"organisation": {"acme"}}, data)
		got.want(t, 401, "step_up_required")
		if !strings.Contains(got.body, "step_up=1") {
			t.Errorf("%s", got)
		}
		b.get("/notes").wantBody(t, "ada@example.test in globex")
		a.realm.next(plan{refuse: "session_expired"})
		b.post("/auth/switch", url.Values{"organisation": {"acme"}}, page).wantTo(t, "/auth/sign-in?organisation=acme&return_to=%2F")
		a.browser().post("/auth/switch", url.Values{"organisation": {"acme"}}, data).want(t, 401, "signed_out")
	})
}

// Another tab's request with the cookie from before a switch does not run in the new organisation.
func TestAnOldCookieAfterASwitch(t *testing.T) {
	a := newApp(t, nil)
	b := a.signedIn(plan{life: ending})
	old := b.copied()
	b.post("/auth/switch", url.Values{"organisation": {"globex"}}, page).wantTo(t, "/")
	old.json("/notes").want(t, 401, "signed_out")
	old.get("/notes").wantTo(t, "/notes") // by now a real browser has the new cookie
	b.post("/auth/switch", url.Values{"organisation": {"acme"}}, page).wantTo(t, "/")
	old.json("/notes").wantBody(t, inAcme)
	if a.realm.spentTwice() {
		t.Error("a refresh token was used twice")
	}
}

// S13
func TestStepUp(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{})
		b.get("/secret?x").wantTo(t, "/auth/sign-in?organisation="+acme+"&return_to=%2Fsecret%3Fx&step_up=1")
		b.json("/secret").want(t, 401, "step_up_required")
		b.get("/both").want(t, 403, "forbidden") // the permission first: a second factor would not help
		b.open("/secret").wantBody(t, inAcme)
		if q := a.realm.lastOf(&a.realm.requests); q.Get("acr_values") != "2" || q.Get("matura_tenant") != acme {
			t.Errorf("the request: %v", q)
		}
		a.realm.next(plan{claims: map[string]any{"acr": "1"}})
		a.browser().open("/auth/sign-in?step_up=1").want(t, 403, "step_up_failed")
	})
}

// S14
func TestSignOut(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{life: ending})
		b.get("/notes").wantBody(t, inAcme)
		old := b.copied()
		b.post("/auth/sign-out", nil, page).wantTo(t, "/")
		if form := a.realm.lastOf(&a.realm.logouts); !strings.HasPrefix(form.Get("refresh_token"), "refresh-token-") || form.Get("client_id") != "notes" {
			t.Errorf("the realm's logout: %v", form)
		}
		if b.session() != "" {
			t.Error("the cookie stayed")
		}
		b.get("/notes").wantTo(t, "/auth/sign-in?return_to=%2Fnotes")
		if a.kit.o.Store != nil {
			old.json("/notes").want(t, 401, "signed_out")
		}
		b.post("/auth/sign-out", nil, data).wantBody(t, `{"redirect":"/"}`)

		// the newest session is ended, whatever cookie comes
		b = a.signedIn(plan{life: ending})
		old = b.copied()
		b.get("/notes").wantBody(t, inAcme)
		n := a.realm.count(&a.realm.refreshes)
		old.copied().post("/auth/sign-out", nil, page).wantTo(t, "/")
		old.json("/notes").want(t, 401, "signed_out")
		if got := a.realm.count(&a.realm.refreshes); got != n || a.realm.spentTwice() {
			t.Error("a sign-out refreshed, or its session was refreshed after it")
		}

		b = a.signedIn(plan{})
		a.realm.next(plan{noLogout: true})
		got := b.post("/auth/sign-out", nil, page)
		got.wantTo(t, a.realm.issuer+"/logout?client_id=notes&post_logout_redirect_uri="+url.QueryEscape(a.URL+"/"))
		if b.session() != "" {
			t.Error("the cookie stayed")
		}
	})
}

// A token found spent cannot end the person's session from here, so the browser goes to the realm for it.
func TestSignOutWithASpentToken(t *testing.T) {
	a := newApp(t, nil)
	b := a.signedIn(plan{life: ending})
	a.realm.next(plan{status: 400, body: `{"error":"invalid_grant"}`, noLogout: true})
	b.json("/notes").want(t, 401, "signed_out")
	if to := b.post("/auth/sign-out", nil, page).to(); !strings.HasPrefix(to, a.realm.issuer+"/logout?client_id=notes&") {
		t.Errorf("sign-out goes to %s", to)
	}
}

func TestSignOutOfTheAppOnly(t *testing.T) {
	a := newApp(t, func(o *Options) { o.SignOut, o.AfterSignOut = SignOutApp, "/bye" })
	a.signedIn(plan{}).post("/auth/sign-out", nil, page).wantTo(t, "/bye")
	if form := a.realm.lastOf(&a.realm.revoked); !strings.HasPrefix(form.Get("token"), "refresh-token-") || a.realm.count(&a.realm.logouts) != 0 {
		t.Errorf("revoked %v, %d logouts", form, a.realm.count(&a.realm.logouts))
	}
}

// S15, on the app's own routes too
func TestCrossSite(t *testing.T) {
	a := newApp(t, nil)
	b := a.signedIn(plan{})
	before := b.session()
	for _, path := range []string{"/auth/sign-out", "/auth/switch", "/notes"} {
		for _, headers := range [][]string{{"Origin", "https://other.example"}, {}, {"Origin", "null"}, {"Sec-Fetch-Site", "cross-site"}} {
			for _, as := range [][]string{page, data} {
				b.do("POST", path, url.Values{"organisation": {"globex"}}, append(headers, as...)...).want(t, 403, "cross_site")
			}
		}
	}
	for _, method := range []string{"PUT", "DELETE", "PATCH"} {
		b.do(method, "/notes", nil).want(t, 403, "cross_site")
	}
	if b.session() != before || a.realm.count(&a.realm.logouts)+a.realm.count(&a.realm.refreshes) != 0 {
		t.Error("something changed")
	}
	b.post("/notes", nil, page).wantBody(t, inAcme)
	b.do("POST", "/notes", nil, "Sec-Fetch-Site", "same-origin").wantBody(t, inAcme)
	b.do("OPTIONS", "/notes", nil).wantBody(t, inAcme)
	a.browser().post("/notes", nil, page).want(t, 401, "signed_out") // no redirect: the form's contents would be lost
}

// S16
func TestAChangedCookie(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		none := a.browser().json("/notes")
		for name, change := range map[string]func(string) string{
			"a character": func(s string) string {
				c := byte('A')
				if s[30] == c {
					c = 'B'
				}
				return s[:30] + string(c) + s[31:]
			},
			"cut":      func(s string) string { return s[:len(s)-9] },
			"nonsense": func(string) string { return "x" },
			"too long": func(s string) string { return s + strings.Repeat("A", 12001) },
		} {
			b := a.signedIn(plan{})
			b.set(a.kit.names.session, change(b.session()))
			got := b.json("/notes")
			if got.StatusCode != 401 || got.body != none.body || b.session() != "" {
				t.Errorf("%s: %s, cookie %q", name, got, b.session())
			}
		}
	})
}

// S17
func TestRotatedSecrets(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		b := a.signedIn(plan{life: ending})
		next := []byte("another secret of 32 bytes or more")
		use := func(secrets ...[]byte) { // no request is running
			var err error
			if a.kit.keys, a.kit.pendingKeys, err = deriveKeys(secrets); err != nil {
				t.Fatal(err)
			}
		}
		use(next, testSecret)
		b.get("/notes").wantBody(t, inAcme)
		use(next)
		b.get("/notes").wantBody(t, inAcme)
		use(testSecret)
		b.json("/notes").want(t, 401, "signed_out")
	})
}

func TestASessionEnds(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		var mu sync.Mutex
		late := time.Duration(0)
		a.kit.o.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return time.Now().Add(late) }
		b := a.signedIn(plan{life: 24 * time.Hour, claims: map[string]any{}})
		mu.Lock()
		late = 12 * time.Hour
		mu.Unlock()
		b.json("/notes").want(t, 401, "signed_out")
	})
}

// S18, and perms_ref
func TestPermissions(t *testing.T) {
	a := newApp(t, nil)
	b := a.signedIn(plan{})
	got := b.json("/admin")
	got.want(t, 403, "forbidden")
	if !strings.Contains(got.body, `"permission":"note.write"`) {
		t.Errorf("%s", got)
	}
	got = b.get("/admin")
	got.want(t, 403, "forbidden")
	if !strings.Contains(got.body, errorTexts["forbidden"].text) {
		t.Errorf("%s", got)
	}
	a.signedIn(plan{claims: map[string]any{"perms": []string{"*"}}}).get("/admin").wantBody(t, inAcme)

	many := plan{claims: map[string]any{"perms_ref": "roles", "perms": nil}}
	b = a.signedIn(many)
	b.get("/notes").wantBody(t, inAcme)
	b.json("/admin").want(t, 500, "permissions_not_expanded")
	b.json("/auth/me?permission=x").want(t, 500, "permissions_not_expanded")
	if me := b.json("/auth/me"); !strings.Contains(me.body, `"permissions_ref":true`) || strings.Contains(me.body, `"permissions":`) {
		t.Errorf("%s", me)
	}

	var broken error
	a = newApp(t, func(o *Options) {
		o.RolePermissions = func(_ context.Context, roles []string) ([]string, error) {
			return []string{"note.read", "note.write"}, broken
		}
	})
	b = a.signedIn(many)
	b.json("/admin").wantBody(t, inAcme)
	if me := b.json("/auth/me?permission=note.write&permission=x"); !strings.Contains(me.body, `"permissions_ref":true`) ||
		!strings.Contains(me.body, `"allowed":{"note.write":true,"x":false}`) {
		t.Errorf("%s", me)
	}
	broken = errors.New("no database")
	b.json("/notes").want(t, 503, "unavailable")
}

// S19
func TestBearer(t *testing.T) {
	a := newApp(t, nil)
	b := a.browser()
	token := func(o maturatest.TokenOptions) string {
		s, err := a.realm.tokens.Token(o)
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + s
	}
	good := token(maturatest.TokenOptions{TenantID: acme, Tenant: "acme", Email: "ada@example.test", Perms: []string{"note.read"}})
	b.do("GET", "/api/notes", nil, "Authorization", good).wantBody(t, inAcme)
	b.do("POST", "/api/notes", nil, "Authorization", good).wantBody(t, inAcme) // no cookie, so no cross-site rule
	b.do("GET", "/api/notes", nil, "Authorization", token(maturatest.TokenOptions{TenantID: acme})).want(t, 403, "forbidden")
	b.do("GET", "/api/notes", nil, "Authorization", token(maturatest.TokenOptions{Perms: []string{"*"}})).want(t, 403, "no_organisation")
	b.do("GET", "/api/secret", nil, append([]string{"Authorization", good}, page...)...).want(t, 401, "step_up_required")
	b.do("GET", "/notes", nil, "Authorization", good).want(t, 401, "signed_out")
	in := a.signedIn(plan{})
	for _, h := range []string{"Bearer x", "bearer", "Bearer ", token(maturatest.TokenOptions{TenantID: acme, Audience: "billing"}),
		token(maturatest.TokenOptions{TenantID: acme, TTL: -time.Hour})} {
		got := in.do("GET", "/api/notes", nil, append([]string{"Authorization", h}, page...)...)
		got.want(t, 401, "invalid_token")
		if !strings.HasPrefix(got.Header.Get("WWW-Authenticate"), "Bearer ") {
			t.Errorf("%s", got)
		}
	}
	in.get("/api/notes").wantBody(t, inAcme)
	in.do("POST", "/api/notes", nil).want(t, 403, "cross_site")
}

func TestInternalIssuer(t *testing.T) {
	f := newRealm(t)
	f.setIssuer("https://id.example.com/realms/matura")
	a := newAppAt(t, f, func(o *Options) { o.InternalIssuer = f.URL + "/realms/matura/"; o.Issuer += "/" })
	b := a.browser()
	inside := func(address string) string {
		return strings.Replace(address, "https://id.example.com", f.URL, 1)
	}
	at := b.get("/auth/sign-in?return_to=/notes").to()
	if !strings.HasPrefix(at, "https://id.example.com/realms/matura/auth?") {
		t.Fatalf("the browser is sent to %s", at)
	}
	b.get(b.get(inside(at)).to()).wantTo(t, "/notes")
	b.get("/notes").wantBody(t, inAcme)
	f.next(plan{noLogout: true})
	if to := b.post("/auth/sign-out", nil, page).to(); !strings.HasPrefix(to, "https://id.example.com/realms/matura/logout?") {
		t.Errorf("the browser is sent to %s", to)
	}
}

func TestTheRealmStartsAfterTheApp(t *testing.T) {
	f := newRealm(t)
	var mu sync.Mutex
	down := true
	was := f.Config.Handler
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		off := down
		mu.Unlock()
		if off {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		was.ServeHTTP(w, r)
	})
	a := newAppAt(t, f, nil)
	b := a.browser()
	b.get("/auth/sign-in").want(t, 503, "unavailable")
	b.do("GET", "/api/notes", nil, "Authorization", "Bearer a.b.c").want(t, 503, "unavailable")
	mu.Lock()
	down = false
	mu.Unlock()
	b.open("/notes").wantBody(t, inAcme)
	// another issuer's discovery is not taken
	k, _ := New(Options{Issuer: "https://id.example.com/realms/matura", InternalIssuer: f.issuer, ClientID: "notes", AppURL: "http://localhost",
		SessionSecrets: [][]byte{testSecret}})
	if _, err := k.findRealm(t.Context()); err == nil {
		t.Error("discovery of another issuer was accepted")
	}
}

func logoutToken(t *testing.T, a *testApp, sid string, change map[string]any) url.Values {
	claims := map[string]any{"iss": a.realm.issuer, "aud": "notes", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
		"typ": "Logout", "sid": sid, "events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}}}
	for k, v := range change {
		claims[k] = v
	}
	s, err := a.realm.tokens.Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{"logout_token": {s}}
}

func TestBackchannelLogout(t *testing.T) {
	newApp(t, nil).browser().do("POST", "/auth/backchannel-logout", url.Values{}).want(t, 404, "not_found")

	a := newApp(t, withStore)
	b := a.signedIn(plan{claims: map[string]any{"sid": "one"}})
	other := a.signedIn(plan{claims: map[string]any{"sid": "two"}})
	send := func(form url.Values) answer { return a.browser().do("POST", "/auth/backchannel-logout", form) }
	send(url.Values{}).want(t, 400, "invalid_token")
	send(logoutToken(t, a, "one", map[string]any{"aud": "billing"})).want(t, 400, "invalid_token")
	send(logoutToken(t, a, "", nil)).want(t, 400, "invalid_token")
	b.get("/notes").wantBody(t, inAcme)
	send(logoutToken(t, a, "one", nil)).want(t, 200, "")
	b.json("/notes").want(t, 401, "signed_out")
	other.get("/notes").wantBody(t, inAcme)

	form := logoutToken(t, a, "two", nil)
	a.browser().do("POST", "/auth/backchannel-logout", form, "Content-Type", "text/plain").want(t, 400, "invalid_token")
	away := newApp(t, func(o *Options) { withStore(o); o.InternalIssuer = "http://127.0.0.1:1" })
	got := away.browser().do("POST", "/auth/backchannel-logout", form)
	got.want(t, 503, "unavailable")
	if got.Header.Get("Retry-After") != "5" {
		t.Error("no Retry-After")
	}

	// a refresh that is under way does not bring the session back
	b = a.signedIn(plan{life: ending, claims: map[string]any{"sid": "three"}})
	a.realm.next(plan{atRefresh: func(string) { send(logoutToken(t, a, "three", nil)).want(t, 200, "") }})
	b.json("/notes").want(t, 401, "signed_out")
	a.realm.next(plan{})
	b.json("/notes").want(t, 401, "signed_out")
}

func TestRevocations(t *testing.T) {
	revoked := matura.NewRevocations()
	a := newApp(t, func(o *Options) { o.Revocations = revoked })
	b := a.signedIn(plan{})
	b.get("/notes").wantBody(t, inAcme)
	n := a.realm.count(&a.realm.refreshes)
	// tokens of up to 5 seconds later are covered, so one from a refresh now is refused too
	revoked.Add(matura.Revocation{ID: "1", UserID: person, NotBefore: time.Now()})
	b.json("/notes").want(t, 401, "signed_out")
	if a.realm.count(&a.realm.refreshes) != n+1 || b.session() != "" {
		t.Error("a refused token is refreshed once, then signed out")
	}
	// an outage does not let a revoked token through, although it has not expired
	b = a.signedIn(plan{claims: map[string]any{"iat": time.Now().Add(10 * time.Second).Unix()}})
	revoked.Add(matura.Revocation{ID: "2", UserID: person, NotBefore: time.Now().Add(20 * time.Second)})
	a.realm.next(plan{status: 502})
	b.json("/notes").want(t, 503, "unavailable")
}

func TestEverySignInIsANewSession(t *testing.T) {
	both(t, func(t *testing.T, a *testApp) {
		id := func(b *tab) string {
			r := httptest.NewRequest("GET", "/", nil)
			r.AddCookie(&http.Cookie{Name: a.kit.names.session, Value: b.session()})
			s, err := a.kit.load(t.Context(), r)
			if err != nil || s == nil {
				return ""
			}
			return s.ID
		}
		b := a.signedIn(plan{})
		before := b.copied()
		first := id(b)
		b.land(plan{}).wantTo(t, "/notes")
		if second := id(b); first == "" || second == "" || first == second {
			t.Errorf("session ids %q, then %q", first, second)
		}
		if a.kit.o.Store != nil {
			before.json("/notes").want(t, 401, "signed_out")
		}
	})
}

// brokenStore fails once it is told to.
type brokenStore struct {
	Store
	fail bool
}

func (s *brokenStore) Get(ctx context.Context, id string) ([]byte, error) {
	if s.fail {
		return nil, errors.New("no database")
	}
	return s.Store.Get(ctx, id)
}

func TestTheStoreIsAway(t *testing.T) {
	store := &brokenStore{Store: NewMemoryStore()}
	a := newApp(t, func(o *Options) { o.Store = store })
	b := a.signedIn(plan{})
	store.fail = true
	b.get("/notes").want(t, 503, "unavailable")
	b.post("/auth/switch", url.Values{"organisation": {"globex"}}, data).want(t, 503, "unavailable")
	if b.session() == "" {
		t.Fatal("the session was cleared")
	}
	store.fail = false
	b.get("/notes").wantBody(t, inAcme)
	store.fail = true
	if to := b.post("/auth/sign-out", nil, page).to(); !strings.HasPrefix(to, a.realm.issuer+"/logout?") || b.session() != "" {
		t.Errorf("sign-out goes to %s", to)
	}
	if !strings.Contains(a.errs(), "no database") {
		t.Error("nothing was reported")
	}
}

func TestMemoryStoreForgets(t *testing.T) {
	m := NewMemoryStore()
	ctx := t.Context()
	_ = m.Set(ctx, "a", "", []byte("x"), -time.Second)
	if v, _ := m.Get(ctx, "a"); v != nil {
		t.Error("a session outlived its time")
	}
	_ = m.Set(ctx, "b", "", []byte("x"), time.Minute)
	_ = m.DeleteBySID(ctx, "")
	if v, _ := m.Get(ctx, "b"); v == nil {
		t.Error("an empty sid deleted sessions")
	}
	unlock, _ := m.Lock(ctx, "b")
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := m.Lock(short, "b"); err == nil {
		t.Error("a lock was given twice")
	}
	unlock()
	unlock() // harmless
	if again, err := m.Lock(ctx, "b"); err != nil {
		t.Error(err)
	} else {
		again()
	}
}

func TestKeptResultsAreBounded(t *testing.T) {
	a := newApp(t, nil)
	for i := range recentMax + 50 {
		a.kit.keep(fmt.Sprint(i), nil, spent)
	}
	if n := len(a.kit.recent); n != recentMax {
		t.Errorf("%d results kept", n)
	}
	if _, ok := a.kit.kept(fmt.Sprint(recentMax + 49)); !ok {
		t.Error("the newest was dropped")
	}
}

func TestOrganisations(t *testing.T) {
	a := newApp(t, nil)
	b := a.signedIn(plan{})
	b.json("/auth/organisations").wantBody(t, `{"organisations":[`+
		`{"current":true,"id":"`+acme+`","name":"Acme","reason":null,"requires_mfa":false,"selectable":true,"slug":"acme"},`+
		`{"current":false,"id":"`+globex+`","name":"Globex","reason":"suspended","requires_mfa":true,"selectable":false,"slug":"globex"}]}`)
	a.browser().json("/auth/organisations").want(t, 401, "signed_out")
	a = newApp(t, func(o *Options) { o.MaturaURL = "" })
	b = a.signedIn(plan{})
	b.json("/auth/organisations").want(t, 404, "not_found")
	if me := b.json("/auth/me"); !strings.Contains(me.body, `"portal_url":null`) {
		t.Errorf("%s", me)
	}
	if _, err := (&Session{kit: a.kit}).Organisations(t.Context()); !errors.Is(err, ErrNoMaturaURL) {
		t.Error(err)
	}
}

func TestErrorPage(t *testing.T) {
	a := newApp(t, nil)
	got := a.browser().get("/auth/callback?state=<b>&error_description=<i>")
	for _, want := range []string{errorTexts["state"].text, `href="/auth/sign-in?organisation=@choose"`, `href="/auth/sign-in"`} {
		if !strings.Contains(got.body, want) {
			t.Errorf("the page lacks %s: %s", want, got.body)
		}
	}
	if strings.Contains(got.body, "<b>") || strings.Contains(got.body, "<i>") || got.Header.Get("Cache-Control") != "no-store" ||
		!strings.Contains(got.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("%s %v", got, got.Header)
	}
	a.realm.next(plan{org: "-"})
	if got = a.browser().open("/notes"); !strings.Contains(got.body, a.realm.URL+"/portal/") {
		t.Errorf("no way to the portal: %s", got)
	}
	a = newApp(t, func(o *Options) {
		o.ErrorPage = func(w http.ResponseWriter, _ *http.Request, p ErrorPage) {
			w.WriteHeader(p.Status)
			fmt.Fprintf(w, "ours: %s", p.Code)
		}
	})
	got = a.browser().get("/auth/callback")
	got.want(t, 400, "state")
	if got.body != "ours: state" {
		t.Errorf("%s", got)
	}
}

func TestAnErrorPageKeepsItsStatus(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter){
		"none":    func(w http.ResponseWriter) { fmt.Fprint(w, "ours") },
		"200":     func(w http.ResponseWriter) { w.WriteHeader(200); fmt.Fprint(w, "ours") },
		"no body": func(http.ResponseWriter) {},
		"flushed": func(w http.ResponseWriter) { w.(http.Flusher).Flush(); fmt.Fprint(w, "ours") },
		"its own": func(w http.ResponseWriter) { w.WriteHeader(418) },
	} {
		a := newApp(t, func(o *Options) {
			o.ErrorPage = func(w http.ResponseWriter, _ *http.Request, _ ErrorPage) { write(w) }
		})
		want := 400
		if name == "its own" {
			want = 418
		}
		got := a.browser().get("/auth/callback")
		got.want(t, want, "state")
		if got.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s may be cached", name)
		}
	}
}

func TestDefaultPorts(t *testing.T) {
	for given, sent := range map[string]string{"https://Notes.example.com:443": "https://notes.example.com",
		"http://localhost:80": "http://localhost", "https://notes.example.com:80": "https://notes.example.com:80"} {
		k, err := New(Options{Issuer: "https://id.example.com/r", ClientID: "notes", AppURL: given, SessionSecrets: [][]byte{testSecret}})
		if err != nil {
			t.Fatal(err)
		}
		if !sameSite(k.browserOrigin, http.Header{"Origin": {sent}}) {
			t.Errorf("%s does not accept %s", given, sent)
		}
	}
}

func TestOtherAddresses(t *testing.T) {
	a := newApp(t, nil)
	a.browser().get("/auth/other").want(t, 404, "not_found")
	got := a.browser().get("/auth/sign-out")
	got.want(t, 405, "method_not_allowed")
	if got.Header.Get("Allow") != "POST" {
		t.Error("no Allow")
	}
}

func TestSettings(t *testing.T) {
	good := func() Options {
		return Options{Issuer: "https://id.example.com/realms/matura/", ClientID: "notes", AppURL: "https://notes.example.com",
			SessionSecrets: [][]byte{testSecret}}
	}
	if k, err := New(good()); err != nil || k.o.Issuer != "https://id.example.com/realms/matura" || k.Prefix() != "/auth" {
		t.Fatal(k, err)
	}
	for name, change := range map[string]func(*Options){
		"Issuer":               func(o *Options) { o.Issuer = "" },
		"Issuer (http)":        func(o *Options) { o.Issuer = "http://id.example.com/realms/matura" },
		"Issuer (no address)":  func(o *Options) { o.Issuer = "id.example.com" },
		"ClientID":             func(o *Options) { o.ClientID = "" },
		"AppURL":               func(o *Options) { o.AppURL = "" },
		"AppURL (http)":        func(o *Options) { o.AppURL = "http://notes.example.com" },
		"AppURL (path)":        func(o *Options) { o.AppURL = "https://notes.example.com/app" },
		"SessionSecrets":       func(o *Options) { o.SessionSecrets = nil },
		"SessionSecrets (one)": func(o *Options) { o.SessionSecrets = append(o.SessionSecrets, testSecret[:31]) },
		"InternalIssuer":       func(o *Options) { o.InternalIssuer = "keycloak:8080" },
		"PortalURL":            func(o *Options) { o.PortalURL = "javascript:alert(1)" },
		"Prefix":               func(o *Options) { o.Prefix = "auth" },
		"Prefix (outside)":     func(o *Options) { o.Prefix = "//other.example" },
		"AfterSignIn":          func(o *Options) { o.AfterSignIn = "https://other.example" },
		"AfterSignIn (out)":    func(o *Options) { o.AfterSignOut = "//other.example" },
		"SignOut":              func(o *Options) { o.SignOut = "all" },
	} {
		o := good()
		change(&o)
		setting, _, _ := strings.Cut(name, " ")
		if _, err := New(o); err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("%s: %v", name, err)
		}
	}

	for _, name := range []string{"MATURA_ISSUER_INTERNAL", "MATURA_CLIENT_ID", "MATURA_CLIENT_SECRET", "MATURA_URL", "MATURA_PORTAL_URL"} {
		t.Setenv(name, "")
	}
	t.Setenv("MATURA_ISSUER", "http://localhost:6002/realms/matura")
	t.Setenv("MATURA_AUDIENCE", "notes")
	t.Setenv("MATURA_APP_URL", "http://localhost:8000")
	t.Setenv("MATURA_URL", "http://maturad:8080")
	t.Setenv("MATURA_SESSION_SECRET", "rHcfLTUXMznoXI0Rh3z8mbHJA8pLLFsU59z5Cf0wCrA=")
	k, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if k.o.ClientID != "notes" || k.o.PortalURL != "http://maturad:8080/portal/" || k.names.session != "matura_8000" {
		t.Errorf("%+v", k.names)
	}
	for _, secret := range []string{"", "short", "not base64 at all, but quite long enough"} {
		t.Setenv("MATURA_SESSION_SECRET", secret)
		if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MATURA_SESSION_SECRET") ||
			secret != "" && strings.Contains(err.Error(), secret) {
			t.Errorf("secret %q: %v", secret, err)
		}
	}
}

func TestNothingPrintsAToken(t *testing.T) {
	s := &Session{Principal: &matura.Principal{UserID: "u", TenantID: "o"}, AccessToken: "the-token"}
	j, _ := json.Marshal(s)
	k, _ := New(Options{Issuer: "http://localhost/r", ClientID: "notes", ClientSecret: "the-token", AppURL: "http://localhost",
		SessionSecrets: [][]byte{testSecret}})
	for _, text := range []string{fmt.Sprint(s), fmt.Sprintf("%+v", *s), fmt.Sprintf("%#v", s), string(j), fmt.Sprintf("%v %+v %#v", k, k, k)} {
		if strings.Contains(text, "the-token") {
			t.Error(text)
		}
	}
	if s.String() != "user u in organisation o" {
		t.Error(s.String())
	}
	a := newApp(t, nil)
	b := a.signedIn(plan{life: ending})
	a.realm.next(plan{status: 400, body: `{"error":"invalid_grant","error_description":"refresh-token-3 is not active"}`})
	b.json("/notes")
	if said := a.errs(); !strings.Contains(said, "invalid_grant") || strings.Contains(said, "refresh-token") {
		t.Errorf("reported: %q", said)
	}
}

func TestSessionFromWithoutRequire(t *testing.T) {
	if s := SessionFrom(t.Context()); s != nil {
		t.Error(s)
	}
}
