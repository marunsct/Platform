// SPDX-License-Identifier: Apache-2.0

package events

import (
	"crypto/sha256"
	"sync"
	"time"

	"github.com/marunsct/Platform/internal/secrets"
)

// KeyCache keeps signing secrets opened lately, so that delivering to an endpoint or an audit destination does not
// call the key service for every batch (docs/review/2026-11-29-backend.md C11): with a cloud key service every Open is
// a billed request against a quota. An entry is found by the SHA-256 of the sealed value and its associated data, so a
// rotated or re-sealed secret is opened afresh, and is kept for TTL after it was opened. Only successful opens are
// kept. The zero value is not usable; use NewKeyCache. It is safe for concurrent use.
type KeyCache struct {
	ttl time.Duration
	max int
	now func() time.Time

	mu      sync.Mutex
	entries map[[sha256.Size]byte]cachedKey
}

type cachedKey struct {
	plain []byte
	until time.Time
}

// DefaultKeyTTL is how long the relay and the audit streamer keep an opened signing secret.
const DefaultKeyTTL = 5 * time.Minute

// NewKeyCache keeps opened secrets for ttl, at most 10,000 of them.
func NewKeyCache(ttl time.Duration) *KeyCache {
	return &KeyCache{ttl: ttl, max: 10_000, now: time.Now, entries: map[[sha256.Size]byte]cachedKey{}}
}

// Wrap returns km, opening through the cache. Sealing and fingerprints are km's own.
func (c *KeyCache) Wrap(km secrets.KeyManager) secrets.KeyManager {
	return cachingKeys{KeyManager: km, c: c}
}

type cachingKeys struct {
	secrets.KeyManager
	c *KeyCache
}

func (k cachingKeys) Open(ciphertext []byte, aad string) ([]byte, error) {
	h := sha256.New()
	h.Write([]byte(aad))
	h.Write([]byte{0})
	h.Write(ciphertext)
	var id [sha256.Size]byte
	h.Sum(id[:0])
	if plain, ok := k.c.get(id); ok {
		return plain, nil
	}
	plain, err := k.KeyManager.Open(ciphertext, aad)
	if err == nil {
		k.c.put(id, plain)
	}
	return plain, err
}

func (c *KeyCache) get(id [sha256.Size]byte) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok || !c.now().Before(e.until) {
		delete(c.entries, id)
		return nil, false
	}
	return e.plain, true
}

func (c *KeyCache) put(id [sha256.Size]byte, plain []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= c.max {
		for k, e := range c.entries {
			if !now.Before(e.until) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.max {
			clear(c.entries)
		}
	}
	c.entries[id] = cachedKey{plain: append([]byte(nil), plain...), until: now.Add(c.ttl)}
}
