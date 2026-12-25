// SPDX-License-Identifier: Apache-2.0

package matura

import (
	"context"
	"strings"
	"time"
)

const (
	logoutEvent = "http://schemas.openid.net/event/backchannel-logout"
	// logoutTokenAge is how old a logout token without exp may be, before the leeway.
	logoutTokenAge = 5 * time.Minute
)

// VerifyLogoutToken checks the logout_token of an OpenID Connect back-channel logout (contract §13.2) and returns the
// Keycloak session it ends: the sid of that session's access tokens (Principal.SessionID). Errors wrap ErrInvalidToken,
// or ErrKeysUnavailable when no signing key could be loaded.
func (v *Verifier) VerifyLogoutToken(ctx context.Context, token string) (sid string, err error) {
	header, c, err := v.signed(ctx, token)
	if err != nil {
		return "", err
	}
	if h, present := header["typ"]; present {
		s, _ := h.(string)
		if !strings.EqualFold(s, "logout+jwt") && !strings.EqualFold(s, "JWT") {
			return "", invalid("not a logout token (header typ %v)", h)
		}
	}
	if typ, present := c["typ"]; present && typ != "Logout" {
		return "", invalid("not a logout token (typ %v)", typ)
	}
	events, _ := c["events"].(map[string]any)
	if _, ok := events[logoutEvent].(map[string]any); !ok {
		return "", invalid("not a logout token (it lacks the event)")
	}
	if _, present := c["nonce"]; present {
		return "", invalid("not a logout token (it has a nonce)")
	}
	if err := v.checkTimesAndParties(c); err != nil {
		return "", err
	}
	iat, ok := c["iat"].(float64)
	if !ok {
		return "", invalid("the token has no %q claim", "iat")
	}
	if _, present := c["exp"]; !present && v.now().Sub(time.Unix(int64(iat), 0)) > logoutTokenAge+v.leeway {
		return "", invalid("token expired")
	}
	if sid, _ = c["sid"].(string); sid == "" {
		return "", invalid("the token has no %q claim", "sid")
	}
	return sid, nil
}
