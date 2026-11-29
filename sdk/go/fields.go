// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"bytes"
	"container/list"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Field encryption under tenant keys (technical specification §9.2). A FieldCipher gets a data key per tenant from
// maturad, encrypts fields with it locally (AES-256-GCM), and stores the data key sealed under the tenant key inside
// each value, so it can be opened again later — and never again once the tenant is deleted (crypto-shredding).

// ErrTenantKeyDestroyed: the tenant was deleted and its keys destroyed; the value cannot be decrypted, ever.
var ErrTenantKeyDestroyed = errors.New("matura: the tenant's keys were destroyed")

// ErrTenantKeyUnavailable: the tenant's own key-encryption key (BYOK) refused or was not reachable; retry later.
var ErrTenantKeyUnavailable = errors.New("matura: the tenant's own key is not available")

const fieldPrefix = "mfe1:"

// FieldCipher encrypts and decrypts fields of one app for any tenant. Safe for concurrent use.
//
// Plaintext data keys are kept in memory: the one that encrypts a tenant's new values for MaxAge, and those that
// opened values for 5 minutes, after which maturad is asked again. A key that leaves the cache is overwritten.
type FieldCipher struct {
	Client *Client
	App    string        // the app's slug
	MaxAge time.Duration // how long one data key encrypts new values (default 1 hour)
	// MaxKeys bounds the data keys kept for decrypting, and the tenants with a key for new values (default 10,000
	// each); the one used longest ago makes room.
	MaxKeys int

	mu        sync.Mutex
	current   map[string]fieldKey   // tenant -> data key used for new values
	minting   map[string]*keyFlight // tenant -> the request for a new data key in flight
	unwrapped map[keyID]*openedKey  // tenant and sealed data key -> key
	recent    list.List             // of *openedKey, the one used last at the front
	byAge     list.List             // of *openedKey, the one unwrapped longest ago at the front
	forgets   uint64                // counts Forget, so that an answer older than one is not kept
	now       func() time.Time      // tests only
}

type fieldKey struct {
	key     []byte // owned by whoever holds the fieldKey: callers get copies
	wrapped string // base64
	at      time.Time
}

// keyID names a cached data key. The tenant is part of it: a key is only ever used for the tenant maturad gave it for.
type keyID struct{ tenant, wrapped string }

type openedKey struct {
	id            keyID
	key           []byte
	at            time.Time
	recent, byAge *list.Element
}

// keyFlight is one request for a new data key, shared by everyone who asks while it runs.
type keyFlight struct {
	done chan struct{} // closed when key or err is set
	key  fieldKey
	err  error
}

const (
	unwrappedFor      = 5 * time.Minute // re-check now and then, so a destroyed key stops working
	defaultMaxKeys    = 10000
	newDataKeyTimeout = 10 * time.Second
)

func (f *FieldCipher) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *FieldCipher) maxKeys() int {
	if f.MaxKeys > 0 {
		return f.MaxKeys
	}
	return defaultMaxKeys
}

func (f *FieldCipher) maxAge() time.Duration {
	if f.MaxAge > 0 {
		return f.MaxAge
	}
	return time.Hour
}

func (f *FieldCipher) path(tenant string) string {
	return "/v1/apps/" + seg(f.App) + "/tenants/" + seg(tenant) + "/data-keys"
}

func keyError(err error) error {
	var ae *APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusGone:
			return ErrTenantKeyDestroyed
		case http.StatusServiceUnavailable:
			return ErrTenantKeyUnavailable
		}
	}
	return err
}

// keyFor returns the data key for the tenant's new values (a copy, for the caller to overwrite), asking maturad for
// one when there is none young enough: once, however many callers ask at the same time.
func (f *FieldCipher) keyFor(ctx context.Context, tenant string) (fieldKey, error) {
	f.mu.Lock()
	if k, ok := f.current[tenant]; ok && f.clock().Sub(k.at) < f.maxAge() {
		k.key = bytes.Clone(k.key)
		f.mu.Unlock()
		return k, nil
	}
	flight := f.minting[tenant]
	if flight == nil {
		flight = &keyFlight{done: make(chan struct{})}
		if f.minting == nil {
			f.minting = map[string]*keyFlight{}
		}
		f.minting[tenant] = flight
		// its own context: a caller that gives up must not fail the others who wait for this key
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), newDataKeyTimeout)
		go func() {
			defer cancel()
			f.mint(mctx, tenant, flight)
		}()
	}
	f.mu.Unlock()
	select {
	case <-flight.done:
	case <-ctx.Done():
		return fieldKey{}, ctx.Err()
	}
	if flight.err != nil {
		return fieldKey{}, flight.err
	}
	k := flight.key
	k.key = bytes.Clone(k.key)
	return k, nil
}

func (f *FieldCipher) mint(ctx context.Context, tenant string, flight *keyFlight) {
	var out struct {
		Plaintext []byte `json:"plaintext"`
		Wrapped   []byte `json:"wrapped"`
	}
	err := f.Client.do(ctx, http.MethodPost, f.path(tenant), nil, nil, &out, false)
	f.mu.Lock()
	defer f.mu.Unlock()
	defer close(flight.done)
	if err != nil {
		flight.err = keyError(err)
	} else {
		flight.key = fieldKey{key: out.Plaintext, wrapped: base64.RawURLEncoding.EncodeToString(out.Wrapped), at: f.clock()}
	}
	if f.minting[tenant] != flight { // the tenant was forgotten meanwhile: keep nothing
		return
	}
	delete(f.minting, tenant)
	if err != nil {
		return
	}
	k := flight.key
	k.key = bytes.Clone(k.key)
	f.setCurrent(tenant, k)
	f.remember(keyID{tenant, k.wrapped}, bytes.Clone(k.key))
}

// setCurrent keeps the tenant's key for new values, dropping those too old to be used again. f.mu is held.
func (f *FieldCipher) setCurrent(tenant string, k fieldKey) {
	if f.current == nil {
		f.current = map[string]fieldKey{}
	}
	for t, old := range f.current {
		if t == tenant || f.clock().Sub(old.at) >= f.maxAge() {
			f.dropCurrent(t)
		}
	}
	for len(f.current) >= f.maxKeys() {
		oldest := ""
		for t, c := range f.current {
			if oldest == "" || c.at.Before(f.current[oldest].at) {
				oldest = t
			}
		}
		f.dropCurrent(oldest)
	}
	f.current[tenant] = k
}

func (f *FieldCipher) dropCurrent(tenant string) {
	clear(f.current[tenant].key)
	delete(f.current, tenant)
}

// remember keeps an opened data key, which the cache then owns, dropping those past their time and, when full, the one
// used longest ago. f.mu is held.
func (f *FieldCipher) remember(id keyID, key []byte) {
	now := f.clock()
	for first := f.byAge.Front(); first != nil && now.Sub(first.Value.(*openedKey).at) >= unwrappedFor; first = f.byAge.Front() {
		f.drop(first.Value.(*openedKey))
	}
	if old := f.unwrapped[id]; old != nil {
		f.drop(old)
	}
	for len(f.unwrapped) >= f.maxKeys() {
		f.drop(f.recent.Back().Value.(*openedKey))
	}
	if f.unwrapped == nil {
		f.unwrapped = map[keyID]*openedKey{}
	}
	k := &openedKey{id: id, key: key, at: now}
	k.recent, k.byAge = f.recent.PushFront(k), f.byAge.PushBack(k)
	f.unwrapped[id] = k
}

// drop removes an opened key and overwrites it. f.mu is held.
func (f *FieldCipher) drop(k *openedKey) {
	f.recent.Remove(k.recent)
	f.byAge.Remove(k.byAge)
	delete(f.unwrapped, k.id)
	clear(k.key)
}

// unwrap returns the data key sealed in wrapped (a copy, for the caller to overwrite).
func (f *FieldCipher) unwrap(ctx context.Context, tenant, wrapped string) ([]byte, error) {
	id := keyID{tenant, wrapped}
	f.mu.Lock()
	if k := f.unwrapped[id]; k != nil && f.clock().Sub(k.at) < unwrappedFor {
		f.recent.MoveToFront(k.recent)
		key := bytes.Clone(k.key)
		f.mu.Unlock()
		return key, nil
	}
	forgets := f.forgets
	f.mu.Unlock()
	raw, err := base64.RawURLEncoding.DecodeString(wrapped)
	if err != nil {
		return nil, errors.New("matura: not an encrypted field")
	}
	var out struct {
		Plaintext []byte `json:"plaintext"`
	}
	if err := f.Client.do(ctx, http.MethodPost, f.path(tenant)+":unwrap", nil, map[string]any{"wrapped": raw}, &out, false); err != nil {
		return nil, keyError(err)
	}
	f.mu.Lock()
	if f.forgets == forgets {
		f.remember(id, bytes.Clone(out.Plaintext))
	}
	f.mu.Unlock()
	return out.Plaintext, nil
}

// Encrypt returns a text value ("mfe1:…") to store instead of plaintext. aad binds it to its place (say the table,
// column and row id): Decrypt must be given the same.
func (f *FieldCipher) Encrypt(ctx context.Context, tenant string, plaintext, aad []byte) (string, error) {
	k, err := f.keyFor(ctx, tenant)
	if err != nil {
		return "", err
	}
	defer clear(k.key)
	aead, err := gcm(k.key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, plaintext, fieldAAD(tenant, aad))
	return fieldPrefix + k.wrapped + ":" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Decrypt opens a value Encrypt made for the same tenant and aad.
func (f *FieldCipher) Decrypt(ctx context.Context, tenant, value string, aad []byte) ([]byte, error) {
	rest, ok := strings.CutPrefix(value, fieldPrefix)
	wrapped, body, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 {
		return nil, errors.New("matura: not an encrypted field")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, errors.New("matura: not an encrypted field")
	}
	key, err := f.unwrap(ctx, tenant, wrapped)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("matura: not an encrypted field")
	}
	out, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], fieldAAD(tenant, aad))
	if err != nil {
		return nil, errors.New("matura: the field was changed, or belongs to another tenant or place")
	}
	return out, nil
}

// Forget drops and overwrites the cached keys of a tenant (for example on matura.tenant.deleted). Other tenants' keys
// stay.
func (f *FieldCipher) Forget(tenant string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgets++
	delete(f.minting, tenant)
	f.dropCurrent(tenant)
	for id, k := range f.unwrapped {
		if id.tenant == tenant {
			f.drop(k)
		}
	}
}

func fieldAAD(tenant string, aad []byte) []byte {
	return append([]byte("tenant:"+tenant+"|"), aad...)
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
