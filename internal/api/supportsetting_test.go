// SPDX-License-Identifier: Apache-2.0

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/ids"
)

type supportCase struct {
	t         *testing.T
	op, ann   client
	tid, base string
	admin     string
	pool      *pgxpool.Pool
}

func supportTenant(t *testing.T, setting string) supportCase {
	t.Helper()
	srv, _, _, pool := setupPool(t)
	c := supportCase{t: t, pool: pool, op: client{t: t, srv: srv, user: ids.New(), op: true},
		ann: client{t: t, srv: srv, user: ids.New()}}
	c.tid = c.ann.must(http.StatusCreated, "POST", "/v1/tenants", map[string]any{"slug": "acme", "name": "Acme"})["id"].(string)
	c.base, c.admin = "/v1/tenants/"+c.tid, "/admin/v1/tenants/"+c.tid+"/support-access"
	c.set(setting)
	return c
}

func (c supportCase) set(setting string) {
	c.t.Helper()
	c.ann.must(http.StatusOK, "PATCH", c.base, map[string]any{"support_access": setting})
}

func (c supportCase) request() map[string]any {
	c.t.Helper()
	return c.op.must(http.StatusCreated, "POST", c.admin, map[string]any{"reason": "ticket 7", "duration_minutes": 60})
}

// reads says whether the operator can open the organisation.
func (c supportCase) reads() bool {
	c.t.Helper()
	code, out := c.op.do("GET", c.base+"/members", nil)
	switch {
	case code == http.StatusOK:
		return true
	case code == http.StatusForbidden && out["type"] == "https://matura.dev/problems/support-access-required":
		return false
	}
	c.t.Fatalf("reading with support access: %d %v", code, out)
	return false
}

func (c supportCase) listed(id string) map[string]any {
	c.t.Helper()
	for _, it := range c.ann.must(http.StatusOK, "GET", c.base+"/support-access", nil)["items"].([]any) {
		if it := it.(map[string]any); it["id"] == id {
			return it
		}
	}
	c.t.Fatalf("request %s is not listed", id)
	return nil
}

// sql changes rows as nothing in the API would, say to stand for a grant made by an earlier release.
func (c supportCase) sql(q string, args ...any) {
	c.t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, c.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('matura.scope', 'operator', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, q, args...)
		return err
	}); err != nil {
		c.t.Fatal(err)
	}
}

// TestSupportAccessOffEndsGrants: an owner who turns support access off ends what is running and what is waiting,
// and the tenant's record says so (TS10).
func TestSupportAccessOffEndsGrants(t *testing.T) {
	for name, setting := range map[string]string{"started without approval": "allowed", "approved by an owner": "approval"} {
		t.Run(name, func(t *testing.T) {
			c := supportTenant(t, setting)
			id := c.request()["id"].(string)
			if setting == "approval" {
				c.ann.must(http.StatusOK, "POST", c.base+"/support-access/"+id+":approve", nil)
			}
			if !c.reads() {
				t.Fatal("no access before")
			}
			c.set("off")
			if c.reads() {
				t.Fatal("the operator still reads the organisation")
			}
			if got := c.listed(id); got["state"] != "revoked" || got["ended_by"] != c.ann.user.String() || got["ended_at"] == nil {
				t.Fatalf("the grant: %v", got)
			}
			if acts, _ := auditActions(t, c.op, c.tid, "support_access.revoked"); len(acts) != 1 {
				t.Fatalf("audited: %v", acts)
			}
			// turning it on again brings nothing back
			c.set("allowed")
			if c.reads() {
				t.Fatal("the ended grant came back")
			}
		})
	}
	t.Run("a pending request", func(t *testing.T) {
		c := supportTenant(t, "approval")
		id := c.request()["id"].(string)
		c.set("off")
		if got := c.listed(id); got["state"] != "revoked" {
			t.Fatalf("the request: %v", got)
		}
		c.set("approval")
		c.ann.must(http.StatusConflict, "POST", c.base+"/support-access/"+id+":approve", nil)
		if c.reads() {
			t.Fatal("access without approval")
		}
	})
}

// TestSupportAccessNeedsApprovalAgain: going back to asking for approval ends what started without it; what an owner
// approved goes on.
func TestSupportAccessNeedsApprovalAgain(t *testing.T) {
	c := supportTenant(t, "approval")
	approved := c.request()["id"].(string)
	c.ann.must(http.StatusOK, "POST", c.base+"/support-access/"+approved+":approve", nil)
	c.set("allowed")
	auto := c.request()["id"].(string)
	c.set("approval")
	if got := c.listed(auto); got["state"] != "revoked" {
		t.Fatalf("started without approval: %v", got)
	}
	if got := c.listed(approved); got["state"] != "active" || !c.reads() {
		t.Fatalf("approved: %v", got)
	}
	c.ann.must(http.StatusOK, "POST", c.base+"/support-access/"+approved+":revoke", nil)
	if c.reads() {
		t.Fatal("access that no owner approved")
	}
}

// TestSupportAccessFollowsTheSetting: a grant the setting no longer allows, however it came to be in the database,
// gives nothing and cannot be approved.
func TestSupportAccessFollowsTheSetting(t *testing.T) {
	c := supportTenant(t, "allowed")
	c.request()
	c.sql(`UPDATE tenant SET support_access = 'off' WHERE id = $1`, c.tid)
	if c.reads() {
		t.Error("read with support access off")
	}
	c.sql(`UPDATE tenant SET support_access = 'approval' WHERE id = $1`, c.tid)
	if c.reads() {
		t.Error("read with a grant no owner approved")
	}
	pending := c.request()["id"].(string)
	c.sql(`UPDATE tenant SET support_access = 'off' WHERE id = $1`, c.tid)
	c.ann.problem(http.StatusForbidden, "support-access-off", "POST", c.base+"/support-access/"+pending+":approve", nil)
}

// TestSupportAccessRequestWhileTurningOff: a request that arrives while the owner turns support access off does not
// slip in as a grant.
func TestSupportAccessRequestWhileTurningOff(t *testing.T) {
	c := supportTenant(t, "allowed")
	code := whileTenantLocked(t, c.pool, c.tid, func(exec func(string, ...any)) {
		exec(`UPDATE tenant SET support_access = 'off' WHERE id = $1`, c.tid)
	}, func() int {
		code, _ := c.op.do("POST", c.admin, map[string]any{"reason": "ticket 7", "duration_minutes": 60})
		return code
	})
	if code != http.StatusForbidden {
		t.Errorf("the request: %d", code)
	}
	if l := c.ann.must(http.StatusOK, "GET", c.base+"/support-access", nil)["items"].([]any); len(l) != 0 {
		t.Errorf("a grant was recorded: %v", l)
	}
}
