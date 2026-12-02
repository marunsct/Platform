// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"container/list"
	"context"
	"net/http"
	"sync"
	"time"
)

// Entitlements, usage and quotas (technical specification §22).

// MeterUsage is one meter's use in its current period.
type MeterUsage struct {
	Meter       string    `json:"meter"` // <app>.<name>
	Period      string    `json:"period"`
	PeriodStart time.Time `json:"period_start"`
	Used        int64     `json:"used"`
	Limit       *int64    `json:"limit"`
	Hard        bool      `json:"hard"`
}

// Plan names a tenant's plan.
type Plan struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TenantEntitlements are a tenant's plan, features and this app's meters.
type TenantEntitlements struct {
	TenantID string          `json:"tenant_id"`
	Plan     *Plan           `json:"plan"` // nil: no plan
	Features map[string]bool `json:"features"`
	Meters   []MeterUsage    `json:"meters"`
	Version  int64           `json:"version"`
}

// Has says whether the tenant's plan turns a feature on.
func (e *TenantEntitlements) Has(feature string) bool { return e != nil && e.Features[feature] }

// Entitlements fetches a tenant's entitlements for the app.
func (c *Client) Entitlements(ctx context.Context, app, tenant string) (*TenantEntitlements, error) {
	var out TenantEntitlements
	if err := c.do(ctx, http.MethodGet, "/v1/apps/"+seg(app)+"/tenants/"+seg(tenant)+"/entitlements", nil, nil, &out, false); err != nil {
		return nil, err
	}
	return &out, nil
}

// Usage is usage to report: Meter is the app's own name (runs), ID makes a retry count once.
type Usage struct {
	ID       string    `json:"id"`
	Meter    string    `json:"meter"`
	Quantity int64     `json:"quantity"`
	Time     time.Time `json:"time,omitzero"` // default: now
}

// RecordUsage reports usage for a tenant (at most 1000 events); it returns "recorded" or "duplicate" per event.
func (c *Client) RecordUsage(ctx context.Context, app, tenant string, events []Usage) (map[string]string, error) {
	var out struct {
		Results []struct{ ID, Status string } `json:"results"`
	}
	if err := c.post(ctx, "/v1/apps/"+seg(app)+"/tenants/"+seg(tenant)+"/usage", map[string]any{"events": events},
		&out); err != nil {
		return nil, err
	}
	res := make(map[string]string, len(out.Results))
	for _, r := range out.Results {
		res[r.ID] = r.Status
	}
	return res, nil
}

// Quota is the answer to a quota consume.
type Quota struct {
	Allowed   bool   `json:"allowed"`
	Meter     string `json:"meter"`
	Used      int64  `json:"used"`
	Limit     *int64 `json:"limit"`
	Remaining *int64 `json:"remaining"`
	Period    string `json:"period"`
	Duplicate bool   `json:"duplicate"`
}

// ConsumeQuota takes u.Quantity of a meter if the tenant's plan allows it, atomically (call it before the work; a
// retry with the same ID gets the first answer and consumes nothing more).
func (c *Client) ConsumeQuota(ctx context.Context, app, tenant string, u Usage) (*Quota, error) {
	var out Quota
	if err := c.post(ctx, "/v1/apps/"+seg(app)+"/tenants/"+seg(tenant)+"/quota:consume", u, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EntitlementCache keeps each tenant's entitlements for TTL (default 30s), so feature checks cost nothing on most
// requests; call Forget on matura.tenant.updated (a plan change) to refresh at once. Entitlements older than TTL are
// returned at once and refreshed beside the caller, so only a tenant the cache does not hold waits for maturad. It is
// safe for concurrent use.
type EntitlementCache struct {
	Client *Client
	App    string
	TTL    time.Duration
	// MaxTenants bounds how many tenants are held (default 10,000); the one asked for longest ago makes room.
	MaxTenants int

	mu     sync.Mutex
	items  map[string]*list.Element // of *cachedEntitlements
	recent list.List                // the tenant asked for last is at the front
}

// cachedEntitlements is one tenant's entry; the cache's mu guards it.
type cachedEntitlements struct {
	tenant   string
	e        *TenantEntitlements // nil: never fetched
	at       time.Time           // when e was fetched
	err      error               // why the last fetch failed; nil after a success
	failedAt time.Time
	inflight chan struct{} // closed when the fetch in flight ends; nil: none
}

const (
	// entitlementBackoff is the longest pause after a failed fetch (TTL when that is shorter).
	entitlementBackoff = 5 * time.Second
	// entitlementTimeout bounds one fetch.
	entitlementTimeout = 10 * time.Second
	defaultMaxTenants  = 10000
)

// Get returns the tenant's entitlements. Cached ones are returned at once, also when they are older than TTL: they are
// then refreshed in the background, one fetch per tenant at a time. While maturad cannot be reached the stale entry is
// returned together with the error of the last fetch, so the app can keep serving, and the next fetch is not made for
// 5 seconds (TTL when shorter). A tenant not held waits for the fetch, or until ctx ends.
func (c *EntitlementCache) Get(ctx context.Context, tenant string) (*TenantEntitlements, error) {
	ttl := c.TTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	c.mu.Lock()
	entry := c.entry(tenant)
	switch {
	case entry.err != nil && time.Since(entry.failedAt) < min(ttl, entitlementBackoff):
		e, err := entry.e, entry.err
		c.mu.Unlock()
		return e, err
	case entry.err == nil && entry.e != nil && time.Since(entry.at) < ttl:
		e := entry.e
		c.mu.Unlock()
		return e, nil
	}
	if entry.inflight == nil {
		c.refresh(ctx, entry)
	}
	if entry.e != nil {
		e, err := entry.e, entry.err
		c.mu.Unlock()
		return e, err
	}
	done := entry.inflight
	c.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return entry.e, entry.err
}

// entry returns the tenant's entry, making one (and room for it) when there is none. c.mu is held.
func (c *EntitlementCache) entry(tenant string) *cachedEntitlements {
	if at := c.items[tenant]; at != nil {
		c.recent.MoveToFront(at)
		return at.Value.(*cachedEntitlements)
	}
	if c.items == nil {
		c.items = map[string]*list.Element{}
	}
	limit := c.MaxTenants
	if limit <= 0 {
		limit = defaultMaxTenants
	}
	for len(c.items) >= limit {
		delete(c.items, c.recent.Remove(c.recent.Back()).(*cachedEntitlements).tenant)
	}
	entry := &cachedEntitlements{tenant: tenant}
	c.items[tenant] = c.recent.PushFront(entry)
	return entry
}

// refresh fetches the entry's entitlements beside the caller, whose cancellation does not fail the fetch for the
// others. c.mu is held. An entry forgotten meanwhile is no longer read, so what arrives for it changes nothing.
func (c *EntitlementCache) refresh(ctx context.Context, entry *cachedEntitlements) {
	done := make(chan struct{})
	entry.inflight = done
	// once: what is held serves meanwhile, and the next fetch comes with the back-off
	ctx, cancel := context.WithTimeout(WithoutRetry(context.WithoutCancel(ctx)), entitlementTimeout)
	client, app := c.Client, c.App
	go func() {
		defer cancel()
		e, err := client.Entitlements(ctx, app, entry.tenant)
		c.mu.Lock()
		defer c.mu.Unlock()
		if entry.err = err; err != nil {
			entry.failedAt = time.Now()
		} else {
			entry.e, entry.at = e, time.Now()
		}
		entry.inflight = nil
		close(done)
	}()
}

// Has checks a feature through the cache (false when unknown).
func (c *EntitlementCache) Has(ctx context.Context, tenant, feature string) bool {
	e, _ := c.Get(ctx, tenant)
	return e.Has(feature)
}

// Forget drops a tenant's cached entitlements: the next Get fetches them again, and waits.
func (c *EntitlementCache) Forget(tenant string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if at := c.items[tenant]; at != nil {
		c.recent.Remove(at)
		delete(c.items, tenant)
	}
}
