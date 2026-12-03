// SPDX-License-Identifier: Apache-2.0

package store

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// AuthClaims is the manifest's `auth.claims` block (P5): the names under which an app that already reads roles or
// permissions from its token finds them. Matura keeps issuing its own claims (`roles`, `perms`); a name given here
// adds a copy under that name, so an app with a generic OIDC login needs no code to read them.
type AuthClaims struct {
	// Roles is the claim that lists the person's roles in the app (names, as in `roles`).
	Roles string `json:"roles,omitempty"`
	// Permissions is the claim that lists the person's permissions in the app. It is always the full list, inline;
	// Matura then never issues `perms_ref` to this app, however many permissions the person holds.
	Permissions string `json:"permissions,omitempty"`
}

// Bounds that keep a token near 2 KB (contract §2): the names of all the app's roles, and of all its permissions,
// each name counted with the quotes and comma around it. A claim is issued twice (Matura's own and the named one), so
// the bounds are what a worst-case person holds, not what is typical.
const (
	maxClaimNameLen    = 40
	maxRolesClaimBytes = 300
	maxPermsClaimBytes = 600
	maxBackchannelURL  = 2000
)

var claimNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_:-]*$`)

// reservedClaims are the names no manifest may issue: Matura's own, and every claim a token or Keycloak already
// uses for something else (RFC 7519, OIDC core, Keycloak's own).
var reservedClaims = []string{
	// Matura's (contract §2)
	"tid", "tenant", "wid", "troles", "roles", "perms", "perms_ref", "ver", "pmode", "kind", "act",
	// registered and OIDC
	"iss", "sub", "aud", "exp", "nbf", "iat", "jti", "typ", "azp", "sid", "scope", "scp", "acr", "amr", "auth_time",
	"nonce", "at_hash", "c_hash", "cnf", "client_id", "session_state", "events", "email", "email_verified", "name",
	"preferred_username", "given_name", "family_name", "locale", "updated_at", "address", "phone_number",
	// Keycloak's
	"realm_access", "resource_access", "allowed-origins", "allowed_origins", "sub_jwk", "client_session",
}

// ReservedClaim says whether a claim name belongs to Matura, to the token standards or to Keycloak.
func ReservedClaim(name string) bool {
	return slices.Contains(reservedClaims, strings.ToLower(name))
}

// ValidClaimName says whether name may be a claim an app asks for: letters, digits, "_", "-" and ":" only (no dots, as
// Keycloak reads a dot as a nested claim), starting with a letter or "_", and not reserved.
func ValidClaimName(name string) bool {
	return len(name) <= maxClaimNameLen && claimNamePattern.MatchString(name) && !ReservedClaim(name)
}

// claimsAsked returns the claim names the manifest asks for; "" for one it does not.
func (m Manifest) claimsAsked() (roles, perms string) {
	if m.Auth.Claims == nil {
		return "", ""
	}
	return m.Auth.Claims.Roles, m.Auth.Claims.Permissions
}

func listBytes(names []string) int {
	n := 0
	for _, s := range names {
		n += len(s) + 3
	}
	return n
}

// normalizeAuthExtras validates auth.claims and auth.backchannel_logout_uri.
func (m *Manifest) normalizeAuthExtras() error {
	if c := m.Auth.Claims; c != nil {
		c.Roles, c.Permissions = strings.TrimSpace(c.Roles), strings.TrimSpace(c.Permissions)
		if *c == (AuthClaims{}) {
			m.Auth.Claims = nil
		}
	}
	if c := m.Auth.Claims; c != nil {
		for field, name := range map[string]string{"roles": c.Roles, "permissions": c.Permissions} {
			switch {
			case name == "":
			case ReservedClaim(name):
				return invalid("auth.claims.%s: %q is a claim name that Matura, the token standards or Keycloak already use", field, name)
			case len(name) > maxClaimNameLen || !claimNamePattern.MatchString(name):
				return invalid("auth.claims.%s: %q must be at most %d characters of letters, digits, _, - or :, "+
					"starting with a letter or _ (no dots)", field, name, maxClaimNameLen)
			}
		}
		if c.Roles != "" && strings.EqualFold(c.Roles, c.Permissions) {
			return invalid("auth.claims: roles and permissions need different claim names")
		}
		if c.Roles != "" {
			names := make([]string, len(m.Roles))
			for i, r := range m.Roles {
				names[i] = r.Name
			}
			if n := listBytes(names); n > maxRolesClaimBytes {
				return invalid("auth.claims.roles: the app's role names take %d bytes of a token, more than the %d that keep "+
					"it near 2 KB; shorten or merge roles", n, maxRolesClaimBytes)
			}
		}
		if c.Permissions != "" {
			names := make([]string, len(m.Permissions))
			for i, p := range m.Permissions {
				names[i] = p.Name
			}
			if n := listBytes(names); n > maxPermsClaimBytes {
				return invalid("auth.claims.permissions: the app's permission names take %d bytes of a token, more than the "+
					"%d that keep it near 2 KB; the list is always inline here, so shorten the names or drop permissions "+
					"(or let the app read perms_ref)", n, maxPermsClaimBytes)
			}
		}
	}
	m.Auth.BackchannelLogoutURI = strings.TrimSpace(m.Auth.BackchannelLogoutURI)
	if raw := m.Auth.BackchannelLogoutURI; raw != "" {
		if err := validBackchannelURL(raw); err != nil {
			return err
		}
	}
	return nil
}

// validBackchannelURL is the rule for webhook addresses: https (plain http only in a development installation), no
// credentials, no fragment. Whether the address is private is not decided here but when the manifest is applied
// (handlers.go): Keycloak, not maturad, makes the call, so maturad holds the address to the installation's outbound
// policy (MATURA_OUTBOUND_ALLOW) before it is given to the client.
func validBackchannelURL(raw string) error {
	if len(raw) > maxBackchannelURL {
		return invalid("auth.backchannel_logout_uri is longer than %d characters", maxBackchannelURL)
	}
	if err := validWebhookURL(raw, AllowHTTPWebhooks); err != nil {
		return invalid("auth.backchannel_logout_uri: %s", strings.TrimPrefix(err.Error(), "webhook url "))
	}
	if u, _ := url.Parse(raw); u.Fragment != "" {
		return invalid("auth.backchannel_logout_uri may not hold a fragment")
	}
	return nil
}

// ExtraClaims are the claims an app's manifest asks for, filled from the claims Matura issues: the roles and the
// permissions under the names the app reads. Empty when the manifest asks for none.
func (m Manifest) ExtraClaims(roles, perms []string) map[string]any {
	rn, pn := m.claimsAsked()
	if rn == "" && pn == "" {
		return nil
	}
	out := map[string]any{}
	if rn != "" && ValidClaimName(rn) {
		out[rn] = nonNilStrings(roles)
	}
	if pn != "" && ValidClaimName(pn) {
		out[pn] = nonNilStrings(perms)
	}
	return out
}

// AsksPermsInline says whether the app's token always carries its permissions inline, never as perms_ref.
func (m Manifest) AsksPermsInline() bool {
	_, pn := m.claimsAsked()
	return pn != ""
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
