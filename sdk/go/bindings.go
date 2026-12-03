// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

// Binding is one tenant's share of one of the app's services (technical specification §7.9). The binding of the
// service "main" is the tenant's placement.
type Binding struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenant_id"`
	AppID         string `json:"app_id"`
	Service       string `json:"service"`
	Kind          string `json:"kind"`    // postgres or valkey
	Mode          string `json:"mode"`    // shared, schema, database or tenant
	Manager       string `json:"manager"` // platform or app
	InstanceID    string `json:"instance_id,omitempty"`
	DatabaseName  string `json:"database_name,omitempty"`
	SchemaName    string `json:"schema_name,omitempty"`
	LocationLabel string `json:"location_label,omitempty"`
	KeyPrefix     string `json:"key_prefix,omitempty"` // valkey
	State         string `json:"state"`                // requested, provisioned, ready, retiring, deleted, failed
	Error         string `json:"error,omitempty"`
	Drift         string `json:"drift,omitempty"` // what Matura's last check found wrong and could not repair
	Dedicated     bool   `json:"dedicated,omitempty"`
	Version       int64  `json:"version"`
}

// BindingCredentials connect to a platform-managed binding, under the key names of the Service Binding
// Specification. Keep them in memory only, and ask again after ExpiresAt or when a login is refused.
type BindingCredentials struct {
	Type       string `json:"type"`
	Provider   string `json:"provider"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	URI        string `json:"uri"`
	Database   string `json:"database,omitempty"` // postgres
	SSLMode    string `json:"sslmode"`
	SearchPath string `json:"search_path,omitempty"`
	// KeyPrefix is what every key and channel of the tenant starts with (valkey); without a tenant, what every one of
	// the app's does.
	KeyPrefix string    `json:"key_prefix,omitempty"`
	Service   string    `json:"service"`
	Mode      string    `json:"mode"`
	ExpiresAt time.Time `json:"expires_at"`
}

var errNoTenant = errors.New("matura: a tenant id is required; AppBindingCredentials asks for the app binding")

func bindingsPath(app string) string { return "/v1/apps/" + seg(app) + "/bindings" }

// Bindings returns the tenant's binding of each of the app's services, "main" first.
func (c *Client) Bindings(ctx context.Context, app, tenant string) ([]Binding, error) {
	var out struct {
		Items []Binding `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, bindingsPath(app), url.Values{"tenant": {tenant}}, nil, &out, false)
	return out.Items, err
}

func (c *Client) bindingCall(ctx context.Context, method, path string, query url.Values, body any) (*Binding, error) {
	var b Binding
	if err := c.do(ctx, method, path, query, body, &b, false); err != nil {
		return nil, err
	}
	return &b, nil
}

// Binding returns the tenant's binding of one service.
func (c *Client) Binding(ctx context.Context, app, tenant, service string) (*Binding, error) {
	return c.bindingCall(ctx, http.MethodGet, bindingsPath(app)+"/"+seg(service), url.Values{"tenant": {tenant}}, nil)
}

// RegisterBinding records storage the app created itself for a service; the binding becomes provisioned.
func (c *Client) RegisterBinding(ctx context.Context, app, tenant, service string,
	s StorageRegistration) (*Binding, error) {
	return c.bindingCall(ctx, http.MethodPut, bindingsPath(app)+"/"+seg(service), nil, struct {
		Tenant string `json:"tenant"`
		StorageRegistration
	}{tenant, s})
}

// BindingReady tells Matura the app migrated the binding's storage and serves it.
func (c *Client) BindingReady(ctx context.Context, app, tenant, service string) (*Binding, error) {
	return c.bindingCall(ctx, http.MethodPost, bindingsPath(app)+"/"+seg(service)+":ready", nil,
		map[string]string{"tenant": tenant})
}

// BindingDeleted tells Matura the app deleted a retiring binding's data. Where an operator registered a check login for
// the service, the binding stays retiring until Matura's own count of the organisation's rows is zero.
func (c *Client) BindingDeleted(ctx context.Context, app, tenant, service string) (*Binding, error) {
	return c.bindingCall(ctx, http.MethodPost, bindingsPath(app)+"/"+seg(service)+":deleted", nil,
		map[string]string{"tenant": tenant})
}

// DeletionReport is the app's own account of what it deleted, sent with PlacementDeletedWithReport and
// BindingDeletedWithReport: names (1 to 64 characters of a-z, 0-9, _, . and -) and how many of each, at most 200. Matura
// shows it as the app's words and never as its own count. Where an operator registered a check login for the service,
// Matura then counts the organisation's rows itself before it believes the app.
type DeletionReport struct {
	Counts map[string]int64 `json:"counts"`
	// MapHash and Runner are optional: the hash of the data map the deletion followed ("sha256:…") and who ran it, "app"
	// or "agent" (`matura data agent` sends both).
	MapHash string `json:"map_hash,omitempty"`
	Runner  string `json:"runner,omitempty"`
}

// BindingDeletedWithReport is BindingDeleted with the app's own account of what it deleted.
func (c *Client) BindingDeletedWithReport(ctx context.Context, app, tenant, service string,
	report DeletionReport) (*Binding, error) {
	return c.bindingCall(ctx, http.MethodPost, bindingsPath(app)+"/"+seg(service)+":deleted", nil,
		struct {
			Tenant string         `json:"tenant"`
			Report DeletionReport `json:"report"`
		}{tenant, report})
}

func (c *Client) bindingLogin(ctx context.Context, app, service string,
	body map[string]string) (*BindingCredentials, error) {
	if body["purpose"] == "" {
		body["purpose"] = PurposeRuntime
	}
	var cr BindingCredentials
	if err := c.post(ctx, bindingsPath(app)+"/"+seg(service)+"/credentials", body, &cr); err != nil {
		return nil, err
	}
	return &cr, nil
}

// BindingCredentials returns the connection of a tenant's platform-managed binding. PurposeMigrate returns the role
// that owns the tables.
func (c *Client) BindingCredentials(ctx context.Context, app, tenant, service,
	purpose string) (*BindingCredentials, error) {
	if tenant == "" {
		return nil, errNoTenant
	}
	return c.bindingLogin(ctx, app, service, map[string]string{"tenant": tenant, "purpose": purpose})
}

// AppBindingCredentials returns the connection of the app binding: what the app's shared tenants use, for work that
// belongs to no tenant. It is not narrowed to any tenant.
func (c *Client) AppBindingCredentials(ctx context.Context, app, service, purpose string) (*BindingCredentials, error) {
	return c.bindingLogin(ctx, app, service, map[string]string{"purpose": purpose})
}
