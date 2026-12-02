// SPDX-License-Identifier: Apache-2.0

package keycloak

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// ListedClient is a client of the realm as ListClients reads it.
type ListedClient struct {
	UUID       string            `json:"id"`
	ClientID   string            `json:"clientId"`
	Enabled    bool              `json:"enabled"`
	Attributes map[string]string `json:"attributes"`
}

func page(first, max int) string {
	return url.Values{"first": {strconv.Itoa(first)}, "max": {strconv.Itoa(max)},
		"briefRepresentation": {"false"}}.Encode()
}

// ListAccounts returns up to max accounts from the first'th on, with their attributes. Keycloak leaves clients'
// service accounts out.
func (c *Client) ListAccounts(ctx context.Context, first, max int) ([]Account, error) {
	var out []Account
	err := c.do(ctx, http.MethodGet, "users?"+page(first, max), nil, &out)
	return out, err
}

// ListClients returns up to max of the realm's clients from the first'th on.
func (c *Client) ListClients(ctx context.Context, first, max int) ([]ListedClient, error) {
	var out []ListedClient
	err := c.do(ctx, http.MethodGet, "clients?"+page(first, max), nil, &out)
	return out, err
}

// DisableClient stops a client from getting tokens and changes nothing else of it.
func (c *Client) DisableClient(ctx context.Context, uuid, clientID string) error {
	return c.do(ctx, http.MethodPut, clientPath(uuid), map[string]any{"clientId": clientID, "enabled": false}, nil)
}
