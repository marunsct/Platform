// SPDX-License-Identifier: Apache-2.0

package maturasignin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	matura "github.com/marunsct/Platform/sdk/go"
)

// realmTime is how long a call to the realm may take.
const realmTime = 10 * time.Second

// realm is what discovery said: the addresses the backend calls, and those the browser is sent to.
type realm struct {
	token, revoke, endSession       string
	browserAuthorize, browserLogout string
	issRequired                     bool // answers at the callback carry iss (RFC 9207)
	verifier                        *matura.Verifier
}

type discoveryCall struct {
	done  chan struct{}
	realm *realm
	err   error
}

// findRealm gives the realm's addresses, reading discovery until it has succeeded once. Requests that come meanwhile
// share one call, which none of them can cancel.
func (k *Kit) findRealm(ctx context.Context) (*realm, error) {
	k.mu.Lock()
	if k.realm != nil {
		defer k.mu.Unlock()
		return k.realm, nil
	}
	call := k.finding
	if call == nil {
		call = &discoveryCall{done: make(chan struct{})}
		k.finding = call
		ctx := context.WithoutCancel(ctx)
		go func() {
			call.realm, call.err = k.discover(ctx)
			k.mu.Lock()
			k.realm, k.finding = call.realm, nil
			k.mu.Unlock()
			close(call.done)
		}()
	}
	k.mu.Unlock()
	select {
	case <-call.done:
		return call.realm, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (k *Kit) discover(ctx context.Context) (*realm, error) {
	base := k.o.InternalIssuer
	if base == "" {
		base = k.o.Issuer
	}
	at := base + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := k.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("maturasignin: discovery: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("maturasignin: discovery: HTTP %d from %s", res.StatusCode, at)
	}
	var d struct {
		Issuer     string `json:"issuer"`
		Authorize  string `json:"authorization_endpoint"`
		Token      string `json:"token_endpoint"`
		Keys       string `json:"jwks_uri"`
		Revoke     string `json:"revocation_endpoint"`
		EndSession string `json:"end_session_endpoint"`
		Iss        bool   `json:"authorization_response_iss_parameter_supported"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&d); err != nil {
		return nil, fmt.Errorf("maturasignin: discovery: %w", err)
	}
	if d.Issuer != k.o.Issuer {
		return nil, fmt.Errorf("maturasignin: %s names the issuer %q, and the setting is %q", at, d.Issuer, k.o.Issuer)
	}
	if d.Authorize == "" || d.Token == "" || d.Keys == "" || d.EndSession == "" {
		return nil, fmt.Errorf("maturasignin: %s lacks an address", at)
	}
	backend := func(found string) string { return backendAddress(found, k.o.Issuer, k.o.InternalIssuer) }
	browser := func(found string) string { return browserAddress(found, k.o.Issuer, k.o.InternalIssuer) }
	v, err := matura.NewVerifier(matura.VerifierOptions{Issuer: k.o.Issuer, Audience: k.o.ClientID, JWKSURL: backend(d.Keys),
		HTTPClient: k.client, Revocations: k.o.Revocations, RolePermissions: k.o.RolePermissions, Now: k.o.Now})
	if err != nil {
		return nil, err
	}
	return &realm{token: backend(d.Token), revoke: backend(d.Revoke), endSession: backend(d.EndSession),
		browserAuthorize: browser(d.Authorize), browserLogout: browser(d.EndSession), issRequired: d.Iss, verifier: v}, nil
}

// post sends a form with the client's fields to an address of the realm. status is 0 when there was no whole answer. It
// is not cancelled with the request: a refresh token that was used must have its answer kept.
func (k *Kit) post(r *http.Request, address string, form url.Values) (status int, body []byte) {
	form.Set("client_id", k.o.ClientID)
	if k.o.ClientSecret != "" {
		form.Set("client_secret", k.o.ClientSecret)
	}
	status, body, err := k.send(context.WithoutCancel(r.Context()), address, form)
	switch {
	case err != nil:
		k.report(r, fmt.Errorf("maturasignin: the realm did not answer: %w", err))
		return 0, nil
	case status < 200 || status > 299:
		k.report(r, fmt.Errorf("maturasignin: %s answered %d%s", address, status, oauthError(body)))
	}
	return status, body
}

func (k *Kit) send(ctx context.Context, address string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := k.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	return res.StatusCode, body, nil
}

var codeRule = regexp.MustCompile(`^[a-z_]{1,40}$`)

// oauthError is the error code of a refusal, for the log.
func oauthError(body []byte) string {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &e)
	out := ""
	for _, s := range []string{e.Error, e.Description} {
		if codeRule.MatchString(s) {
			out += " " + s
		}
	}
	return out
}

var errBadTokens = errors.New("maturasignin: the token answer lacks a token this app accepts")

// readTokens puts a token answer into the session s, whose id, start and end stay. The access token has been verified; an
// error that wraps matura.ErrKeysUnavailable says that it could not be.
func (k *Kit) readTokens(ctx context.Context, rl *realm, body []byte, s record) (*record, *matura.Principal, error) {
	var t struct {
		Access  string  `json:"access_token"`
		Refresh string  `json:"refresh_token"`
		Expires float64 `json:"refresh_expires_in"`
	}
	if json.Unmarshal(body, &t) != nil || t.Access == "" || t.Refresh == "" {
		return nil, nil, errBadTokens
	}
	c, err := rl.verifier.VerifyClaims(ctx, t.Access)
	if err != nil {
		return nil, nil, err
	}
	s.V, s.Access, s.Expires, s.Refresh, s.RefreshExpires, s.SID = 1, t.Access, c.ExpiresAt, t.Refresh, 0, c.SessionID
	if t.Expires > 0 {
		s.RefreshExpires = k.now() + int64(t.Expires)
	}
	return &s, matura.PrincipalFromClaims(c), nil
}
