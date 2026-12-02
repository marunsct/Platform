// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	staleRetry = 5 * time.Second
	// credentials held are used no longer than this while maturad cannot be reached
	staleLimit = time.Hour
)

// BindingSource answers how to log in to a tenant's binding of a service: *Client does.
type BindingSource interface {
	BindingCredentials(ctx context.Context, app, tenant, service, purpose string) (*BindingCredentials, error)
}

// TenantKeysOptions configure a TenantKeys. The zero value of every field means its default.
type TenantKeysOptions struct {
	MaxAge time.Duration // credentials are asked for again after this (60 s), or at expires_at if sooner
	Logger *slog.Logger  // for refreshes that failed while credentials held are still used (slog.Default)
}

// TenantKeys gives each tenant the names it may use in a "valkey" service of the app (technical specification §7.9.7),
// with the login for them, for whichever client library the app uses. What was fetched for a tenant is only ever used
// for that tenant. It is safe for concurrent use; make one per process.
//
//	keys := matura.NewTenantKeys(client, "notes", "cache", nil)
//	space, err := keys.For(ctx, principal.TenantID)
//	// rdb logs in with space.Credentials (see Login)
//	rdb.Set(ctx, space.Key("greeting"), "hello", time.Minute)
//
// Start every key and channel with Key and Channel. In the shared mode all shared tenants log in as the same user, and
// the prefix these add is the only thing that keeps them apart: a name written by hand reaches another tenant's data.
// In the tenant mode the server refuses it.
type TenantKeys struct {
	source       BindingSource
	app, service string
	opts         TenantKeysOptions
	now          func() time.Time

	mu         sync.Mutex
	entries    map[string]*keyEntry
	generation map[string]uint64
	locks      map[string]chan struct{} // one fetch per tenant at a time
}

type keyEntry struct {
	credentials BindingCredentials
	refreshAt   time.Time // ask maturad again after this
	staleUntil  time.Time // while maturad cannot be reached, usable until this
}

// NewTenantKeys returns the names of the app's service; opts may be nil.
func NewTenantKeys(source BindingSource, app, service string, opts *TenantKeysOptions) *TenantKeys {
	var o TenantKeysOptions
	if opts != nil {
		o = *opts
	}
	if o.MaxAge <= 0 {
		o.MaxAge = time.Minute
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &TenantKeys{source: source, app: app, service: service, opts: o, now: time.Now,
		entries: map[string]*keyEntry{}, generation: map[string]uint64{}, locks: map[string]chan struct{}{}}
}

// KeySpace is one tenant's part of a service: what its keys and channels start with, and how to log in.
type KeySpace struct {
	TenantID    string
	Credentials BindingCredentials
}

// Prefix is what every key and channel of the tenant starts with. On a cluster it is a hash tag, so that the tenant's
// keys share a slot.
func (s KeySpace) Prefix() string { return s.Credentials.KeyPrefix }

// Key is the tenant's key of this name.
func (s KeySpace) Key(name string) string { return s.Credentials.KeyPrefix + name }

// Channel is the tenant's channel of this name.
func (s KeySpace) Channel(name string) string { return s.Credentials.KeyPrefix + name }

// Name is a key or channel without the prefix, for example of a received message's channel; ok is false for one that
// is not this tenant's.
func (s KeySpace) Name(full string) (name string, ok bool) {
	if s.Credentials.KeyPrefix == "" {
		return "", false
	}
	return strings.CutPrefix(full, s.Credentials.KeyPrefix)
}

// Cluster says whether the instance is a cluster.
func (s KeySpace) Cluster() bool { return strings.HasPrefix(s.Credentials.KeyPrefix, "{") }

// Pattern matches all of the tenant's channels, for PSUBSCRIBE: in the tenant mode only, where it is the only pattern
// the server lets the user subscribe to. The shared user may not narrow a pattern to one tenant: subscribe to channels
// by name there.
func (s KeySpace) Pattern() (string, error) {
	if s.Credentials.Mode != "tenant" {
		return "", errors.New("matura: a shared-mode tenant cannot subscribe by pattern: name its channels with Channel")
	}
	return s.Credentials.KeyPrefix + "*", nil
}

// For returns the tenant's key space.
//
// It returns an error wrapping ErrNoTenant, ErrTenantNotReady or ErrTenantSuspended for a tenant that cannot be
// served (see WriteTenantError).
func (t *TenantKeys) For(ctx context.Context, tenantID string) (KeySpace, error) {
	tid, err := CanonicalTenantID(tenantID)
	if err != nil {
		return KeySpace{}, err
	}
	cr, err := t.credentials(ctx, tid)
	if err != nil {
		return KeySpace{}, err
	}
	return KeySpace{TenantID: tid, Credentials: cr}, nil
}

// ForPrincipal is For with the tenant of the context's principal (see Middleware).
func (t *TenantKeys) ForPrincipal(ctx context.Context) (KeySpace, error) {
	p, ok := PrincipalFrom(ctx)
	if !ok {
		return KeySpace{}, ErrNoTenant
	}
	return t.For(ctx, p.TenantID)
}

// Login answers the tenant's user and password when asked, for a client library's credentials callback (go-redis:
// Options.CredentialsProviderContext), so that each new connection logs in with the current password. When the server
// answers WRONGPASS, call Expire with the refused password and connect again. Clients of shared tenants log in as the
// same user: one client, made with any shared tenant's Login, can serve them all, but stops logging in when that
// tenant is suspended, so make a new one with another's then.
func (t *TenantKeys) Login(tenantID string) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		s, err := t.For(ctx, tenantID)
		return s.Credentials.Username, s.Credentials.Password, err
	}
}

// Expire says the server refused this password: maturad is asked again before it is used for another connection.
func (t *TenantKeys) Expire(tenantID, password string) {
	tid, err := CanonicalTenantID(tenantID)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[tid]; e != nil && e.credentials.Password == password {
		e.refreshAt = time.Time{}
	}
}

// Invalidate forgets what is cached for a tenant, so the next call asks maturad again.
func (t *TenantKeys) Invalidate(tenantID string) {
	tid, err := CanonicalTenantID(tenantID)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, tid)
	t.generation[tid]++
}

// HandleEvent takes every Matura event the app receives (webhook or change feed): a tenant's suspension, a binding
// change or the app being disabled then takes effect at once in this process.
func (t *TenantKeys) HandleEvent(e *Event) {
	switch e.Data.Object {
	case "tenant", "binding", "tenant_app":
	default:
		return
	}
	var p struct {
		ID       string `json:"id"`
		TenantID string `json:"tenant_id"`
	}
	if e.Decode(&p) != nil {
		return
	}
	if e.Data.Object == "tenant" {
		p.TenantID = p.ID
	}
	t.Invalidate(p.TenantID)
}

func (t *TenantKeys) fresh(tid string) (BindingCredentials, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[tid]; e != nil && t.now().Before(e.refreshAt) {
		return e.credentials, true
	}
	return BindingCredentials{}, false
}

func (t *TenantKeys) credentials(ctx context.Context, tid string) (BindingCredentials, error) {
	var none BindingCredentials
	if cr, ok := t.fresh(tid); ok {
		return cr, nil
	}
	t.mu.Lock()
	lock := t.locks[tid]
	if lock == nil {
		lock = make(chan struct{}, 1)
		t.locks[tid] = lock
	}
	t.mu.Unlock()
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return none, ctx.Err()
	}
	for range 3 {
		if cr, ok := t.fresh(tid); ok {
			return cr, nil
		}
		t.mu.Lock()
		generation := t.generation[tid]
		t.mu.Unlock()
		cr, err := t.fetch(ctx, tid)
		if err != nil {
			if ctx.Err() != nil { // this caller gave up: that says nothing about the tenant
				return none, err
			}
			return t.failed(tid, err)
		}
		if t.keep(tid, cr, generation) {
			return cr, nil
		}
	}
	return none, notReady(tid, "", "the organisation's binding is changing; try again", nil)
}

func (t *TenantKeys) fetch(ctx context.Context, tid string) (BindingCredentials, error) {
	var none BindingCredentials
	// once: credentials already held serve instead, and a caller is waiting
	cr, err := t.source.BindingCredentials(WithoutRetry(ctx), t.app, tid, t.service, PurposeRuntime)
	if err != nil {
		return none, err
	}
	if cr.Type != "redis" || cr.Mode != "shared" && cr.Mode != "tenant" {
		return none, fmt.Errorf("%w: the credentials for tenant %s are not a cache's (type %q, mode %q): is the "+
			"service of kind valkey?", ErrNotRouted, tid, cr.Type, cr.Mode)
	}
	if cr.Host == "" || cr.Port <= 0 || cr.Username == "" || cr.Password == "" {
		return none, fmt.Errorf("%w: the credentials for tenant %s are incomplete", ErrNotRouted, tid)
	}
	// a prefix that does not end with this tenant's id would put its keys among others'
	if !strings.HasSuffix(cr.KeyPrefix, ":"+tid+":") && !strings.HasSuffix(cr.KeyPrefix, ":"+tid+"}:") {
		return none, fmt.Errorf("%w: the credentials for tenant %s carry another key prefix: %q", ErrNotRouted, tid,
			cr.KeyPrefix)
	}
	return *cr, nil
}

// keep caches an answer, unless the tenant was invalidated since generation was read: the answer may predate it.
func (t *TenantKeys) keep(tid string, cr BindingCredentials, generation uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.generation[tid] != generation {
		return false
	}
	now := t.now()
	left := max(cr.ExpiresAt.Sub(now), 0)
	t.entries[tid] = &keyEntry{credentials: cr, refreshAt: now.Add(min(t.opts.MaxAge, left)),
		staleUntil: now.Add(min(left, staleLimit))}
	return true
}

// failed decides what a failed refresh leaves: the credentials held, when the failure may pass and they have not
// expired, else the error, with nothing of the tenant kept.
func (t *TenantKeys) failed(tid string, err error) (BindingCredentials, error) {
	refusal, passing := ClassifyError(tid, err)
	t.mu.Lock()
	defer t.mu.Unlock()
	if passing {
		now := t.now()
		if e := t.entries[tid]; e != nil && now.Before(e.staleUntil) {
			e.refreshAt = now.Add(min(staleRetry, e.staleUntil.Sub(now)))
			t.opts.Logger.Warn("matura: cannot refresh credentials, using those held", "tenant", tid, "err", err)
			return e.credentials, nil
		}
	}
	delete(t.entries, tid)
	if refusal != nil {
		return BindingCredentials{}, refusal
	}
	return BindingCredentials{}, err
}
