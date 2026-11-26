// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/secrets"
)

// TestTenantKeyCacheEviction (R13): an unwrapped key leaves memory when its time is up, whether or not it is asked
// for again, and a load that began before its tenant was forgotten is not kept.
func TestTenantKeyCacheEviction(t *testing.T) {
	st := New(nil)
	tk := st.EnableTenantKeys(secrets.NewRing(&secrets.Local{}), nil, 50*time.Millisecond)
	a, b := uuid.New(), uuid.New()
	tk.keep(tenantKeyID{a, 1}, []byte("a"), tk.generation())
	tk.keep(tenantKeyID{b, 1}, []byte("b"), tk.generation())
	if tk.cached() != 2 {
		t.Fatalf("cached %d", tk.cached())
	}
	for end := time.Now().Add(2 * time.Second); tk.cached() > 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if n := tk.cached(); n != 0 {
		t.Fatalf("%d expired keys still in memory", n)
	}
	before := tk.generation()
	tk.forget(a)
	tk.keep(tenantKeyID{a, 1}, []byte("a"), before)
	if tk.cached() != 0 {
		t.Fatal("a key read before the tenant was forgotten was cached")
	}
}
