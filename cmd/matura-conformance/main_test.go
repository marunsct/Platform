// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// honestApp keeps notes per organisation and checks tokens as the contract says; it has only create and list.
func honestApp(issuer string) http.Handler {
	type claims struct {
		jwt.RegisteredClaims
		Typ, Tid string
		Perms    []string
	}
	var mu sync.Mutex
	notes := map[string][]string{}
	key := func(*jwt.Token) (any, error) {
		res, err := http.Get(issuer + "/protocol/openid-connect/certs")
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		var set struct{ Keys []struct{ N, E string } }
		if err := json.NewDecoder(res.Body).Decode(&set); err != nil || len(set.Keys) == 0 {
			return nil, fmt.Errorf("no key: %v", err)
		}
		n, _ := base64.RawURLEncoding.DecodeString(set.Keys[0].N)
		e, _ := base64.RawURLEncoding.DecodeString(set.Keys[0].E)
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	}
	caller := func(w http.ResponseWriter, r *http.Request, perm string) (string, bool) {
		var c claims
		_, err := jwt.ParseWithClaims(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &c, key,
			jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(issuer), jwt.WithAudience("notes"), jwt.WithExpirationRequired())
		if err != nil || c.Typ != "Bearer" || c.Tid == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return "", false
		}
		if !slices.Contains(c.Perms, perm) {
			w.WriteHeader(http.StatusForbidden)
			return "", false
		}
		return c.Tid, true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /notes", func(w http.ResponseWriter, r *http.Request) {
		if tid, ok := caller(w, r, "note.write"); ok {
			var in struct{ Title string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			defer mu.Unlock()
			notes[tid] = append(notes[tid], in.Title)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id": "%s-%d"}`, tid, len(notes[tid]))
		}
	})
	mux.HandleFunc("GET /notes", func(w http.ResponseWriter, r *http.Request) {
		if tid, ok := caller(w, r, "note.read"); ok {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(notes[tid])
		}
	})
	return mux
}

const cacheManifest = `{"slug": "notes", "services": [{"name": "cache", "kind": "valkey"}], "conformance": {
  "resources": [{"name": "notes",
    "create": {"path": "/notes", "body": {"title": "{{marker}}"}, "permission": "note.write"},
    "list": {"path": "/notes", "permission": "note.read"}}],
  "cache": {"service": "cache", "write": {"path": "/greeting"}, "read": {"path": "/greeting"}}}}`

// A run that leaves out what the manifest asks for (its cache, with no --valkey) ends with 3 under --strict, which
// --report-to turns on, and the result is recorded all the same.
func TestStrict(t *testing.T) {
	manifest := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(manifest, []byte(cacheManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	app := httptest.NewServer(honestApp("http://" + addr + "/realms/conformance"))
	defer app.Close()
	posted := 0
	var evidence struct {
		Passed  bool
		Details struct {
			Coverage map[string]struct{ Skipped int }
		}
	}
	matura := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted++
		_ = json.NewDecoder(r.Body).Decode(&evidence)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id": 7}`))
	}))
	defer matura.Close()
	t.Setenv("MATURA_TOKEN", "tok")
	for _, c := range []struct {
		name  string
		args  []string
		want  int
		posts int
	}{
		{"by itself", nil, 0, 0},
		{"--strict", []string{"--strict"}, 3, 0},
		{"--report-to", []string{"--report-to", matura.URL}, 3, 1},
		{"--report-to with --strict=false", []string{"--report-to", matura.URL, "--strict=false"}, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			posted = 0
			var stdout, stderr bytes.Buffer
			got := run(append([]string{"--app", app.URL, "--manifest", manifest, "--issuer-addr", addr}, c.args...), &stdout, &stderr)
			if got != c.want || posted != c.posts {
				t.Fatalf("exit code %d, want %d; posted %d, want %d\n%s\n%s", got, c.want, posted, c.posts, stdout.String(), stderr.String())
			}
			if posted == 1 && (!evidence.Passed || evidence.Details.Coverage["cache"].Skipped != 1) {
				t.Errorf("evidence: %+v", evidence)
			}
			if strings.Contains(stderr.String(), "were not made") != (c.want == 3) {
				t.Errorf("stderr: %s", stderr.String())
			}
		})
	}
}
