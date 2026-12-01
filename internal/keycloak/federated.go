// SPDX-License-Identifier: Apache-2.0

package keycloak

import (
	"context"
	"net/http"
	"net/url"
	"sort"
)

// The identities of other identity providers linked to an account (Keycloak's federated identities): Google, GitHub,
// or an organisation's own provider (docs/review/2026-11-30-portals-roles-linking.md §3.3). Keycloak makes a link at
// a first sign-in through a provider, or when a signed-in person asks for one (kc_action=idp_link:<alias>); maturad
// reads and removes them with manage-users, which its service account holds.

// FederatedIdentity is one link of an account to an identity provider.
type FederatedIdentity struct {
	Provider string `json:"identityProvider"` // the identity provider's alias in the realm
	UserID   string `json:"userId"`           // the account's id at the provider
	Username string `json:"userName"`         // the provider's name for it (an address for Google, a login for GitHub)
}

func federatedPath(userID string) string {
	return "users/" + url.PathEscape(userID) + "/federated-identity"
}

// FederatedIdentities lists the account's links, by provider alias. ErrNotFound when there is no such account.
func (c *Client) FederatedIdentities(ctx context.Context, userID string) ([]FederatedIdentity, error) {
	var out []FederatedIdentity
	if err := c.do(ctx, http.MethodGet, federatedPath(userID), nil, &out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out, nil
}

// RemoveFederatedIdentity unlinks the account from the provider. ErrNotFound when the account has no such link (or
// there is no such account or provider). Keycloak checks nothing else: callers make sure another way in remains.
func (c *Client) RemoveFederatedIdentity(ctx context.Context, userID, provider string) error {
	return c.do(ctx, http.MethodDelete, federatedPath(userID)+"/"+url.PathEscape(provider), nil, nil)
}
