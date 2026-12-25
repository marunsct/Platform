// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// API keys: verifying what a script sends in place of an access token (contract §8, docs/guide/api-keys.md).

// APIKeyPrefix starts every API key.
const APIKeyPrefix = "mk_"

var apiKeyRE = regexp.MustCompile(`^mk_[A-Za-z0-9_-]{43}$`)

var (
	// ErrInvalidAPIKey: the key does not work at this app (answer 401). It wraps ErrInvalidToken.
	ErrInvalidAPIKey = fmt.Errorf("%w: not an API key that works here", ErrInvalidToken)
	// ErrAPIKeysUnavailable: maturad did not answer, so the key can be neither accepted nor refused (answer 503 with
	// Retry-After). It does not wrap ErrInvalidToken.
	ErrAPIKeysUnavailable = errors.New("matura: API keys cannot be verified")
)

// IsAPIKey reports whether a bearer value is meant as an API key, not as an access token.
func IsAPIKey(value string) bool { return strings.HasPrefix(value, APIKeyPrefix) }

// APIKey is the API key a request came with in place of an access token.
type APIKey struct {
	ID        string
	Name      string
	ExpiresAt time.Time
}

// APIKeys asks maturad whom an API key acts as, and keeps the answer: a working key's for as long as maturad allows, at
// most TTL, a refused one's for NegativeTTL. So a key that was revoked, or whose holder lost a permission, stops within
// 60 seconds. When maturad does not answer, nothing older is used. Keys are held by their SHA-256. Make one per process
// with NewAPIKeys, and change its fields before the first use; it is safe for concurrent use.
type APIKeys struct {
	Client      *Client
	App         string        // the app's slug
	TTL         time.Duration // default 60s
	NegativeTTL time.Duration // default 10s
	MaxEntries  int           // working keys held, and as many refused ones; default 10,000
	Now         func() time.Time

	mu        sync.Mutex
	good, bad apiKeyCache // apart, so that wrong keys push out no working one
}

type apiKeyEntry struct {
	digest    [sha256.Size]byte
	principal *Principal
	until     time.Time
}

type apiKeyCache struct {
	items map[[sha256.Size]byte]*list.Element // of *apiKeyEntry
	order list.List                           // the newest in front
}

func (c *apiKeyCache) get(digest [sha256.Size]byte, now time.Time) *apiKeyEntry {
	at := c.items[digest]
	if at == nil {
		return nil
	}
	e := at.Value.(*apiKeyEntry)
	if now.Before(e.until) {
		return e
	}
	c.drop(at)
	return nil
}

func (c *apiKeyCache) drop(at *list.Element) {
	delete(c.items, c.order.Remove(at).(*apiKeyEntry).digest)
}

func (c *apiKeyCache) put(e *apiKeyEntry, most int) {
	if c.items == nil {
		c.items = map[[sha256.Size]byte]*list.Element{}
	}
	if at := c.items[e.digest]; at != nil {
		c.drop(at)
	}
	for len(c.items) >= most {
		c.drop(c.order.Back())
	}
	c.items[e.digest] = c.order.PushFront(e)
}

// NewAPIKeys returns a verifier of the app's API keys. client has the app's client id and secret, app is its slug.
func NewAPIKeys(client *Client, app string) *APIKeys {
	return &APIKeys{Client: client, App: app, TTL: time.Minute, NegativeTTL: 10 * time.Second, MaxEntries: defaultMaxTenants}
}

// Verify returns the principal the key acts as, with APIKey set. Errors wrap ErrInvalidAPIKey or ErrAPIKeysUnavailable.
func (k *APIKeys) Verify(ctx context.Context, key string) (*Principal, error) {
	if !apiKeyRE.MatchString(key) {
		return nil, ErrInvalidAPIKey
	}
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	digest := sha256.Sum256([]byte(key))
	asked := now() // an answer counts from before it was given
	k.mu.Lock()
	held := k.good.get(digest, asked)
	refused := k.bad.get(digest, asked) != nil
	k.mu.Unlock()
	switch {
	case held != nil:
		p := *held.principal
		return &p, nil
	case refused:
		return nil, ErrInvalidAPIKey
	}
	var out struct {
		Active    *bool          `json:"active"`
		TTL       float64        `json:"ttl"`
		Principal map[string]any `json:"principal"`
	}
	// one request: the caller of the app is waiting
	err := k.Client.post(WithoutRetry(ctx), "/v1/apps/"+seg(k.App)+"/api-keys:verify", map[string]string{"key": key}, &out)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAPIKeysUnavailable, err)
	}
	if out.Active == nil {
		return nil, fmt.Errorf("%w: the answer makes no sense", ErrAPIKeysUnavailable)
	}
	if !*out.Active {
		k.keep(&k.bad, &apiKeyEntry{digest: digest, until: asked.Add(k.NegativeTTL)})
		return nil, ErrInvalidAPIKey
	}
	p, err := apiKeyPrincipal(out.Principal)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAPIKeysUnavailable, err)
	}
	ttl := min(time.Duration(out.TTL*float64(time.Second)), k.TTL)
	k.keep(&k.good, &apiKeyEntry{digest: digest, principal: p, until: asked.Add(ttl)})
	given := *p
	return &given, nil
}

func (k *APIKeys) keep(in *apiKeyCache, e *apiKeyEntry) {
	k.mu.Lock()
	defer k.mu.Unlock()
	in.put(e, max(k.MaxEntries, 1))
}

func apiKeyPrincipal(claims map[string]any) (*Principal, error) {
	held, _ := claims["api_key"].(map[string]any)
	expires, err := time.Parse(time.RFC3339, str(held["expires_at"]))
	p := PrincipalFromClaims(claimsFrom(claims))
	if err != nil || str(held["id"]) == "" || p.UserID == "" || p.TenantID == "" {
		return nil, errors.New("the answer makes no sense")
	}
	// whatever the answer says: a key is nobody's second factor, and no agent acts through one
	p.MFA, p.Actor = false, nil
	p.APIKey = &APIKey{ID: str(held["id"]), Name: str(held["name"]), ExpiresAt: expires}
	return p, nil
}
