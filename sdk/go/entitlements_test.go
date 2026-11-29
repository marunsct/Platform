// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

func TestEntitlementsAndQuota(t *testing.T) {
	var gets atomic.Int32
	down := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/v1/apps/notes/tenants/t1/entitlements":
			gets.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"tenant_id": "t1", "features": map[string]bool{"sso": true},
				"meters": []any{map[string]any{"meter": "notes.exports", "used": 3, "limit": 10}}, "version": 4})
		case "/v1/apps/notes/tenants/t1/quota:consume":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			_ = json.NewEncoder(w).Encode(map[string]any{"allowed": in["quantity"].(float64) <= 7, "meter": "notes.exports", "used": 3})
		case "/v1/apps/notes/tenants/t1/usage":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{"id": "u1", "status": "recorded"}}})
		}
	}))
	defer srv.Close()
	c := matura.NewClient(srv.URL, "notes", "s")
	ctx := context.Background()
	cache := &matura.EntitlementCache{Client: c, App: "notes"}
	if !cache.Has(ctx, "t1", "sso") || cache.Has(ctx, "t1", "scim") || gets.Load() != 1 {
		t.Fatalf("cache: %d fetches", gets.Load())
	}
	down.Store(true)
	cache.Forget("t1")
	if cache.Has(ctx, "t1", "sso") {
		t.Fatal("a forgotten tenant with maturad down has features")
	}
	down.Store(false)
	if q, err := c.ConsumeQuota(ctx, "notes", "t1", matura.Usage{ID: "e1", Meter: "exports", Quantity: 8}); err != nil || q.Allowed {
		t.Fatalf("quota: %+v %v", q, err)
	}
	if res, err := c.RecordUsage(ctx, "notes", "t1", []matura.Usage{{ID: "u1", Meter: "calls", Quantity: 1}}); err != nil || res["u1"] != "recorded" {
		t.Fatalf("usage: %v %v", res, err)
	}
}

func TestEntitlementCacheServesStaleWithoutWaiting(t *testing.T) {
	var gets atomic.Int32
	var mode atomic.Int32 // 0: answer, 1: hang until released and then fail
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if mode.Load() == 1 {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		time.Sleep(50 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"tenant_id": "t1", "features": map[string]bool{"sso": true}})
	}))
	defer func() {
		srv.CloseClientConnections()
		srv.Close()
	}()
	ctx := context.Background()
	ttl := 400 * time.Millisecond
	cache := &matura.EntitlementCache{Client: matura.NewClient(srv.URL, "notes", "s"), App: "notes", TTL: ttl}

	// a tenant not held: everyone who asks at once shares one fetch, and one caller leaving does not fail it
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := cache.Get(gone, "t1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled caller: %v", err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e, err := cache.Get(ctx, "t1"); err != nil || !e.Has("sso") {
				t.Errorf("get: %+v %v", e, err)
			}
		}()
	}
	wg.Wait()
	if n := gets.Load(); n != 1 {
		t.Fatalf("fetches = %d, want 1", n)
	}

	mode.Store(1)
	time.Sleep(ttl + 50*time.Millisecond)
	quick := func() error {
		start := time.Now()
		e, err := cache.Get(ctx, "t1")
		if took := time.Since(start); took > 50*time.Millisecond || !e.Has("sso") {
			t.Fatalf("a stale entry: %+v after %s", e, took)
		}
		return err
	}
	for range 20 {
		if err := quick(); err != nil {
			t.Fatalf("while the first refresh runs: %v", err)
		}
	}
	eventually(t, "the refresh", func() bool { return gets.Load() == 2 })
	close(release) // it fails
	eventually(t, "the failure to show", func() bool { return quick() != nil })
	for range 20 {
		if quick() == nil {
			t.Fatal("the error was lost within the pause")
		}
	}
	if n := gets.Load(); n != 2 {
		t.Fatalf("fetches = %d, want 2 (none within the pause after a failure)", n)
	}
	mode.Store(0)
	time.Sleep(ttl + 50*time.Millisecond)
	eventually(t, "the entry to be fresh again", func() bool { return quick() == nil })
	if n := gets.Load(); n != 3 {
		t.Fatalf("fetches = %d, want 3", n)
	}
}

func TestEntitlementCacheIsBounded(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	cache := &matura.EntitlementCache{Client: matura.NewClient(srv.URL, "notes", "s"), App: "notes", MaxTenants: 2,
		TTL: time.Hour}
	get := func(tenant string, want int32) {
		t.Helper()
		if _, err := cache.Get(context.Background(), tenant); err != nil || gets.Load() != want {
			t.Fatalf("%s: %v, %d fetches, want %d", tenant, err, gets.Load(), want)
		}
	}
	get("a", 1)
	get("b", 2)
	get("a", 2) // held, and now asked for later than b
	get("c", 3) // b makes room
	get("a", 3)
	get("b", 4)
}
