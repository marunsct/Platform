// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/marunsct/Platform/sdk/go/internal/held"
)

// BindingSource answers how to log in to a tenant's binding of a service: *Client does.
type BindingSource interface {
	BindingCredentials(ctx context.Context, app, tenant, service, purpose string) (*BindingCredentials, error)
}

// TenantKeysOptions configure a TenantKeys. The zero value of every field means its default.
type TenantKeysOptions struct {
	// MaxAge is how long credentials are used without maturad confirming them (60 s, or until expires_at if sooner).
	// They are asked for again beside the callers from three quarters of it on.
	MaxAge time.Duration
	Logger *slog.Logger // for refreshes that failed while credentials held are still used (slog.Default)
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
	cache        held.Cache[BindingCredentials]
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
	t := &TenantKeys{source: source, app: app, service: service}
	t.cache = held.Cache[BindingCredentials]{MaxAge: o.MaxAge, Now: time.Now, Fetch: t.fetch,
		Judge: func(tid string, err error) (bool, time.Duration, error) {
			refusal, passing := ClassifyError(tid, err)
			if refusal != nil {
				return false, refusal.RetryAfter, refusal
			}
			return passing, 0, err
		},
		Changing: func(tid string) error {
			return notReady(tid, "", "the organisation's binding is changing; try again", nil)
		},
		Kept: func(tid string, err error) {
			o.Logger.Warn("matura: cannot refresh credentials, using those held", "tenant", tid, "err", err)
		},
	}
	return t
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
// served (see WriteTenantError). maturad is not asked again about such a tenant for 5 seconds, or until its next event
// (HandleEvent).
func (t *TenantKeys) For(ctx context.Context, tenantID string) (KeySpace, error) {
	tid, err := CanonicalTenantID(tenantID)
	if err != nil {
		return KeySpace{}, err
	}
	cr, err := t.cache.Get(ctx, tid)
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
	t.cache.Expire(tid, func(cr BindingCredentials) bool { return cr.Password == password })
}

// Invalidate forgets what is cached for a tenant, so the next call asks maturad again.
func (t *TenantKeys) Invalidate(tenantID string) {
	tid, err := CanonicalTenantID(tenantID)
	if err != nil {
		return
	}
	t.cache.Forget(tid)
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

func (t *TenantKeys) fetch(ctx context.Context, tid string) (BindingCredentials, time.Time, error) {
	var none BindingCredentials
	// once: credentials already held serve instead, and a caller is waiting
	cr, err := t.source.BindingCredentials(WithoutRetry(ctx), t.app, tid, t.service, PurposeRuntime)
	if err != nil {
		return none, time.Time{}, err
	}
	if cr.Type != "redis" || cr.Mode != "shared" && cr.Mode != "tenant" {
		return none, time.Time{}, fmt.Errorf("%w: the credentials for tenant %s are not a cache's (type %q, mode %q): is the "+
			"service of kind valkey?", ErrNotRouted, tid, cr.Type, cr.Mode)
	}
	if cr.Host == "" || cr.Port <= 0 || cr.Username == "" || cr.Password == "" {
		return none, time.Time{}, fmt.Errorf("%w: the credentials for tenant %s are incomplete", ErrNotRouted, tid)
	}
	// a prefix that does not end with this tenant's id would put its keys among others'
	if !strings.HasSuffix(cr.KeyPrefix, ":"+tid+":") && !strings.HasSuffix(cr.KeyPrefix, ":"+tid+"}:") {
		return none, time.Time{}, fmt.Errorf("%w: the credentials for tenant %s carry another key prefix: %q", ErrNotRouted, tid,
			cr.KeyPrefix)
	}
	return *cr, cr.ExpiresAt, nil
}
