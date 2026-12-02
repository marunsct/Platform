// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
)

// TestSlowTenantKeyServerDoesNotStarveOthers (R4): while one tenant's own key server hangs, the requests waiting on
// it hold no database connection, so other tenants are served; concurrent misses of one key make one call.
func TestSlowTenantKeyServerDoesNotStarveOthers(t *testing.T) {
	srv, _, _, _ := setupKeys(t)
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/notes", notesManifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/notes/secrets", map[string]any{"label": "b"})
	notes := appClient{t: t, srv: srv, clientID: "notes", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	bob := client{t: t, srv: srv, user: ids.New()}
	aid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	bid := bob.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "globex", "name": "Globex"})["id"].(string)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/apps/notes", nil)
	bob.must(http.StatusOK, "PUT", "/v1/tenants/"+bid+"/apps/notes", nil)
	transit := newFakeTransit(t)
	alice.must(http.StatusOK, "PUT", "/v1/tenants/"+aid+"/keys/provider", map[string]any{"provider": "transit",
		"config": map[string]any{"addr": transit.srv.URL, "token": "tenant-token", "key": "acme-key"}})
	wrapped := mustDataKey(t, notes, aid)
	wrappedB := mustDataKey(t, notes, bid)

	post := func(ctx context.Context, path string, body any, auth func(*http.Request)) (int, error) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		auth(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		res.Body.Close()
		return res.StatusCode, nil
	}
	asApp := func(r *http.Request) { r.SetBasicAuth(notes.clientID, notes.pass) }
	asAlice := func(r *http.Request) { r.Header.Set("X-Matura-Dev-User", alice.user.String()) }

	for name, slow := range map[string]struct {
		path  string
		body  any
		auth  func(*http.Request)
		calls int32 // the most the key server may see; 0: not checked
	}{
		"cache miss": {"/v1/apps/notes/tenants/" + aid + "/data-keys:unwrap", map[string]any{"wrapped": wrapped}, asApp, 1},
		"rotate":     {"/v1/tenants/" + aid + "/keys:rotate", nil, asAlice, 0},
	} {
		time.Sleep(200 * time.Millisecond) // past the cache
		hold := make(chan struct{})
		transit.tarpit.Store(&hold)
		transit.calls.Store(0)
		var wg sync.WaitGroup
		for range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = post(context.Background(), slow.path, slow.body, slow.auth)
			}()
		}
		for i := 0; transit.calls.Load() == 0 && i < 100; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond) // let all of them arrive
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		for range 3 {
			code, err := post(ctx, "/v1/apps/notes/tenants/"+bid+"/data-keys:unwrap", map[string]any{"wrapped": wrappedB}, asApp)
			if err != nil || code != http.StatusOK {
				t.Errorf("%s: another tenant's request: %d %v", name, code, err)
				break
			}
		}
		cancel()
		if n := transit.calls.Load(); slow.calls > 0 && n > slow.calls {
			t.Errorf("%s: %d calls to the key server for one key", name, n)
		}
		transit.tarpit.Store(nil)
		close(hold)
		wg.Wait()
	}
}
