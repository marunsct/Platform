// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	matura "github.com/marunsct/Platform/sdk/go"
)

// cacheWorld is what scripts/e2e_sdk_cache.py made on a real maturad: an app with a valkey service, two tenants in
// the shared mode and two with a user of their own.
type cacheWorld struct {
	URL      string            `json:"url"`
	App      string            `json:"app"`
	ClientID string            `json:"client_id"`
	Secret   string            `json:"secret"`
	Shared   []string          `json:"shared"`
	Tenant   []string          `json:"tenant"`
	Operator map[string]string `json:"operator"`
	Control  string            `json:"control"`
}

// valkey is the little of a Valkey client these checks need; the SDK works with any.
type valkey struct {
	c net.Conn
	r *bufio.Reader
}

func (v *valkey) read() (any, error) {
	line, err := v.r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	kind, rest := line[0], strings.TrimSuffix(line[1:], "\r\n")
	switch kind {
	case '+':
		return rest, nil
	case '-':
		return nil, errors.New(rest)
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 || kind == ':' {
		return n, err
	}
	if kind == '$' {
		b := make([]byte, n+2)
		_, err := io.ReadFull(v.r, b)
		return string(b[:n]), err
	}
	out := make([]any, n)
	for i := range out {
		if out[i], err = v.read(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (v *valkey) do(args ...string) (any, error) {
	_ = v.c.SetDeadline(time.Now().Add(5 * time.Second))
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := io.WriteString(v.c, b.String()); err != nil {
		return nil, err
	}
	return v.read()
}

// connectCache logs in as an app does: with the current login, asking again when the server refuses it.
func connectCache(ctx context.Context, t *testing.T, keys *matura.TenantKeys, tenant string) (*valkey, error) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		s, err := keys.For(ctx, tenant)
		if err != nil {
			return nil, err
		}
		c, err := net.Dial("tcp", net.JoinHostPort(s.Credentials.Host, strconv.Itoa(s.Credentials.Port)))
		if err != nil {
			return nil, err
		}
		v := &valkey{c: c, r: bufio.NewReader(c)}
		user, password, err := keys.Login(tenant)(ctx)
		if err == nil {
			_, err = v.do("AUTH", user, password)
		}
		if err == nil {
			t.Cleanup(func() { c.Close() })
			return v, nil
		}
		c.Close()
		if !strings.HasPrefix(err.Error(), "WRONGPASS") || attempt == 3 {
			return nil, err
		}
		keys.Expire(tenant, password)
		time.Sleep(200 * time.Millisecond)
	}
}

// TestRealCache runs only under scripts/e2e-routing.sh: TenantKeys against the real bindings API and the users the
// Valkey driver made.
func TestRealCache(t *testing.T) {
	raw := os.Getenv("MATURA_CACHE_E2E")
	if raw == "" {
		t.Skip("MATURA_CACHE_E2E is not set; run scripts/e2e-routing.sh")
	}
	var w cacheWorld
	if err := json.Unmarshal([]byte(raw), &w); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	// credentials trusted for an hour: only a refused login or an invalidation makes the helper ask again
	keys := matura.NewTenantKeys(matura.NewClient(w.URL, w.ClientID, w.Secret), w.App, "cache",
		&matura.TenantKeysOptions{MaxAge: time.Hour})
	tenants := append(append([]string{}, w.Shared...), w.Tenant...)
	connect := func(tid string) (*valkey, matura.KeySpace) {
		t.Helper()
		v, err := connectCache(ctx, t, keys, tid)
		if err != nil {
			t.Fatalf("connect %s: %v", tid, err)
		}
		s, err := keys.For(ctx, tid)
		if err != nil {
			t.Fatal(err)
		}
		return v, s
	}
	must := func(v *valkey, args ...string) any {
		t.Helper()
		got, err := v.do(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return got
	}
	refused := func(v *valkey, args ...string) {
		t.Helper()
		if got, err := v.do(args...); err == nil || !strings.HasPrefix(err.Error(), "NOPERM") {
			t.Fatalf("CROSSED: %v answered %v %v", args, got, err)
		}
	}
	conns, spaces := map[string]*valkey{}, map[string]matura.KeySpace{}
	for _, tid := range tenants {
		conns[tid], spaces[tid] = connect(tid)
		must(conns[tid], "SET", spaces[tid].Key("greeting"), "of "+tid)
	}
	for _, tid := range tenants {
		if got := must(conns[tid], "GET", spaces[tid].Key("greeting")); got != "of "+tid {
			t.Fatalf("CROSSED: %s read %v", tid, got)
		}
	}
	for _, attacker := range w.Tenant {
		for _, victim := range tenants {
			if victim == attacker {
				continue
			}
			v, theirs := conns[attacker], spaces[victim]
			refused(v, "GET", theirs.Key("greeting"))
			refused(v, "SET", theirs.Key("greeting"), "forged")
			refused(v, "PUBLISH", theirs.Channel("events"), "forged")
			refused(v, "SUBSCRIBE", theirs.Channel("events"))
			refused(v, "PSUBSCRIBE", theirs.Prefix()+"*")
		}
	}
	for _, victim := range w.Tenant {
		refused(conns[w.Shared[0]], "GET", spaces[victim].Key("greeting"))
	}

	// publish and subscribe on the channel of the same name
	listeners := map[string]*valkey{}
	for _, tid := range tenants {
		l, s := connect(tid)
		must(l, "SUBSCRIBE", s.Channel("events"))
		listeners[tid] = l
		if s.Credentials.Mode == "tenant" {
			p, _ := connect(tid)
			pattern, err := s.Pattern()
			if err != nil {
				t.Fatal(err)
			}
			must(p, "PSUBSCRIBE", pattern)
			listeners["pattern "+tid] = p
		}
	}
	for _, tid := range tenants {
		must(conns[tid], "PUBLISH", spaces[tid].Channel("events"), "from "+tid)
	}
	for who, l := range listeners {
		tid := strings.TrimPrefix(who, "pattern ")
		_ = l.c.SetDeadline(time.Now().Add(5 * time.Second))
		got, err := l.read()
		if err != nil || !strings.Contains(fmt.Sprint(got), "from "+tid) {
			t.Fatalf("%s heard %v %v", who, got, err)
		}
		_ = l.c.SetDeadline(time.Now().Add(500 * time.Millisecond))
		if more, err := l.read(); err == nil {
			t.Fatalf("CROSSED: %s also heard %v", who, more)
		}
	}

	act := func(tid, action string) {
		t.Helper()
		routingWorld{URL: w.URL, Operator: w.Operator}.act(t, tid, action)
	}
	for _, tid := range []string{w.Shared[0], w.Tenant[0]} {
		held := conns[tid]
		act(tid, "suspend")
		keys.Invalidate(tid)
		if _, err := keys.For(ctx, tid); !errors.Is(err, matura.ErrTenantSuspended) {
			t.Fatalf("a suspended tenant: %v", err)
		}
		if spaces[tid].Credentials.Mode == "tenant" {
			until := time.Now().Add(time.Minute)
			for {
				if _, err := held.do("PING"); err != nil {
					break
				}
				if time.Now().After(until) {
					t.Fatal("a suspended tenant's connection stays open")
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		act(tid, "resume")
		keys.Invalidate(tid)
		until := time.Now().Add(time.Minute)
		for {
			v, err := connectCache(ctx, t, keys, tid)
			if err == nil {
				if got := must(v, "GET", spaces[tid].Key("greeting")); got != "of "+tid {
					t.Fatalf("after resume: %v", got)
				}
				conns[tid] = v
				break
			}
			if !errors.Is(err, matura.ErrTenantNotReady) && !errors.Is(err, matura.ErrTenantSuspended) {
				t.Fatalf("after resume: %v", err)
			}
			if time.Now().After(until) {
				t.Fatal("the tenant did not come back")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// passwords replaced in place: open connections go on, new ones log in after one refusal
	control, err := pgx.Connect(ctx, w.Control)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(ctx)
	old := map[string]string{}
	for _, tid := range tenants {
		s, err := keys.For(ctx, tid)
		if err != nil {
			t.Fatal(err)
		}
		old[tid] = s.Credentials.Password
	}
	const mine = `app_id = (SELECT id FROM app WHERE slug = $1) AND state <> 'deleted'`
	if _, err := control.Exec(ctx, `UPDATE binding SET password_changed_at = now() - interval '1000 days' WHERE `+mine,
		w.App); err != nil {
		t.Fatal(err)
	}
	for left := 1; left > 0; time.Sleep(200 * time.Millisecond) {
		if err := control.QueryRow(ctx, `SELECT count(*) FROM binding WHERE `+mine+` AND (pending_role_secret IS NOT NULL
			OR password_changed_at < now() - interval '1 day')`, w.App).Scan(&left); err != nil {
			t.Fatal(err)
		}
	}
	for _, tid := range tenants {
		must(conns[tid], "GET", spaces[tid].Key("greeting"))
		v, s := connect(tid)
		if s.Credentials.Password == old[tid] || must(v, "GET", s.Key("greeting")) != "of "+tid {
			t.Fatalf("after the change %s did not log in anew", tid)
		}
	}
}
