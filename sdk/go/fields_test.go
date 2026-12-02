// SPDX-License-Identifier: Apache-2.0

package matura_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

func TestFieldCipher(t *testing.T) {
	keys := map[string][]byte{} // wrapped -> plain, as maturad keeps them sealed
	var destroyed atomic.Bool
	var issued, unwrapped atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case destroyed.Load():
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"detail":"destroyed"}`))
		case r.URL.Path == "/v1/apps/notes/tenants/t1/data-keys":
			issued.Add(1)
			plain, wrapped := make([]byte, 32), make([]byte, 48)
			_, _ = rand.Read(plain)
			_, _ = rand.Read(wrapped)
			keys[string(wrapped)] = plain
			_ = json.NewEncoder(w).Encode(map[string]any{"plaintext": plain, "wrapped": wrapped, "key_version": 1})
		case r.URL.Path == "/v1/apps/notes/tenants/t1/data-keys:unwrap":
			unwrapped.Add(1)
			var in struct{ Wrapped []byte }
			_ = json.NewDecoder(r.Body).Decode(&in)
			_ = json.NewEncoder(w).Encode(map[string]any{"plaintext": keys[string(in.Wrapped)]})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	f := &matura.FieldCipher{Client: matura.NewClient(srv.URL, "notes", "s"), App: "notes"}
	a, err := f.Encrypt(ctx, "t1", []byte("ana@acme.com"), []byte("users.email:1"))
	if err != nil || !strings.HasPrefix(a, "mfe1:") || strings.Contains(a, "ana@") {
		t.Fatalf("encrypt: %q %v", a, err)
	}
	b, _ := f.Encrypt(ctx, "t1", []byte("bo@acme.com"), []byte("users.email:2"))
	if issued.Load() != 1 {
		t.Fatalf("a data key per value: %d", issued.Load())
	}
	if got, err := f.Decrypt(ctx, "t1", a, []byte("users.email:1")); err != nil || string(got) != "ana@acme.com" {
		t.Fatalf("decrypt: %q %v", got, err)
	}
	if _, err := f.Decrypt(ctx, "t1", b, []byte("users.email:1")); err == nil {
		t.Fatal("decrypted with another row's aad")
	}
	if _, err := f.Decrypt(ctx, "t2", a, []byte("users.email:1")); err == nil {
		t.Fatal("decrypted as another tenant")
	}
	// a fresh process unwraps through maturad
	g := &matura.FieldCipher{Client: matura.NewClient(srv.URL, "notes", "s"), App: "notes"}
	if got, err := g.Decrypt(ctx, "t1", a, []byte("users.email:1")); err != nil || string(got) != "ana@acme.com" || unwrapped.Load() != 1 {
		t.Fatalf("decrypt elsewhere: %q %v (%d unwraps)", got, err, unwrapped.Load())
	}
	// after the tenant is deleted: gone
	destroyed.Store(true)
	h := &matura.FieldCipher{Client: matura.NewClient(srv.URL, "notes", "s"), App: "notes"}
	if _, err := h.Decrypt(ctx, "t1", a, []byte("users.email:1")); !errors.Is(err, matura.ErrTenantKeyDestroyed) {
		t.Fatalf("after deletion: %v", err)
	}
	if _, err := h.Decrypt(ctx, "t1", "plain text", nil); err == nil {
		t.Fatal("decrypted a plain value")
	}
}

// dataKeys is a maturad that gives any tenant data keys and opens any sealed one.
func dataKeys(t *testing.T, delay time.Duration) (f *matura.FieldCipher, issued, opened *atomic.Int32) {
	t.Helper()
	issued, opened = &atomic.Int32{}, &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		plain, wrapped := make([]byte, 32), make([]byte, 48)
		_, _ = rand.Read(wrapped)
		copy(plain, "a fixed data key for every caller")
		if strings.HasSuffix(r.URL.Path, ":unwrap") {
			opened.Add(1)
		} else {
			issued.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"plaintext": plain, "wrapped": wrapped})
	}))
	t.Cleanup(srv.Close)
	return &matura.FieldCipher{Client: matura.NewClient(srv.URL, "notes", "s"), App: "notes"}, issued, opened
}

// sealedValue is a value under the n-th sealed data key; opening it fetches that key, and then fails.
func sealedValue(n int) string {
	return "mfe1:" + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "key-%d", n)) + ":" +
		base64.RawURLEncoding.EncodeToString(make([]byte, 40))
}

func TestFieldCipherKeysAreBounded(t *testing.T) {
	f, _, opened := dataKeys(t, 0)
	ctx := context.Background()
	for i := range 20000 {
		_, _ = f.Decrypt(ctx, "a", sealedValue(i), nil)
	}
	if held, _ := f.HeldKeys(); held != 10000 || opened.Load() != 20000 {
		t.Fatalf("holds %d keys after %d unwraps, want 10000", held, opened.Load())
	}
}

func TestFieldCipherEvictionForgetAndAge(t *testing.T) {
	f, _, opened := dataKeys(t, 0)
	f.MaxKeys = 3
	now := time.Now()
	f.SetKeyClock(func() time.Time { return now })
	ctx := context.Background()
	open := func(tenant string, n int, want int32) {
		t.Helper()
		_, _ = f.Decrypt(ctx, tenant, sealedValue(n), nil)
		if opened.Load() != want {
			t.Fatalf("%s %d: %d unwraps, want %d", tenant, n, opened.Load(), want)
		}
	}
	open("a", 1, 1)
	open("b", 2, 2)
	open("b", 1, 3) // the same sealed key is another cache entry for another tenant
	open("a", 1, 3)
	open("a", 3, 4) // b's 2, used longest ago, makes room
	open("a", 1, 4)
	open("b", 1, 4)
	f.Forget("a")
	if held, _ := f.HeldKeys(); held != 1 {
		t.Fatalf("after Forget(a): %d keys, want b's one", held)
	}
	open("b", 1, 4)
	open("a", 1, 5)
	// keys past the re-check window go when another one arrives
	if _, err := f.Encrypt(ctx, "c", []byte("x"), nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	open("d", 9, 6)
	if held, _ := f.HeldKeys(); held != 1 {
		t.Fatalf("after the window: %d keys, want 1", held)
	}
	if _, err := f.Encrypt(ctx, "d", []byte("x"), nil); err != nil {
		t.Fatal(err)
	}
	if _, current := f.HeldKeys(); current != 1 {
		t.Fatalf("keys for new values: %d, want d's alone", current)
	}
}

func TestFieldCipherAsksForOneDataKeyAtATime(t *testing.T) {
	f, issued, _ := dataKeys(t, 100*time.Millisecond)
	ctx := context.Background()
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.Encrypt(gone, "a", []byte("x"), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled caller: %v", err)
	}
	var wg sync.WaitGroup
	var values [20]string
	for i := range values {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if values[i], err = f.Encrypt(ctx, "a", []byte("hello"), nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := issued.Load(); n != 1 {
		t.Fatalf("data keys = %d, want 1", n)
	}
	// keys dropped while others use them: nobody ever works with an overwritten one
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if i%4 == 0 {
					f.Forget("a")
					continue
				}
				if got, err := f.Decrypt(ctx, "a", values[i], nil); err != nil || string(got) != "hello" {
					t.Errorf("decrypt: %q %v", got, err)
				}
			}
		}()
	}
	wg.Wait()
}
