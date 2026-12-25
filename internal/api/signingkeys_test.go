// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// realmKeys is a JWKS address whose keys a test replaces. While down, it answers 503.
type realmKeys struct {
	mu      sync.Mutex
	kids    []string
	key     *ecdsa.PrivateKey
	down    bool
	fetches atomic.Int32
}

func (s *realmKeys) set(down bool, kids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.kids = down, kids
}

func (s *realmKeys) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.fetches.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	point, err := s.key.PublicKey.Bytes()
	if err != nil {
		panic(err)
	}
	keys := []map[string]string{}
	for _, kid := range s.kids {
		keys = append(keys, map[string]string{"kty": "EC", "crv": "P-256", "alg": "ES256", "use": "sig", "kid": kid,
			"x": base64.RawURLEncoding.EncodeToString(point[1:33]), "y": base64.RawURLEncoding.EncodeToString(point[33:])})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

func (s *realmKeys) token(t *testing.T, kid string) string {
	t.Helper()
	token := jwt.New(jwt.SigningMethodES256)
	token.Header["kid"] = kid
	signed, err := token.SignedString(s.key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func TestSigningKeys(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	realm := &realmKeys{key: key, down: true}
	srv := httptest.NewServer(realm)
	defer srv.Close()
	k := NewSigningKeys(t.Context(), srv.URL, slog.New(slog.DiscardHandler))
	verify := func(token string) error {
		_, err := jwt.Parse(token, k.Keyfunc)
		return err
	}
	together := func(token string) {
		t.Helper()
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if err := verify(token); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}

	// maturad started before the sign-in server: the first requests, which arrive together, are all served
	if verify(realm.token(t, "one")) == nil {
		t.Fatal("verified without keys")
	}
	realm.set(false, "one")
	before := realm.fetches.Load()
	together(realm.token(t, "one"))
	if n := realm.fetches.Load() - before; n > 2 {
		t.Errorf("%d fetches for requests that arrived together", n)
	}

	// made-up keys are refused, share their fetches, and do not keep a new key from working
	before, begun := realm.fetches.Load(), time.Now()
	forged := realm.token(t, "made-up")
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if verify(forged) == nil {
				t.Error("a token with an unknown key was accepted")
			}
		})
	}
	wg.Wait()
	realm.set(false, "one", "two")
	together(realm.token(t, "two"))
	if n, most := realm.fetches.Load()-before, int32(time.Since(begun)/signingKeysPause)+2; n > most {
		t.Errorf("%d fetches in %s", n, time.Since(begun))
	}

	// known keys need no fetch, and stay when the sign-in server is away
	realm.set(true)
	before = realm.fetches.Load()
	together(realm.token(t, "one"))
	if n := realm.fetches.Load() - before; n != 0 {
		t.Errorf("%d fetches for a known key", n)
	}
	if verify(realm.token(t, "three")) == nil {
		t.Error("a token with an unknown key was accepted")
	}
	if err := verify(realm.token(t, "one")); err != nil {
		t.Error(err)
	}

	// a key the realm withdrew stops working at the next fetch
	realm.set(false, "two")
	k.fetch(context.Background())
	if verify(realm.token(t, "one")) == nil {
		t.Error("a withdrawn key was accepted")
	}
}
