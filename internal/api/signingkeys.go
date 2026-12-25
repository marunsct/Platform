// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MicahParks/jwkset"
	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
)

const (
	signingKeysTimeout  = 10 * time.Second // of one fetch
	signingKeysInterval = time.Hour        // between fetches nobody asked for: a key the realm withdrew stops working
	signingKeysRetry    = 10 * time.Second // after such a fetch failed
	signingKeysPause    = time.Second      // the least time between fetches that tokens ask for
)

// SigningKeys are the realm's signing keys, from its JWKS address. A token that names a key they do not hold waits for
// one more fetch, which every such request shares, at most one a second: a new key works from its first token on, also
// for requests that arrive together, and tokens with made-up keys can neither use that up nor load the sign-in server.
type SigningKeys struct {
	url    string
	client *http.Client
	log    *slog.Logger
	keys   atomic.Pointer[jwt.Keyfunc] // nil until a fetch succeeded

	mu    sync.Mutex
	next  *keyFetch // the fetch that has not begun, or none
	begun time.Time // when the last one began
}

type keyFetch struct{ done chan struct{} }

// NewSigningKeys fetches the keys, and again every hour until ctx ends. When the sign-in server does not answer yet,
// that is logged and tried again; tokens are refused meanwhile.
func NewSigningKeys(ctx context.Context, url string, log *slog.Logger) *SigningKeys {
	k := &SigningKeys{url: url, client: &http.Client{Timeout: signingKeysTimeout}, log: log}
	ok := k.fetch(ctx)
	go func() {
		for {
			wait := signingKeysInterval
			if !ok {
				wait = signingKeysRetry
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
				ok = k.fetch(ctx)
			}
		}
	}()
	return k
}

// Keyfunc is the key a token's signature is checked with.
func (k *SigningKeys) Keyfunc(token *jwt.Token) (any, error) {
	before := k.keys.Load()
	if before != nil {
		if key, err := (*before)(token); err == nil {
			return key, nil
		}
	}
	<-k.refresh().done
	if now := k.keys.Load(); now != nil {
		return (*now)(token)
	}
	return nil, jwkset.ErrKeyNotFound
}

// refresh returns a fetch that begins after this call, so that its answer holds every key the caller's token can name.
func (k *SigningKeys) refresh() *keyFetch {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.next != nil {
		return k.next
	}
	f := &keyFetch{done: make(chan struct{})}
	k.next = f
	pause := signingKeysPause - time.Since(k.begun)
	go func() {
		defer close(f.done)
		time.Sleep(pause)
		k.mu.Lock()
		k.next, k.begun = nil, time.Now()
		k.mu.Unlock()
		k.fetch(context.Background()) // for every request that waits, not for the one that asked; the client has a limit
	}()
	return f
}

// fetch replaces the keys; when it fails, the ones there stay.
func (k *SigningKeys) fetch(ctx context.Context) bool {
	set, err := jwkset.NewStorageFromHTTP(k.url, jwkset.HTTPClientStorageOptions{Client: k.client, Ctx: ctx,
		HTTPTimeout: signingKeysTimeout})
	var kf keyfunc.Keyfunc
	if err == nil {
		kf, err = keyfunc.New(keyfunc.Options{Ctx: context.Background(), Storage: set})
	}
	if err != nil {
		if ctx.Err() == nil {
			k.log.Error("the realm's signing keys could not be fetched", "url", k.url, "err", err)
		}
		return false
	}
	f := jwt.Keyfunc(kf.Keyfunc)
	k.keys.Store(&f)
	return true
}
