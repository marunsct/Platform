// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The deletion probe (contract §7, data map guide): an organisation that is being deleted has its records removed by the
// app and the app says so with :deleted. It is destructive for the organisation it deletes, so it is opt-in
// (Config.Deletion) and only ever aimed at an organisation the kit made itself in this run: a fresh one, not the
// tenants A and B, so that the checks that follow are not disturbed. The kit never sends a deletion for an id it did
// not seed; there is no way to name one.

// DefaultDeletionWait is how long the kit waits, after the event, for the records to be gone and for :deleted.
const DefaultDeletionWait = 10 * time.Second

// deletionCalls is what the app said to the kit's stand-in for Matura's :deleted endpoint.
type deletionCalls struct {
	mu    sync.Mutex
	calls map[string][]deletedCall // by organisation id
}

type deletedCall struct {
	counts    map[string]json.Number
	hasReport bool
}

func (d *deletionCalls) get(tid string) []deletedCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]deletedCall(nil), d.calls[tid]...)
}

// serveDeleted answers POST /v1/apps/{app}/placements/{tid}:deleted on the issuer's address, as Matura does (technical
// specification §7.9.4): the app is given the issuer's base as MATURA_URL.
func (c *Checker) serveDeleted() {
	c.deleted = &deletionCalls{calls: map[string][]deletedCall{}}
	slug := c.cfg.Manifest.Slug
	c.cfg.Issuer.mux.HandleFunc("POST /v1/apps/{app}/placements/{rest}", func(w http.ResponseWriter, r *http.Request) {
		tid, ok := strings.CutSuffix(r.PathValue("rest"), ":deleted")
		if !ok || r.PathValue("app") != slug {
			http.NotFound(w, r)
			return
		}
		if _, _, ok := r.BasicAuth(); !ok {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"urn:matura:problem:unauthorized","status":401,"detail":"send the client id and secret"}`)
			return
		}
		var in struct {
			Report *struct {
				Counts map[string]json.Number `json:"counts"`
			} `json:"report"`
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if len(strings.TrimSpace(string(raw))) > 0 {
			if json.Unmarshal(raw, &in) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		call := deletedCall{}
		if in.Report != nil {
			call.hasReport, call.counts = true, in.Report.Counts
		}
		c.deleted.mu.Lock()
		c.deleted.calls[tid] = append(c.deleted.calls[tid], call)
		c.deleted.mu.Unlock()
		writeJSON(w, map[string]any{"tenant_id": tid, "state": "deleted"})
	})
}

// goneAnswer says whether the app's answer to a list shows that the records are gone: 404 or 410 (the organisation or
// the collection no longer exists), or a 2xx that does not hold the marker. A refusal (401, 403, 409, 423) shows
// nothing: the app turns the organisation away and its records cannot be seen.
func goneAnswer(res response, marker string) (gone, refusal bool) {
	switch {
	case res.err != nil:
		return false, false
	case res.status == http.StatusNotFound || res.status == http.StatusGone:
		return true, false
	case suspendedRefusal(res):
		return false, true
	case res.is2xx():
		return !strings.Contains(string(res.body), marker), false
	}
	return false, false
}

type deletionRecord struct {
	r      Resource
	marker string
}

// deletion makes records for a fresh organisation D and for B, sends a signed tenant.deleting for D and expects D's
// records gone through the app's API, :deleted called for D and B's records untouched.
func (c *Checker) deletion(ctx context.Context) {
	const g = "deletion"
	if !c.cfg.Deletion {
		return // opt-in: without the flag the probe is not part of the run, so a report never lists it as passed or skipped
	}
	notCheckable := func(why string) {
		c.add("deletion/records-gone", g, "an organisation being deleted has its records removed", Skip, "not checkable: "+why)
	}
	conf := c.cfg.Manifest.Conformance
	if conf.WebhookPath == "" {
		notCheckable("the manifest has no conformance.webhook_path, so the kit cannot send tenant.deleting")
		return
	}
	if len(c.working()) == 0 {
		notCheckable("no resource to call")
		return
	}
	d, err := c.readyTenant(ctx, "D")
	if err != nil {
		c.add("deletion/records-gone", g, "an organisation being deleted has its records removed", Fail,
			"the organisation to delete could not be made ready: "+err.Error())
		return
	}
	if !c.ownTenant(d) {
		// unreachable: readyTenant records what it seeded. Kept so that no change can aim the event elsewhere.
		notCheckable("the organisation was not made by the kit")
		return
	}

	// records of D and of B, one per resource; a resource whose records cannot be made or seen is not checkable
	var mine, theirs []deletionRecord
	for _, r := range c.working() {
		dm, bm := newMarker(), newMarker()
		if !c.makeRecord(ctx, d, r, dm) {
			c.add("deletion/"+r.Name+"/records-gone", g, r.Name+" records of a deleted organisation are gone", Skip,
				"not checkable: the kit could not create a record as the organisation to delete, or list it")
			continue
		}
		mine = append(mine, deletionRecord{r, dm})
		if c.makeRecord(ctx, c.b, r, bm) {
			theirs = append(theirs, deletionRecord{r, bm})
		}
	}
	if len(mine) == 0 {
		notCheckable("no resource lets the kit create and list a record")
		return
	}

	v := c.nextVersion()
	now := c.cfg.Now().UTC()
	eid, body := c.event("matura.tenant.deleting", "tenants/"+d.tenantID, d.tenantID, "tenant", v, map[string]any{
		"id": d.tenantID, "slug": d.slug, "name": "Conformance Tenant D", "kind": "company", "status": "deleting",
		"plan": nil, "data_mode_default": "shared", "data_mode": "shared", "version": v,
		"created_at": now.Format(time.RFC3339), "updated_at": now.Format(time.RFC3339),
		"purge_after": now.Format(time.RFC3339)})
	if res := c.postSigned(ctx, eid, body); !res.is2xx() {
		c.add("deletion/event", g, "a signed matura.tenant.deleting is answered 2xx", Fail, res.describe()+", want 2xx")
		return
	}
	c.add("deletion/event", g, "a signed matura.tenant.deleting is answered 2xx", Pass, "accepted")

	wait := c.cfg.DeletionWait
	if wait <= 0 {
		wait = DefaultDeletionWait
	}
	deadline := time.Now().Add(wait)
	pending := mine
	var last map[string]string
	refused := map[string]bool{}
	for {
		var still []deletionRecord
		last = map[string]string{}
		for _, rec := range pending {
			res := c.call(ctx, rec.r.List, c.token(d, c.perms), "", "", c.vars(d, rec.r))
			gone, refusal := goneAnswer(res, rec.marker)
			refused[rec.r.Name] = refusal
			if !gone && !refusal {
				still = append(still, rec)
				last[rec.r.Name] = res.describe()
			}
		}
		pending = still
		if len(pending) == 0 || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	left := map[string]bool{}
	for _, rec := range pending {
		left[rec.r.Name] = true
	}
	for _, rec := range mine {
		id, title := "deletion/"+rec.r.Name+"/records-gone", rec.r.Name+" records of a deleted organisation are gone → 404, 410 or a list without them"
		switch {
		case left[rec.r.Name]:
			c.add(id, g, title, Fail, fmt.Sprintf("still listed %s after tenant.deleting (%s)", wait, last[rec.r.Name]))
		case refused[rec.r.Name]:
			c.add(id, g, title, Skip, "not checkable: the app refuses the deleted organisation, so its records cannot be listed any more")
		default:
			c.add(id, g, title, Pass, "the record is no longer listed")
		}
	}

	var bad []string
	for _, rec := range theirs {
		res := c.call(ctx, rec.r.List, c.token(c.b, c.perms), "", "", c.vars(c.b, rec.r))
		if !res.is2xx() || !strings.Contains(string(res.body), rec.marker) {
			bad = append(bad, rec.r.Name+" list for tenant B: "+res.describe()+", want 2xx with B's record")
		}
	}
	bad = append(bad, c.othersStillServed(ctx)...)
	reason := "B's records are still listed; tenant A is still served"
	if len(theirs) == 0 {
		c.add("deletion/others-untouched", g, "another organisation's records are untouched", Skip,
			"not checkable: the kit could not create a record as tenant B")
	} else {
		if len(bad) > 0 {
			reason = strings.Join(bad, "; ")
		}
		c.check("deletion/others-untouched", g, "another organisation's records are untouched", len(bad) == 0, reason)
	}

	c.deletedCalled(ctx, d, deadline)
}

// deletedCalled expects the app to have confirmed the deletion with :deleted, and its report, when it sends one, to say
// zero.
func (c *Checker) deletedCalled(ctx context.Context, d *principal, deadline time.Time) {
	const g, id = "deletion", "deletion/confirmed"
	const title = "the app confirms the deletion with :deleted (a report, when sent, counts zero)"
	if len(c.cfg.Manifest.Services) == 0 {
		c.add(id, g, title, Skip, "not checkable: the manifest names no service, so Matura asks for no confirmation")
		return
	}
	var calls []deletedCall
	for {
		if calls = c.deleted.get(d.tenantID); len(calls) > 0 || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	if len(calls) == 0 {
		c.add(id, g, title, Fail, "no :deleted call reached the kit; start the app with MATURA_URL, MATURA_APP, MATURA_CLIENT_ID "+
			"and MATURA_CLIENT_SECRET as the kit prints them")
		return
	}
	var nonzero []string
	for _, call := range calls {
		for name, n := range call.counts {
			if v, err := n.Int64(); err != nil || v != 0 {
				nonzero = append(nonzero, name+"="+n.String())
			}
		}
	}
	if len(nonzero) > 0 {
		c.add(id, g, title, Fail, ":deleted reported rows left: "+strings.Join(nonzero, ", "))
		return
	}
	c.add(id, g, title, Pass, ":deleted was called for the deleted organisation")
}

// makeRecord creates a record carrying marker as p and expects p's list to show it.
func (c *Checker) makeRecord(ctx context.Context, p *principal, r Resource, marker string) bool {
	res := c.call(ctx, r.Create, c.token(p, c.perms), marker, "", c.vars(p, r))
	if !res.is2xx() {
		return false
	}
	list := c.call(ctx, r.List, c.token(p, c.perms), "", "", c.vars(p, r))
	return list.is2xx() && strings.Contains(string(list.body), marker)
}

// ownTenant says whether the kit seeded p itself in this run: the only organisations a deletion may be sent for.
func (c *Checker) ownTenant(p *principal) bool {
	return p != nil && c.made[p.tenantID] && strings.HasPrefix(p.slug, "conformance-")
}
