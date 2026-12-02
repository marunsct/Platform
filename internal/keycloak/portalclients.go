// SPDX-License-Identifier: Apache-2.0

package keycloak

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// PortalOwnerAttribute marks the client of an organisation's own portal (docs/review/2026-11-30-portals-roles-linking.md
// §1.3): its value is the organisation's id. maturad changes no client that does not carry the id of the organisation
// it acts for.
const PortalOwnerAttribute = "matura.portal"

// PortalClient is the client of an organisation's own portal: authorisation code with PKCE (S256) only, its web
// origins exactly the portal's origins, Matura's token mapper as its only mapper, no realm roles in its tokens.
type PortalClient struct {
	ClientID               string // matura-portal-<tenant id>
	Name                   string
	TenantID               string
	Public                 bool
	RedirectURIs           []string
	PostLogoutRedirectURIs []string
	WebOrigins             []string
}

func (p PortalClient) rep(enabled bool) map[string]any {
	return map[string]any{
		"clientId": p.ClientID, "name": p.Name, "description": "An organisation's own portal, managed by Matura",
		"enabled": enabled, "protocol": "openid-connect", "publicClient": p.Public,
		"clientAuthenticatorType": "client-secret", "bearerOnly": false, "consentRequired": false,
		"standardFlowEnabled": true, "implicitFlowEnabled": false, "directAccessGrantsEnabled": false,
		"serviceAccountsEnabled": false, "fullScopeAllowed": false, "frontchannelLogout": false,
		"redirectUris": sorted(p.RedirectURIs), "webOrigins": sorted(p.WebOrigins),
		"attributes": map[string]string{
			pkceAttribute:                               "S256",
			postLogoutAttribute:                         strings.Join(p.PostLogoutRedirectURIs, postLogoutSeparator),
			PortalOwnerAttribute:                        p.TenantID,
			"standard.token.exchange.enabled":           "false",
			"oauth2.device.authorization.grant.enabled": "false",
			"oidc.ciba.grant.enabled":                   "false",
		},
	}
}

// ErrNotPortalClient is a client with the portal's client id that maturad did not make for this organisation: it is
// never changed.
var ErrNotPortalClient = errors.New("keycloak: a client with this id exists and is not this organisation's portal")

// CreatePortalClient makes the portal's client, enabled, and returns its internal id and, when confidential, its
// secret. A client already there with this id is taken over only when it carries this organisation's mark (a client
// made by an attempt whose record was not saved); otherwise ErrNotPortalClient.
func (c *Client) CreatePortalClient(ctx context.Context, p PortalClient) (uuid, secret string, err error) {
	rep := p.rep(true)
	rep["protocolMappers"] = []map[string]any{mapperRep()}
	err = c.do(ctx, http.MethodPost, "clients", rep, nil)
	if errors.Is(err, ErrConflict) {
		return c.adoptPortalClient(ctx, p)
	}
	if err != nil {
		return "", "", err
	}
	if uuid, err = c.clientUUID(ctx, p.ClientID); err != nil || p.Public {
		return uuid, "", err
	}
	secret, err = c.clientSecret(ctx, uuid, http.MethodGet)
	return uuid, secret, err
}

func (c *Client) adoptPortalClient(ctx context.Context, p PortalClient) (uuid, secret string, err error) {
	e, err := c.ownPortalClient(ctx, p)
	if err != nil {
		return "", "", err
	}
	if err := c.updatePortalClient(ctx, e, p, true); err != nil {
		return "", "", err
	}
	if p.Public {
		return e.UUID, "", nil
	}
	secret, err = c.RotateClientSecret(ctx, e.UUID) // whoever saw the old one is not this caller
	return e.UUID, secret, err
}

// ownPortalClient finds the portal's client, refusing one without this organisation's mark.
func (c *Client) ownPortalClient(ctx context.Context, p PortalClient) (ExistingClient, error) {
	e, err := c.FindClient(ctx, p.ClientID)
	if err != nil {
		return e, err
	}
	if p.TenantID == "" || e.Attributes[PortalOwnerAttribute] != p.TenantID {
		return e, ErrNotPortalClient
	}
	return e, nil
}

// UpdatePortalClient makes the portal's client what p says, enabled or not. A client that becomes confidential gets
// a new secret, which is returned. ErrNotFound when the client is gone, ErrNotPortalClient when it is not this
// organisation's.
func (c *Client) UpdatePortalClient(ctx context.Context, p PortalClient, enabled bool) (secret string, err error) {
	e, err := c.ownPortalClient(ctx, p)
	if err != nil {
		return "", err
	}
	if err := c.updatePortalClient(ctx, e, p, enabled); err != nil {
		return "", err
	}
	if e.PublicClient && !p.Public {
		return c.RotateClientSecret(ctx, e.UUID)
	}
	return "", nil
}

func (c *Client) updatePortalClient(ctx context.Context, e ExistingClient, p PortalClient, enabled bool) error {
	if err := c.do(ctx, http.MethodPut, clientPath(e.UUID), p.rep(enabled), nil); err != nil {
		return err
	}
	if !e.hasMapper() {
		return c.do(ctx, http.MethodPost, clientPath(e.UUID)+"/protocol-mappers/models", mapperRep(), nil)
	}
	return nil
}

// RotatePortalSecret gives the portal's confidential client a new secret; the old one stops at once.
func (c *Client) RotatePortalSecret(ctx context.Context, p PortalClient) (string, error) {
	e, err := c.ownPortalClient(ctx, p)
	if err != nil {
		return "", err
	}
	return c.RotateClientSecret(ctx, e.UUID)
}
