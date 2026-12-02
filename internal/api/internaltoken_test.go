// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/testdb"
)

// TestEarlierInternalTokensAreAccepted: while the token is being changed, maturad takes the current one and the
// earlier ones; any other is refused and counts against the caller's limit.
func TestEarlierInternalTokensAreAccepted(t *testing.T) {
	local, err := secrets.NewLocal(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	pool := testdb.New(t)
	serve := func(current string, previous ...string) func(token string) int {
		server := api.New(store.New(pool), api.DevAuthenticator{}, secrets.NewRing(local),
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		server.EnableInternal(current, previous...)
		server.SetRateLimits(api.RateLimits{AuthFailures: ratelimit.Limit{Rate: 0.0001, Burst: 3}})
		srv := httptest.NewServer(server.Handler())
		t.Cleanup(srv.Close)
		return func(token string) int {
			t.Helper()
			req, _ := http.NewRequest("POST", srv.URL+"/internal/v1/mfa-policy",
				strings.NewReader(`{"user_id":"`+ids.New().String()+`"}`))
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			return res.StatusCode
		}
	}
	const current, old, older = "current-token-0123456789abcdef0123", "old-token-0123456789abcdef01234567",
		"older-token-0123456789abcdef012345"
	call := serve(current, old, older)
	for _, token := range []string{current, old, older} {
		if code := call(token); code != http.StatusOK {
			t.Fatalf("%s: %d", token, code)
		}
	}
	for i, want := range []int{401, 401, 401, 429} {
		if code := call("a-third-token-0123456789abcdef0123"); code != want {
			t.Fatalf("refused token %d: %d, want %d", i, code, want)
		}
	}
	// the accepted ones are served whatever the address has used up
	if code := call(old); code != http.StatusOK {
		t.Fatalf("the earlier token after refusals: %d", code)
	}
	// once the change is done, the earlier token is just another wrong one
	call = serve(current)
	if code := call(old); code != http.StatusUnauthorized {
		t.Fatalf("the earlier token afterwards: %d", code)
	}
	// an empty earlier token accepts nobody who sends none
	call = serve(current, "")
	if code := call(""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
}
