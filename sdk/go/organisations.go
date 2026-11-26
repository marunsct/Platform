// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"errors"
	"net/http"
)

// MyTenant is one of the organisations of a token's user, as an app's own switcher shows it (contract §2.4). The list
// informs a chooser; Matura decides at every token.
type MyTenant struct {
	ID         string `json:"id"`
	Slug       string `json:"slug"` // name it in matura_tenant
	Name       string `json:"name"`
	Kind       string `json:"kind"`        // company, shared or personal
	Status     string `json:"status"`      // active, suspended, pending_deletion, …
	TenantRole string `json:"tenant_role"` // the user's role in it
	LastUsed   bool   `json:"last_used"`   // the one an app token was last issued for
	AppEnabled bool   `json:"app_enabled"` // whether it enabled this app
	Selectable bool   `json:"selectable"`  // whether a token for this app can be had for it now
	Reason     string `json:"reason"`      // why not: suspended, pending_deletion, app_not_enabled or inactive
	// RequiresMFA: a token for it needs a second factor (redirect with acr_values=2).
	RequiresMFA bool `json:"requires_mfa"`
}

// MyTenants lists the organisations of the user whose access token this app received, with the one used last first
// when it can be chosen, then the other selectable ones, then the rest. It sends the user's token, not the app's
// secret, and answers for the token's app only. An agent's token, delegated ones included, lists its own
// organisation only. A refused token is an *APIError with Status 401.
func (c *Client) MyTenants(ctx context.Context, userToken string) ([]MyTenant, error) {
	if userToken == "" {
		return nil, errors.New("matura: MyTenants needs the user's access token")
	}
	var out struct {
		Items []MyTenant `json:"items"`
	}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+userToken) }
	if err := c.send(ctx, bearer, http.MethodGet, "/v1/me/tenants", nil, nil, &out, false); err != nil {
		return nil, err
	}
	return out.Items, nil
}
