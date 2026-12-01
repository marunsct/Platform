// SPDX-License-Identifier: Apache-2.0

package events

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/secrets"
)

type opens struct {
	secrets.KeyManager
	n    int
	fail bool
}

func (o *opens) Open(ct []byte, aad string) ([]byte, error) {
	o.n++
	if o.fail {
		return nil, errors.New("key service down")
	}
	return o.KeyManager.Open(ct, aad)
}

// TestKeyCache: an opened secret is kept for the TTL, found by its sealed value and associated data together; a
// failure is not kept; a full cache makes room.
func TestKeyCache(t *testing.T) {
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := local.Seal([]byte("whsec_a"), "webhook:1")
	if err != nil {
		t.Fatal(err)
	}
	base := &opens{KeyManager: local}
	c := NewKeyCache(time.Minute)
	now := time.Now()
	c.now = func() time.Time { return now }
	km := c.Wrap(base)
	for range 3 {
		if got, err := km.Open(ct, "webhook:1"); err != nil || string(got) != "whsec_a" {
			t.Fatalf("open: %q %v", got, err)
		}
	}
	if base.n != 1 {
		t.Errorf("opened %d times, want once", base.n)
	}
	if _, err := km.Open(ct, "webhook:2"); err == nil || base.n != 2 {
		t.Errorf("other associated data: %v, %d opens", err, base.n)
	}
	now = now.Add(time.Minute)
	if _, err := km.Open(ct, "webhook:1"); err != nil || base.n != 3 {
		t.Errorf("after the TTL: %v, %d opens", err, base.n)
	}
	base.fail = true
	now = now.Add(time.Minute)
	if _, err := km.Open(ct, "webhook:1"); err == nil {
		t.Error("a failure was answered from the cache")
	}
	if _, err := km.Open(ct, "webhook:1"); err == nil || base.n != 5 {
		t.Errorf("a failure was kept: %v, %d opens", err, base.n)
	}
	base.fail = false
	c.max = 2
	for i := range 5 {
		ct, _ := local.Seal([]byte("k"), "webhook:x")
		if _, err := km.Open(ct, "webhook:x"); err != nil {
			t.Fatal(i, err)
		}
	}
	if len(c.entries) > 2 {
		t.Errorf("%d entries, at most 2", len(c.entries))
	}
}
