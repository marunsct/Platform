// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/store"
)

// How often a failed sign-in is recorded: per account, and for accounts maturad does not know per address and in
// all, so that guessing at the sign-in page cannot fill the audit log (and the installation chain) at will.
const (
	signInFailureRate  = 1.0 / 6 // ten a minute
	signInFailureBurst = 20
)

// maxSignInEvents is how many events one post may hold.
const maxSignInEvents = 100

// signInPostTime is how long one post is worked on: the listener waits for the answer, and sends again what a post it
// got no answer to held.
var signInPostTime = 5 * time.Second

// signInReport is one element of a post: an event, or how many events before it were lost in Keycloak.
type signInReport struct {
	Type     string     `json:"type"`
	Time     *time.Time `json:"time"`
	UserID   *uuid.UUID `json:"user_id"`
	ClientID string     `json:"client_id"`
	Tenant   string     `json:"tenant"`
	IP       string     `json:"ip"`
	Error    string     `json:"error"`
	IDPAlias string     `json:"idp_alias"`
	Dropped  int64      `json:"dropped"`
}

// check says what is wrong with the report, "" for nothing.
func (in signInReport) check() string {
	_, known := store.SignInActions[in.Type]
	switch {
	case in.Dropped != 0 && in.Type != "":
		return "an event has type, a count of lost events has dropped, not both"
	case in.Dropped < 0:
		return "dropped must be a count of events"
	case in.Dropped == 0 && !known:
		return "type must be LOGIN, LOGIN_ERROR, CODE_TO_TOKEN_ERROR or LOGOUT"
	}
	return ""
}

// signInEvents is POST /internal/v1/sign-in-events: Keycloak's event listener matura-events reports a sign-in, a
// failed one (at the sign-in page, or a token refused after it) or a sign-out, and it is recorded as user.signed_in,
// user.sign_in_failed or user.signed_out in the audit log of the organisations it concerns (store.SignInTargets).
// How many events the listener lost is recorded as signin.events_lost in the installation log.
//
// The body is one report, answered 204, or 429 for a failure above the limit; or an array of up to 100, answered 200
// with how many of its first reports were taken and how many of those were refused by the limit. The listener sends
// the reports after them, and whole posts that were answered 5xx, again; so an event can be recorded twice.
func (s *Server) signInEvents(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if !decode(w, r, &raw) {
		return
	}
	reports := make([]signInReport, 1)
	many := bytes.HasPrefix(bytes.TrimSpace(raw), []byte("["))
	var into any = &reports[0]
	if many {
		into = &reports
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		problem(w, http.StatusBadRequest, "bad-request", "invalid JSON body: "+jsonProblem(err))
		return
	}
	if len(reports) == 0 || len(reports) > maxSignInEvents {
		problem(w, http.StatusBadRequest, "bad-request", fmt.Sprintf("send 1 to %d events", maxSignInEvents))
		return
	}
	for _, in := range reports { // before any is recorded
		if wrong := in.check(); wrong != "" {
			problem(w, http.StatusBadRequest, "bad-request", wrong)
			return
		}
	}
	if !many {
		switch ok, retry, err := s.takeSignInReport(r.Context(), reports[0]); {
		case err != nil:
			s.fail(w, r, err)
		case !ok:
			rateLimited(w, "signin_events", retry)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	taken, refused, start := 0, 0, time.Now()
	for _, in := range reports {
		if taken > 0 && time.Since(start) >= signInPostTime {
			break
		}
		ok, _, err := s.takeSignInReport(r.Context(), in)
		if err != nil {
			if taken == 0 {
				s.fail(w, r, err)
				return
			}
			s.log.Warn("sign-in events: the rest of a post was not recorded; Keycloak sends it again", "taken", taken,
				"of", len(reports), "err", err)
			break
		}
		if !ok {
			stats.RateLimited("signin_events")
			refused++
		}
		taken++
	}
	writeJSON(w, http.StatusOK, map[string]int{"taken": taken, "refused": refused})
}

// takeSignInReport records one report. ok is false for a failed sign-in above the limit, which may come after retry.
func (s *Server) takeSignInReport(ctx context.Context, in signInReport) (ok bool, retry time.Duration, err error) {
	if in.Dropped > 0 {
		if err := s.store.RecordSignInLoss(ctx, in.Dropped); err != nil {
			return false, 0, err
		}
		stats.SignInEventsLost(in.Dropped)
		return true, 0, nil
	}
	e := store.SignInEvent{Type: in.Type, Time: time.Now(), ClientID: signInText(in.ClientID, 255),
		Tenant: signInText(in.Tenant, 100), Error: signInText(in.Error, 100), IDPAlias: signInText(in.IDPAlias, 100)}
	if in.Time != nil {
		e.Time = *in.Time
	}
	if in.UserID != nil {
		e.UserID = *in.UserID
	}
	// only an address is kept: Keycloak's view of the client, as it saw it behind its own proxies
	if ip, err := netip.ParseAddr(in.IP); err == nil {
		e.IP = ip.WithZone("").String()
	}
	// the installation's portal and its command line are signed in to for every organisation; so is a sign-out that
	// names no client, which ends the whole sign-in session
	e.AllTenants = (e.ClientID != "" && e.ClientID == s.invites.ClientID) || e.ClientID == store.CLIClientID ||
		(e.Type == "LOGOUT" && e.ClientID == "")
	targets, email, known, err := s.store.SignInTargets(ctx, e)
	if err != nil {
		return false, 0, err
	}
	if e.Type == "LOGIN_ERROR" || e.Type == "CODE_TO_TOKEN_ERROR" {
		keys := []string{"user " + e.UserID.String()}
		if !known {
			keys = []string{"address " + e.IP, "unknown accounts"}
		}
		for _, k := range keys {
			if ok, retry := s.signInFailures.Take(k); !ok {
				return false, retry, nil
			}
		}
	}
	_, err = s.store.RecordSignIn(ctx, e, targets, email, known)
	return err == nil, 0, err
}

// signInText is a text of an event as it can be stored: what a browser put into the sign-in request may hold control
// characters, which would otherwise make the event one that can never be recorded.
func signInText(s string, n int) string {
	return truncateString(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s), n)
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
