// SPDX-License-Identifier: Apache-2.0

package keycloak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/google/uuid"
)

// Session is one of a user's Keycloak SSO sessions (a browser or device that signed in).
type Session struct {
	ID         string
	UserID     string
	IPAddress  string
	Started    time.Time
	LastAccess time.Time
	RememberMe bool
	Clients    []string // client ids of the apps used in the session, sorted
}

type sessionRep struct {
	ID         string            `json:"id"`
	UserID     string            `json:"userId"`
	IPAddress  string            `json:"ipAddress"`
	Start      int64             `json:"start"`
	LastAccess int64             `json:"lastAccess"`
	RememberMe bool              `json:"rememberMe"`
	Clients    map[string]string `json:"clients"`
}

// UserSessions lists the user's active SSO sessions, most recently used first.
func (c *Client) UserSessions(ctx context.Context, userID string) ([]Session, error) {
	var reps []sessionRep
	if err := c.do(ctx, http.MethodGet, "users/"+url.PathEscape(userID)+"/sessions", nil, &reps); err != nil {
		return nil, err
	}
	out := make([]Session, 0, len(reps))
	for _, r := range reps {
		s := Session{ID: r.ID, UserID: r.UserID, IPAddress: r.IPAddress, Started: time.UnixMilli(r.Start).UTC(),
			LastAccess: time.UnixMilli(r.LastAccess).UTC(), RememberMe: r.RememberMe, Clients: []string{}}
		for _, clientID := range r.Clients {
			s.Clients = append(s.Clients, clientID)
		}
		sort.Strings(s.Clients)
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastAccess.After(out[j].LastAccess) })
	return out, nil
}

// DeleteSession ends one SSO session; its refresh tokens stop working. Callers check the session is the user's.
func (c *Client) DeleteSession(ctx context.Context, sessionID string) error {
	return c.do(ctx, http.MethodDelete, "sessions/"+url.PathEscape(sessionID), nil, nil)
}

// LogoutUser ends every session of the user, sending back-channel logout to clients that asked for it.
func (c *Client) LogoutUser(ctx context.Context, userID string) error {
	return c.do(ctx, http.MethodPost, "users/"+url.PathEscape(userID)+"/logout", nil, nil)
}

// Credential types Keycloak uses for second factors.
const (
	CredentialPassword     = "password"
	CredentialOTP          = "otp"
	CredentialWebAuthn     = "webauthn"              // security key or passkey as second factor
	CredentialPasskey      = "webauthn-passwordless" // passkey sign-in
	CredentialRecoveryCode = "recovery-authn-codes"
)

// IsSecondFactor says whether a credential type counts as multi-factor.
func IsSecondFactor(typ string) bool {
	switch typ {
	case CredentialOTP, CredentialWebAuthn, CredentialPasskey, CredentialRecoveryCode:
		return true
	}
	return false
}

// Credential is a stored credential's metadata; secrets never leave Keycloak.
type Credential struct {
	ID      string
	Type    string
	Label   string
	Created time.Time
}

// Credentials lists the user's credentials.
func (c *Client) Credentials(ctx context.Context, userID string) ([]Credential, error) {
	var reps []struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		UserLabel   string `json:"userLabel"`
		CreatedDate int64  `json:"createdDate"`
	}
	if err := c.do(ctx, http.MethodGet, "users/"+url.PathEscape(userID)+"/credentials", nil, &reps); err != nil {
		return nil, err
	}
	out := make([]Credential, 0, len(reps))
	for _, r := range reps {
		out = append(out, Credential{ID: r.ID, Type: r.Type, Label: r.UserLabel,
			Created: time.UnixMilli(r.CreatedDate).UTC()})
	}
	return out, nil
}

// HasRealmRole says whether the account holds the realm role: assigned to it, through a composite role or through a
// group. ErrNotFound when there is no such account.
func (c *Client) HasRealmRole(ctx context.Context, userID, role string) (bool, error) {
	var roles []struct {
		Name string `json:"name"`
	}
	if err := c.do(ctx, http.MethodGet, "users/"+url.PathEscape(userID)+"/role-mappings/realm/composite", nil,
		&roles); err != nil {
		return false, err
	}
	for _, r := range roles {
		if r.Name == role {
			return true, nil
		}
	}
	return false, nil
}

// realmRole is a realm role as Keycloak's role-mapping calls take it: by id and name.
type realmRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AddRealmRole gives the account the realm role. ErrNotFound when the realm has no such role to give, or the account
// already holds it (ask HasRealmRole first).
func (c *Client) AddRealmRole(ctx context.Context, userID, role string) error {
	return c.changeRealmRole(ctx, http.MethodPost, userID, "/available", role, "is not one this account can be given")
}

// RemoveRealmRole takes the realm role from the account. ErrNotFound when the role is not assigned to the account
// itself; one that a group or a composite role gives stays.
func (c *Client) RemoveRealmRole(ctx context.Context, userID, role string) error {
	return c.changeRealmRole(ctx, http.MethodDelete, userID, "", role, "is not assigned to this account")
}

// changeRealmRole finds the role in one of the account's lists, which maturad may read without a right to the realm's
// roles, and adds or removes it.
func (c *Client) changeRealmRole(ctx context.Context, method, userID, list, role, missing string) error {
	path := "users/" + url.PathEscape(userID) + "/role-mappings/realm"
	var roles []realmRole
	if err := c.do(ctx, http.MethodGet, path+list, nil, &roles); err != nil {
		return err
	}
	for _, r := range roles {
		if r.Name == role {
			return c.do(ctx, method, path, []realmRole{r}, nil)
		}
	}
	return fmt.Errorf("%w: the realm role %q %s", ErrNotFound, role, missing)
}

// DeleteCredential removes one credential of the user.
func (c *Client) DeleteCredential(ctx context.Context, userID, credentialID string) error {
	return c.do(ctx, http.MethodDelete,
		"users/"+url.PathEscape(userID)+"/credentials/"+url.PathEscape(credentialID), nil, nil)
}

// ResetSecondFactors removes every OTP, WebAuthn, passkey and recovery-code credential of the user and ends their
// sessions. It returns how many credentials it removed.
func (c *Client) ResetSecondFactors(ctx context.Context, userID string) (int, error) {
	creds, err := c.Credentials(ctx, userID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, cr := range creds {
		if !IsSecondFactor(cr.Type) {
			continue
		}
		if err := c.DeleteCredential(ctx, userID, cr.ID); err != nil && !isNotFound(err) {
			return n, err
		}
		n++
	}
	return n, c.LogoutUser(ctx, userID)
}

// DeleteUser removes the user's Keycloak account (credentials, sessions, identity-provider links). A user that is
// already gone is not an error. It implements api.UserDirectory for erasure (TS17).
func (c *Client) DeleteUser(ctx context.Context, id uuid.UUID) error {
	if err := c.do(ctx, http.MethodDelete, "users/"+url.PathEscape(id.String()), nil, nil); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}
