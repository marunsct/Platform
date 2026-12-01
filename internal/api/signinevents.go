// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// How often a failed sign-in is recorded: per account, and for accounts maturad does not know per address and in
// all, so that guessing at the sign-in page cannot fill the audit log (and the installation chain) at will.
const (
	signInFailureRate  = 1.0 / 6 // ten a minute
	signInFailureBurst = 20
)

// signInEvents is POST /internal/v1/sign-in-events: Keycloak's event listener matura-events reports a sign-in, a
// failed one (at the sign-in page, or a token refused after it) or a sign-out, and it is recorded as user.signed_in,
// user.sign_in_failed or user.signed_out in the audit log of the organisations it concerns (store.SignInTargets).
// The listener does not wait for the answer; one it was refused (429) it counts as dropped.
func (s *Server) signInEvents(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Type     string     `json:"type"`
		Time     *time.Time `json:"time"`
		UserID   *uuid.UUID `json:"user_id"`
		ClientID string     `json:"client_id"`
		Tenant   string     `json:"tenant"`
		IP       string     `json:"ip"`
		Error    string     `json:"error"`
		IDPAlias string     `json:"idp_alias"`
	}
	if !decode(w, r, &in) {
		return
	}
	if _, ok := store.SignInActions[in.Type]; !ok {
		problem(w, http.StatusBadRequest, "bad-request", "type must be LOGIN, LOGIN_ERROR, CODE_TO_TOKEN_ERROR or LOGOUT")
		return
	}
	e := store.SignInEvent{Type: in.Type, Time: time.Now(), ClientID: truncateString(in.ClientID, 255),
		Tenant: truncateString(in.Tenant, 100), Error: truncateString(in.Error, 100),
		IDPAlias: truncateString(in.IDPAlias, 100)}
	if in.Time != nil {
		e.Time = *in.Time
	}
	if in.UserID != nil {
		e.UserID = *in.UserID
	}
	// only an address is kept: Keycloak's view of the client, as it saw it behind its own proxies
	if ip, err := netip.ParseAddr(in.IP); err == nil {
		e.IP = ip.String()
	}
	// the installation's portal is signed in to for every organisation; so is a sign-out that names no client, which
	// ends the whole sign-in session
	e.AllTenants = (e.ClientID != "" && e.ClientID == s.invites.ClientID) || (e.Type == "LOGOUT" && e.ClientID == "")
	targets, email, known, err := s.store.SignInTargets(r.Context(), e)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if e.Type == "LOGIN_ERROR" || e.Type == "CODE_TO_TOKEN_ERROR" {
		keys := []string{"user " + e.UserID.String()}
		if !known {
			keys = []string{"address " + e.IP, "unknown accounts"}
		}
		for _, k := range keys {
			if ok, retry := s.signInFailures.Take(k); !ok {
				rateLimited(w, "signin_events", retry)
				return
			}
		}
	}
	if _, err := s.store.RecordSignIn(r.Context(), e, targets, email, known); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// truncateString cuts s to at most n bytes, on a character boundary.
func truncateString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
