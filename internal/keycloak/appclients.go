// SPDX-License-Identifier: Apache-2.0

package keycloak

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ClientID is the client maturad itself signs in as.
func (c *Client) ClientID() string { return c.cfg.ClientID }

// AppOwnerAttribute marks a client Matura created for an app: its value is the app's id. maturad changes no client
// that does not carry the id of the app it is applying.
const AppOwnerAttribute = "matura.app"

const (
	pkceAttribute       = "pkce.code.challenge.method"
	postLogoutAttribute = "post.logout.redirect.uris"
	// postLogoutSeparator joins the post-logout redirect URIs in their one attribute.
	postLogoutSeparator = "##"
	// The back-channel logout settings of a client (OIDC Back-Channel Logout 1.0). Matura always asks for the session
	// id in the logout token, so an app can end exactly the sessions of that Keycloak session.
	backchannelURLAttribute     = "backchannel.logout.url"
	backchannelSessionAttribute = "backchannel.logout.session.required"
)

// AppClient is what Matura manages of an app's OpenID Connect client (RL-1).
type AppClient struct {
	ClientID               string
	Name                   string
	Public                 bool
	RedirectURIs           []string // none: the app signs nobody in through a browser
	WebOrigins             []string
	PostLogoutRedirectURIs []string
	// BackchannelLogoutURI is where Keycloak POSTs a logout token; "" for none.
	BackchannelLogoutURI string
}

// ExistingClient is a client as the realm holds it, as far as AppClient is concerned.
type ExistingClient struct {
	UUID                string            `json:"id"`
	ClientID            string            `json:"clientId"`
	Name                string            `json:"name"`
	PublicClient        bool              `json:"publicClient"`
	StandardFlowEnabled bool              `json:"standardFlowEnabled"`
	RedirectURIs        []string          `json:"redirectUris"`
	WebOrigins          []string          `json:"webOrigins"`
	Attributes          map[string]string `json:"attributes"`
	ProtocolMappers     []struct {
		ProtocolMapper string `json:"protocolMapper"`
	} `json:"protocolMappers"`
}

// FindClient returns the realm's client with exactly this client id; ErrNotFound when there is none.
func (c *Client) FindClient(ctx context.Context, clientID string) (ExistingClient, error) {
	var list []ExistingClient
	if err := c.do(ctx, http.MethodGet, "clients?clientId="+url.QueryEscape(clientID), nil, &list); err != nil {
		return ExistingClient{}, err
	}
	for _, x := range list {
		if x.ClientID == clientID {
			return x, nil
		}
	}
	return ExistingClient{}, &Error{Op: "GET clients?clientId", Status: http.StatusNotFound,
		Body: "client " + clientID + " not found"}
}

// Setting is one setting of an app's client that differs from what the manifest asks for.
type Setting struct {
	Name          string
	Before, After any // Before is nil for a client that does not exist yet
}

func sorted(list []string) []string {
	out := append([]string{}, list...)
	slices.Sort(out)
	return slices.Compact(out)
}

func postLogout(e ExistingClient) []string {
	v := e.Attributes[postLogoutAttribute]
	if v == "" {
		return []string{}
	}
	return strings.Split(v, postLogoutSeparator)
}

func (e ExistingClient) hasMapper() bool {
	return slices.ContainsFunc(e.ProtocolMappers, func(m struct {
		ProtocolMapper string `json:"protocolMapper"`
	}) bool {
		return m.ProtocolMapper == MapperID
	})
}

const mapperName = "matura tenant and permissions"

func mapperRep() map[string]any {
	return map[string]any{"name": mapperName, "protocol": "openid-connect", "protocolMapper": MapperID,
		"config": map[string]string{}}
}

// Differences lists the settings Matura manages in which e is not what a asks for, in a fixed order. A nil e is a
// client to be created: every setting is listed.
func (a AppClient) Differences(e *ExistingClient) []Setting {
	var out []Setting
	add := func(name string, before, after any, same bool) {
		switch {
		case e == nil:
			out = append(out, Setting{Name: name, After: after})
		case !same:
			out = append(out, Setting{Name: name, Before: before, After: after})
		}
	}
	var cur ExistingClient
	if e != nil {
		cur = *e
	}
	list := func(name string, before, after []string) {
		before, after = sorted(before), sorted(after)
		add(name, before, after, slices.Equal(before, after))
	}
	add("name", cur.Name, a.Name, cur.Name == a.Name)
	add("public_client", cur.PublicClient, a.Public, cur.PublicClient == a.Public)
	flow := len(a.RedirectURIs) > 0
	add("browser_sign_in", cur.StandardFlowEnabled, flow, cur.StandardFlowEnabled == flow)
	list("redirect_uris", cur.RedirectURIs, a.RedirectURIs)
	list("web_origins", cur.WebOrigins, a.WebOrigins)
	list("post_logout_redirect_uris", postLogout(cur), a.PostLogoutRedirectURIs)
	add("backchannel_logout_uri", cur.Attributes[backchannelURLAttribute], a.BackchannelLogoutURI,
		cur.Attributes[backchannelURLAttribute] == a.BackchannelLogoutURI)
	add("pkce", cur.Attributes[pkceAttribute], "S256", cur.Attributes[pkceAttribute] == "S256")
	add("token_mapper", "", MapperID, e != nil && cur.hasMapper())
	return out
}

// owned are the settings Matura writes, on creation and on every change. Keycloak merges them into the client: what
// is not here stays as it is.
func (a AppClient) owned() map[string]any {
	return map[string]any{
		"clientId": a.ClientID, "name": a.Name, "publicClient": a.Public,
		"standardFlowEnabled": len(a.RedirectURIs) > 0,
		"redirectUris":        sorted(a.RedirectURIs), "webOrigins": sorted(a.WebOrigins),
		"attributes": map[string]string{pkceAttribute: "S256",
			postLogoutAttribute:     strings.Join(a.PostLogoutRedirectURIs, postLogoutSeparator),
			backchannelURLAttribute: a.BackchannelLogoutURI, backchannelSessionAttribute: "true"},
	}
}

// CreateAppClient creates the client of the app with this id: sign-in by authorization code with PKCE only (no
// password grant, implicit flow, service account, device flow or token exchange), no realm roles in its tokens, and
// the Matura token mapper, which is the one mapper maturad's service account may add. It returns the client's
// internal id and, for a confidential client, its secret. ErrConflict when the client id is taken.
func (c *Client) CreateAppClient(ctx context.Context, appID string, a AppClient) (uuid, secret string, err error) {
	rep := a.owned()
	for k, v := range map[string]any{
		"enabled": true, "protocol": "openid-connect", "clientAuthenticatorType": "client-secret",
		"directAccessGrantsEnabled": false, "implicitFlowEnabled": false, "serviceAccountsEnabled": false,
		"fullScopeAllowed": false, "frontchannelLogout": false, "bearerOnly": false,
		"protocolMappers": []map[string]any{mapperRep()},
	} {
		rep[k] = v
	}
	rep["attributes"].(map[string]string)[AppOwnerAttribute] = appID
	if err := c.do(ctx, http.MethodPost, "clients", rep, nil); err != nil {
		return "", "", err
	}
	if uuid, err = c.clientUUID(ctx, a.ClientID); err != nil || a.Public {
		return uuid, "", err
	}
	secret, err = c.clientSecret(ctx, uuid, http.MethodGet)
	return uuid, secret, err
}

// UpdateAppClient makes the managed settings of e what a asks for. A client that becomes confidential gets a new
// secret, which is returned.
func (c *Client) UpdateAppClient(ctx context.Context, e ExistingClient, a AppClient) (secret string, err error) {
	rep := a.owned()
	if !a.Public && e.PublicClient {
		rep["clientAuthenticatorType"] = "client-secret"
	}
	if err := c.do(ctx, http.MethodPut, clientPath(e.UUID), rep, nil); err != nil {
		return "", err
	}
	if !e.hasMapper() {
		if err := c.do(ctx, http.MethodPost, clientPath(e.UUID)+"/protocol-mappers/models", mapperRep(), nil); err != nil {
			return "", err
		}
	}
	if e.PublicClient && !a.Public {
		return c.RotateClientSecret(ctx, e.UUID)
	}
	return "", nil
}
