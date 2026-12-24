// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

const (
	cacheA = "0192b7a4-6000-7000-8000-00000000000a"
	cacheB = "0192b7a4-6000-7000-8000-00000000000b"
)

// fakeBindings answers binding credentials as maturad does.
type fakeBindings struct {
	mu       sync.Mutex
	asked    int
	password string
	err      error
	mode     string
	prefix   func(tenant string) string
}

func (f *fakeBindings) BindingCredentials(_ context.Context, app, tenant, service,
	_ string) (*matura.BindingCredentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.err != nil {
		return nil, f.err
	}
	prefix := app + ":" + service + ":" + tenant + ":"
	if f.prefix != nil {
		prefix = f.prefix(tenant)
	}
	return &matura.BindingCredentials{Type: "redis", Provider: "valkey", Host: "valkey", Port: 6379, Username: "u",
		Password: f.password, SSLMode: "disable", KeyPrefix: prefix, Service: service, Mode: f.mode,
		ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func TestTenantKeys(t *testing.T) {
	ctx := context.Background()
	f := &fakeBindings{password: "one", mode: "shared"}
	keys := matura.NewTenantKeys(f, "notes", "cache", nil)
	a, err := keys.For(ctx, strings.ToUpper(cacheA))
	if err != nil {
		t.Fatal(err)
	}
	b, err := keys.For(ctx, cacheB)
	if err != nil {
		t.Fatal(err)
	}
	if a.Key("x") != "notes:cache:"+cacheA+":x" || a.Channel("x") != a.Key("x") || b.Key("x") == a.Key("x") ||
		a.TenantID != cacheA || a.Cluster() {
		t.Errorf("names %q %q", a.Key("x"), b.Key("x"))
	}
	// whatever the name holds, it stays behind the prefix
	for _, name := range []string{"../" + cacheB + ":x", "{other}", "*", ""} {
		if got := a.Key(name); got != a.Prefix()+name {
			t.Errorf("Key(%q) = %q", name, got)
		}
	}
	if name, ok := a.Name(a.Key("x")); !ok || name != "x" {
		t.Errorf("Name: %q %v", name, ok)
	}
	if _, ok := a.Name(b.Key("x")); ok {
		t.Error("another tenant's key has a name")
	}
	if _, ok := (matura.KeySpace{}).Name("x"); ok {
		t.Error("the zero key space names a key")
	}
	if _, err := a.Pattern(); err == nil {
		t.Error("a shared tenant has a pattern")
	}
	// held for a while, asked again once expired or invalidated
	asked := f.asked
	if _, err := keys.For(ctx, cacheA); err != nil || f.asked != asked {
		t.Errorf("asked again: %d %v", f.asked-asked, err)
	}
	f.password = "two"
	keys.Expire(cacheA, "another password")
	if s, _ := keys.For(ctx, cacheA); s.Credentials.Password != "one" {
		t.Error("another password expired the one held")
	}
	keys.Expire(cacheA, "one")
	if user, pw, err := keys.Login(cacheA)(ctx); err != nil || user != "u" || pw != "two" {
		t.Errorf("after the server refused the password: %q %q %v", user, pw, err)
	}
	// a suspension: an event makes the next call ask, and nothing held is used
	f.err = &matura.APIError{Status: http.StatusConflict,
		Body: []byte(`{"type":"urn:matura:problem:tenant-suspended"}`)}
	var e matura.Event
	if err := json.Unmarshal([]byte(`{"type":"matura.tenant.suspended","data":{"object":"tenant","tenant":{"id":"`+
		cacheA+`"}}}`), &e); err != nil {
		t.Fatal(err)
	}
	keys.HandleEvent(&e)
	if s, err := keys.For(ctx, cacheA); !errors.Is(err, matura.ErrTenantSuspended) || s.Credentials.Password != "" {
		t.Errorf("a suspended tenant: %+v %v", s, err)
	}
	if _, err := keys.For(ctx, ""); !errors.Is(err, matura.ErrNoTenant) {
		t.Errorf("no tenant: %v", err)
	}
	if _, err := keys.ForPrincipal(ctx); !errors.Is(err, matura.ErrNoTenant) {
		t.Errorf("no principal: %v", err)
	}
}

// TestTenantKeysRefusesWrongAnswers: an answer that would put a tenant's keys among others', or that is no cache's,
// is not used.
func TestTenantKeysRefusesWrongAnswers(t *testing.T) {
	ctx := context.Background()
	for name, f := range map[string]*fakeBindings{
		"the app's prefix":       {password: "p", mode: "shared", prefix: func(string) string { return "notes:cache:" }},
		"another tenant's":       {password: "p", mode: "tenant", prefix: func(string) string { return "notes$cache:" + cacheB + ":" }},
		"no prefix":              {password: "p", mode: "shared", prefix: func(string) string { return "" }},
		"a database's mode":      {password: "p", mode: "database"},
		"no password":            {mode: "shared"},
		"the id inside the name": {password: "p", mode: "shared", prefix: func(id string) string { return id + ":x:" }},
	} {
		if s, err := matura.NewTenantKeys(f, "notes", "cache", nil).For(ctx, cacheA); !errors.Is(err, matura.ErrNotRouted) {
			t.Errorf("%s: %+v %v", name, s, err)
		}
	}
	hashTag := &fakeBindings{password: "p", mode: "tenant",
		prefix: func(id string) string { return "{notes$cache:" + id + "}:" }}
	s, err := matura.NewTenantKeys(hashTag, "notes", "cache", nil).For(ctx, cacheA)
	if p, perr := s.Pattern(); err != nil || perr != nil || !s.Cluster() || p != "{notes$cache:"+cacheA+"}:*" {
		t.Errorf("a cluster's: %q %v %v", p, err, perr)
	}
}

// TestTenantKeysAsksOnce: a tenant that is refused costs one question to maturad, however many ask at once.
func TestTenantKeysAsksOnce(t *testing.T) {
	f := &fakeBindings{password: "p", mode: "shared", err: &matura.APIError{Status: http.StatusConflict,
		Body: []byte(`{"type":"urn:matura:problem:tenant-suspended"}`)}}
	keys := matura.NewTenantKeys(f, "notes", "cache", nil)
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if _, err := keys.For(context.Background(), cacheA); !errors.Is(err, matura.ErrTenantSuspended) {
				t.Errorf("a suspended tenant: %v", err)
			}
		})
	}
	wg.Wait()
	if f.asked != 1 {
		t.Errorf("asked %d times", f.asked)
	}
	f.err = nil
	keys.Invalidate(cacheA) // as its event does
	if _, err := keys.For(context.Background(), cacheA); err != nil || f.asked != 2 {
		t.Errorf("after its event: %v, asked %d times", err, f.asked)
	}
}
