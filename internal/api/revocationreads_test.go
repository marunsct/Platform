// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAppWritesDoNotEmptyTheRevocationCache: apps' writes leave the list in place, so a busy replica reads it a few
// times a second at most, not once a request.
func TestAppWritesDoNotEmptyTheRevocationCache(t *testing.T) {
	srv, _, reads := counted(t, "WHERE not_before > now() - $1::interval")
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	op.must(http.StatusOK, "PUT", "/admin/v1/apps/devflow", manifest)
	sec := op.must(http.StatusCreated, "POST", "/admin/v1/apps/devflow/secrets", map[string]any{"label": "b"})
	app := appClient{t: t, srv: srv, clientID: "devflow", pass: sec["secret"].(string)}
	alice := client{t: t, srv: srv, user: ids.New()}
	tid := alice.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	alice.must(http.StatusOK, "GET", "/v1/me", nil)
	time.Sleep(1100 * time.Millisecond) // whatever was read during the setup is too old to use
	reads.n.Store(0)
	start := time.Now()
	for range 100 {
		app.post("/v1/apps/devflow/tenants/"+tid+"/usage", map[string]any{"events": []any{}})
		// a token that says when it was issued, which is what gets checked against the revocations
		if code := tokenCall(t, alice, start, "", "GET", "/v1/me"); code != http.StatusOK {
			t.Fatalf("%d", code)
		}
	}
	if reads.n.Load() == 0 {
		t.Fatal("no request was checked against the revocations")
	}
	// one every half second while requests keep coming, and the first
	if n, most := reads.n.Load(), int64(time.Since(start)/(500*time.Millisecond))+2; n > most {
		t.Fatalf("%d reads of the revocations for 100 requests of each kind (at most %d)", n, most)
	}
}
