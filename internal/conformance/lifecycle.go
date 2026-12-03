// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Suspension and revocation (contract §2.2, §6): what the app answers after the signed event, to a token that has not
// expired. Both are opt-in: the manifest says that the app enforces them.

// suspendedRefusal is an answer that turns a suspended organisation away: 401, 403, or the 409 or 423 of a problem
// "tenant-suspended".
func suspendedRefusal(r response) bool {
	if r.err != nil {
		return false
	}
	switch r.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusLocked:
		return true
	}
	return false
}

// readyTenant makes a further tenant (and one user in it) known to the app and returns the principal with a list call
// made for each resource.
func (c *Checker) readyTenant(ctx context.Context, label string) (*principal, error) {
	p := c.newPrincipal(label)
	for _, e := range c.seedEvents(p) {
		id, body := c.event(e.typ, e.subject, e.tenantID, e.object, e.version, e.payload)
		if res := c.postSigned(ctx, id, body); !res.is2xx() {
			return nil, fmt.Errorf("%s: %s, want 2xx", e.typ, res.describe())
		}
	}
	c.made[p.tenantID] = true
	for _, r := range c.working() {
		if _, err := c.chain(ctx, p, r); err != nil {
			return nil, err
		}
		if res := c.call(ctx, r.List, c.token(p, c.perms), "", "", c.vars(p, r)); !res.is2xx() {
			return nil, fmt.Errorf("before the check %s list answered %s, want 2xx", r.Name, res.describe())
		}
	}
	return p, nil
}

// othersStillServed says whether tenant A is served as before: what happens to one tenant must not reach another.
func (c *Checker) othersStillServed(ctx context.Context) []string {
	var bad []string
	for _, r := range c.working() {
		if res := c.call(ctx, r.List, c.token(c.a, c.perms), "", "", c.vars(c.a, r)); !res.is2xx() {
			bad = append(bad, r.Name+" list for tenant A answered "+res.describe()+", want 2xx")
		}
	}
	return bad
}

// suspension suspends a further tenant with a signed event and expects every list to refuse its still-valid token.
func (c *Checker) suspension(ctx context.Context) {
	const g, id = "suspension", "suspension/refused"
	const title = "the still-valid token of a suspended organisation is refused → 401, 403, 409 or 423; another organisation is served"
	if !c.cfg.Manifest.Conformance.EnforcesSuspension {
		c.add(id, g, title, Skip, "conformance.enforces_suspension is not set in the manifest")
		return
	}
	if len(c.working()) == 0 {
		c.add(id, g, title, Skip, "no resource to call")
		return
	}
	s, err := c.readyTenant(ctx, "S")
	if err != nil {
		c.add(id, g, title, Fail, "the tenant could not be made ready: "+err.Error())
		return
	}
	v := c.nextVersion()
	now := c.cfg.Now().UTC().Format(time.RFC3339)
	eid, body := c.event("matura.tenant.suspended", "tenants/"+s.tenantID, s.tenantID, "tenant", v, map[string]any{
		"id": s.tenantID, "slug": s.slug, "name": "Conformance Tenant S", "kind": "company", "status": "suspended",
		"plan": nil, "data_mode_default": "shared", "data_mode": "shared", "version": v, "created_at": now, "updated_at": now,
		"purge_after": nil})
	if res := c.postSigned(ctx, eid, body); !res.is2xx() {
		c.add(id, g, title, Fail, "matura.tenant.suspended: "+res.describe()+", want 2xx")
		return
	}
	var bad []string
	for _, r := range c.working() {
		if res := c.call(ctx, r.List, c.token(s, c.perms), "", "", c.vars(s, r)); !suspendedRefusal(res) {
			bad = append(bad, r.Name+" list for the suspended tenant: "+res.describe()+", want 401, 403, 409 or 423")
		}
	}
	bad = append(bad, c.othersStillServed(ctx)...)
	reason := "every list refused the suspended tenant; tenant A is still served"
	if len(bad) > 0 {
		reason = strings.Join(bad, "; ")
	}
	c.check(id, g, title, len(bad) == 0, reason)
}

// revocation revokes one user's tokens with a signed event and expects the token, not yet expired, to be refused within the
// manifest's bound.
func (c *Checker) revocation(ctx context.Context) {
	const g, id = "revocation", "revocation/refused"
	conf := c.cfg.Manifest.Conformance
	title := fmt.Sprintf("a revoked token is refused within %d seconds → 401 or 403; another person's token is served", conf.RevocationBoundSeconds)
	if !conf.EnforcesRevocation {
		c.add(id, g, "a revoked token is refused within the stated bound → 401 or 403", Skip,
			"conformance.enforces_revocation is not set in the manifest")
		return
	}
	rs := c.working()
	if len(rs) == 0 {
		c.add(id, g, title, Skip, "no resource to call")
		return
	}
	p := c.newPrincipal("R")
	p.tenantID, p.slug, p.wid = c.a.tenantID, c.a.slug, c.a.wid
	for _, e := range c.seedEvents(p)[2:] {
		eid, body := c.event(e.typ, e.subject, e.tenantID, e.object, e.version, e.payload)
		if res := c.postSigned(ctx, eid, body); !res.is2xx() {
			c.add(id, g, title, Fail, "the user could not be added: "+e.typ+": "+res.describe()+", want 2xx")
			return
		}
	}
	token := c.token(p, c.perms)
	for _, r := range rs {
		if res := c.call(ctx, r.List, token, "", "", c.vars(c.a, r)); !res.is2xx() {
			c.add(id, g, title, Fail, "before the revocation "+r.Name+" list: "+res.describe()+", want 2xx")
			return
		}
	}
	now := c.cfg.Now()
	rid := uuid.NewString()
	v := c.nextVersion()
	eid, body := c.event("matura.revocation.created", "revocations/"+rid, "", "revocation", v, map[string]any{
		"id": rid, "user_id": p.userID, "tenant_id": p.tenantID, "not_before": now.UTC().Format(time.RFC3339),
		"created_at": now.UTC().Format(time.RFC3339)})
	if res := c.postSigned(ctx, eid, body); !res.is2xx() {
		c.add(id, g, title, Fail, "matura.revocation.created: "+res.describe()+", want 2xx")
		return
	}
	began := time.Now()
	bound := time.Duration(conf.RevocationBoundSeconds) * time.Second
	var last []string
	for {
		last = last[:0]
		for _, r := range rs {
			if res := c.call(ctx, r.List, token, "", "", c.vars(c.a, r)); !refused(res) {
				last = append(last, r.Name+" list: "+res.describe())
			}
		}
		if len(last) == 0 || time.Since(began) >= bound || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	if len(last) > 0 {
		c.add(id, g, title, Fail, fmt.Sprintf("still accepted %.0f seconds after the event: %s, want 401 or 403",
			time.Since(began).Seconds(), strings.Join(last, "; ")))
		return
	}
	bad := c.othersStillServed(ctx)
	reason := fmt.Sprintf("refused %.1f seconds after the event (bound %d); tenant A's other tokens are still served",
		time.Since(began).Seconds(), conf.RevocationBoundSeconds)
	if len(bad) > 0 {
		reason = strings.Join(bad, "; ")
	}
	c.check(id, g, title, len(bad) == 0, reason)
}
