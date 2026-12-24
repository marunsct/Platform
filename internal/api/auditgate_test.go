// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/marunsct/Platform/internal/ids"
)

// TestAuditWorkIsBounded: one full verification and one export at a time per chain, and four of a kind in the
// installation; whoever comes too many is 429 with Retry-After at once, while the stored result is still answered.
func TestAuditWorkIsBounded(t *testing.T) {
	srv, _, _, pool := setupPool(t)
	su := superuser(t, pool)
	ctx := context.Background()
	op := client{t: t, srv: srv, user: ids.New(), op: true}
	owner := client{t: t, srv: srv, user: ids.New()}
	op.must(http.StatusOK, "GET", "/admin/v1/stats", nil) // known, so that signing in writes nothing below
	var orgs []string
	for i := range 5 {
		orgs = append(orgs, "/v1/tenants/"+owner.must(http.StatusCreated, "POST", "/v1/tenants",
			map[string]any{"slug": fmt.Sprint("org-", i), "name": "Org"})["id"].(string))
	}
	if _, err := su.Exec(ctx, `UPDATE audit_chain SET verified_seq = seq, verified_hash = encode(hash, 'hex'), verified_ok = true,
		verified_at = now()`); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		code  int
		retry string
	}
	// all sends the requests at once while the events are locked, so that none of those let in can finish, and
	// returns how many were refused; then it lets the rest finish
	all := func(what string, refused int, by client, paths ...string) {
		t.Helper()
		tx, err := su.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `LOCK TABLE audit_event IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		answers := make(chan answer, len(paths))
		for _, p := range paths {
			go func() {
				res, err := http.DefaultClient.Do(by.request("GET", p, nil))
				if err != nil {
					t.Error(err)
					answers <- answer{}
					return
				}
				defer res.Body.Close()
				answers <- answer{res.StatusCode, res.Header.Get("Retry-After")}
			}()
		}
		for range refused {
			var a answer
			select {
			case a = <-answers:
			case <-time.After(3 * time.Second):
			}
			if a.code != http.StatusTooManyRequests || a.retry == "" {
				t.Errorf("%s: %+v, want 429 with Retry-After", what, a)
			}
		}
		if what == "verifications of one chain" {
			owner.must(http.StatusOK, "GET", orgs[0]+"/audit:verify", nil) // what is stored costs nothing
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		for range len(paths) - refused {
			if a := <-answers; !t.Failed() && a.code != http.StatusOK {
				t.Errorf("%s: one that was let in: %+v", what, a)
			}
		}
	}
	const verify, export = "/audit:verify?full=true", "/audit/export"
	all("verifications of one chain", 2, owner, orgs[0]+verify, orgs[0]+verify, orgs[0]+verify)
	all("exports of one chain", 1, owner, orgs[0]+export, orgs[0]+export)
	all("a verification and an export of one chain", 0, owner, orgs[0]+verify, orgs[0]+export)
	all("verifications in the installation", 1, owner, orgs[0]+verify, orgs[1]+verify, orgs[2]+verify, orgs[3]+verify, orgs[4]+verify)
	all("exports in the installation", 1, owner, orgs[0]+export, orgs[1]+export, orgs[2]+export, orgs[3]+export, orgs[4]+export)
	all("the installation's chain", 2, op, "/admin/v1/audit:verify?full=true", "/admin/v1/audit:verify?full=true",
		"/admin/v1/audit/export", "/admin/v1/audit/export")
	owner.must(http.StatusOK, "GET", orgs[0]+verify, nil) // and all have given their place back
}
