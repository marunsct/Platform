// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/marunsct/Platform/internal/ids"
)

// TestFirstSaveIsChecked: settings that were never saved are served with version 0, and If-Match "0" is checked like
// every other version: of two administrators who both opened the untouched form, the second is told (412), whether they
// save one after the other or at once.
func TestFirstSaveIsChecked(t *testing.T) {
	srv, _ := assistantServer(t, false, &modelBox{})
	owner := client{t: t, srv: srv, user: ids.New()}
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	policy := func(days int) any { return map[string]any{"require_mfa": false, "session_max_age": (days + 1) * 86400} }
	retention := func(days int) any { return map[string]any{"retention_days": 365 + days, "legal_hold": false} }
	portal := func(n int) any { return map[string]any{"welcome": "Welcome " + string(rune('A'+n))} }
	assistant := func(n int) any { return map[string]any{"label": "Assistant " + string(rune('A'+n))} }

	send := func(c client, method, path string, body any) int {
		req := c.request(method, path, body)
		req.Header.Set("If-Match", `"0"`)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	put := func(c client, path string, body any) int { return send(c, "PUT", path, body) }
	tenant := func(slug string) string {
		return "/v1/tenants/" + owner.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": slug, "name": slug})["id"].(string)
	}
	one, two := tenant("one"), tenant("two")
	for _, c := range []struct {
		name string
		path string
		body func(int) any
	}{{"security policy", "/security-policy", policy}, {"retention", "/retention", retention}, {"portal", "/portal", portal}} {
		if v := owner.must(http.StatusOK, "GET", one+c.path, nil)["version"]; v != float64(0) {
			t.Fatalf("%s never saved has version %v", c.name, v)
		}
		if got := put(owner, one+c.path, c.body(1)); got != http.StatusOK {
			t.Errorf("%s, the first saver: %d", c.name, got)
		}
		if got := put(owner, one+c.path, c.body(2)); got != http.StatusPreconditionFailed {
			t.Errorf("%s, the second saver: %d, want 412", c.name, got)
		}
		owner.must(http.StatusOK, "PUT", one+c.path, c.body(3)) // without If-Match nothing is checked

		var wg sync.WaitGroup
		codes := make([]int, 2)
		for i := range codes {
			wg.Go(func() { codes[i] = put(owner, two+c.path, c.body(i)) })
		}
		wg.Wait()
		if codes[0]+codes[1] != http.StatusOK+http.StatusPreconditionFailed {
			t.Errorf("%s, two savers at once: %v, want one 200 and one 412", c.name, codes)
		}
	}

	const settings = "/admin/v1/assistant"
	if v := op.must(http.StatusOK, "GET", settings, nil)["version"]; v != float64(0) {
		t.Fatalf("assistant settings never saved have version %v", v)
	}
	if first, second := send(op, "PATCH", settings, assistant(1)), send(op, "PATCH", settings, assistant(2)); first != http.StatusOK ||
		second != http.StatusPreconditionFailed {
		t.Errorf("assistant settings, two savers: %d and %d, want 200 and 412", first, second)
	}

	req := owner.request("PUT", one+"/retention", retention(1))
	req.Header.Set("If-Match", `"-1"`)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusBadRequest {
		t.Errorf("a negative version: %v %v, want 400", res, err)
	}
}
