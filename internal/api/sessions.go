// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// Sessions and second factors (TS12) live in Keycloak; maturad reads and changes them through the admin API.

// SetKeycloak gives the server Keycloak's admin API and the realm's public issuer URL.
func (s *Server) SetKeycloak(c *keycloak.Client, issuer string) {
	s.kc, s.issuer = c, strings.TrimRight(issuer, "/")
}

// needKeycloak answers 503 when no admin client is configured.
func (s *Server) needKeycloak(w http.ResponseWriter) bool {
	if s.kc == nil {
		problem(w, http.StatusServiceUnavailable, "keycloak-not-configured",
			"This needs Keycloak's admin API, which the installation's operator has not set up yet (MATURA_KEYCLOAK_CLIENT_SECRET).")
		return false
	}
	return true
}

// kcFail turns a Keycloak error into a problem.
func (s *Server) kcFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, keycloak.ErrNotFound):
		problem(w, http.StatusNotFound, "not-found", "not found")
	case errors.Is(err, keycloak.ErrUnavailable):
		s.log.WarnContext(r.Context(), "keycloak unavailable", "err", err)
		problem(w, http.StatusServiceUnavailable, "keycloak-unavailable", "the identity service is not answering; try again")
	default:
		var kerr *keycloak.Error
		if errors.As(err, &kerr) {
			s.log.ErrorContext(r.Context(), "keycloak refused", "err", err)
			// the identity service's own words are for the log and for operators: a tenant's admin gets no view into
			// how it is set up (docs/review/2026-11-29-backend.md A12)
			detail := "the identity service refused the change; the installation's operators find its answer in maturad's log"
			if principalFrom(r.Context()).Operator {
				detail = "the identity service refused: " + kerr.Body
			}
			problem(w, http.StatusBadGateway, "keycloak-error", detail)
			return
		}
		s.fail(w, r, err)
	}
}

type sessionOut struct {
	ID           string    `json:"id"`
	IPAddress    string    `json:"ip_address"`
	StartedAt    time.Time `json:"started_at"`
	LastAccessAt time.Time `json:"last_access_at"`
	RememberMe   bool      `json:"remember_me"`
	Clients      []string  `json:"clients"`
	Current      bool      `json:"current"`
}

func (s *Server) sessionsOf(ctx context.Context, userID uuid.UUID, current string) ([]sessionOut, error) {
	list, err := s.kc.UserSessions(ctx, userID.String())
	if err != nil {
		return nil, err
	}
	out := make([]sessionOut, 0, len(list))
	for _, x := range list {
		out = append(out, sessionOut{ID: x.ID, IPAddress: x.IPAddress, StartedAt: x.Started, LastAccessAt: x.LastAccess,
			RememberMe: x.RememberMe, Clients: x.Clients, Current: current != "" && x.ID == current})
	}
	return out, nil
}

func (s *Server) mySessions(w http.ResponseWriter, r *http.Request) {
	if !s.needKeycloak(w) {
		return
	}
	p := principalFrom(r.Context())
	out, err := s.sessionsOf(r.Context(), p.UserID, p.SessionID)
	if err != nil {
		s.kcFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// audit records an action taken in Keycloak in the tenant's audit log (uuid.Nil: the installation's).
func (s *Server) auditKeycloak(r *http.Request, tid uuid.UUID, action, target string, data any) {
	p := principalFrom(r.Context())
	ctx := context.WithoutCancel(r.Context())
	if err := s.store.RecordAudit(ctx, store.Scope{UserID: p.UserID, Operator: p.Operator}, tid, action, target,
		data); err != nil {
		s.log.ErrorContext(ctx, "recording an identity action", "action", action, "err", err)
	}
}

func (s *Server) deleteMySession(w http.ResponseWriter, r *http.Request) {
	if !s.needKeycloak(w) {
		return
	}
	p := principalFrom(r.Context())
	id := r.PathValue("id")
	list, err := s.kc.UserSessions(r.Context(), p.UserID.String())
	if err != nil {
		s.kcFail(w, r, err)
		return
	}
	found := false
	for _, x := range list {
		found = found || x.ID == id
	}
	if !found { // someone else's session is reported like a missing one
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	// the revocation first: Keycloak still lists the session if writing it fails, so asking again ends both
	if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, p.UserID, id, store.RevokeSessionEnded); err != nil {
		s.fail(w, r, err)
		return
	}
	s.auditKeycloak(r, uuid.Nil, "session.revoked", "users/"+p.UserID.String()+"/sessions/"+id, nil)
	if err := s.kc.DeleteSession(r.Context(), id); err != nil && !errors.Is(err, keycloak.ErrNotFound) {
		s.kcFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// signOutEverywhere ends every session of the caller; ?keep_current=true keeps the one the request's token is from.
func (s *Server) signOutEverywhere(w http.ResponseWriter, r *http.Request) {
	if !s.needKeycloak(w) {
		return
	}
	p := principalFrom(r.Context())
	keep := r.URL.Query().Get("keep_current") == "true"
	if keep && p.SessionID == "" {
		problem(w, http.StatusUnprocessableEntity, "invalid", "this token names no session (sid) to keep")
		return
	}
	n := 0
	if keep {
		list, err := s.kc.UserSessions(r.Context(), p.UserID.String())
		if err != nil {
			s.kcFail(w, r, err)
			return
		}
		for _, x := range list {
			if x.ID == p.SessionID {
				continue
			}
			// the revocation first, as deleteMySession does
			if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, p.UserID, x.ID, store.RevokeSessionEnded); err != nil {
				s.fail(w, r, err)
				return
			}
			if err := s.kc.DeleteSession(r.Context(), x.ID); err != nil && !errors.Is(err, keycloak.ErrNotFound) {
				s.kcFail(w, r, err)
				return
			}
			n++
		}
	} else {
		if err := s.kc.LogoutUser(r.Context(), p.UserID.String()); err != nil {
			s.kcFail(w, r, err)
			return
		}
		if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, p.UserID, "", store.RevokeSignedOut); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.auditKeycloak(r, uuid.Nil, "session.revoked_all", "users/"+p.UserID.String()+"/sessions",
		map[string]any{"kept_current": keep})
	w.WriteHeader(http.StatusNoContent)
}

type factorOut struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Label     string    `json:"label"`
	CreatedAt time.Time `json:"created_at"`
}

// myMFA lists the caller's second factors and whether a tenant of theirs requires one.
func (s *Server) myMFA(w http.ResponseWriter, r *http.Request) {
	if !s.needKeycloak(w) {
		return
	}
	p := principalFrom(r.Context())
	creds, err := s.kc.Credentials(r.Context(), p.UserID.String())
	if err != nil {
		s.kcFail(w, r, err)
		return
	}
	factors := []factorOut{}
	for _, c := range creds {
		if keycloak.IsSecondFactor(c.Type) {
			factors = append(factors, factorOut{ID: c.ID, Type: c.Type, Label: c.Label, CreatedAt: c.Created})
		}
	}
	tenants, err := s.store.TenantsRequiringMFA(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"factors": factors, "configured": len(factors) > 0,
		"required": len(tenants) > 0, "required_by": tenants})
}

// errNotGoverned states the rule, not a guess at which part of it failed: the person may well belong to this
// organisation only.
var errNotGoverned = errors.New("your organisation does not govern this account, so only its holder (or the " +
	"installation's operators) can see or change its sign-in. A company organisation governs an active member whose " +
	"account it created, or whose verified email address is in a domain it has verified")

// errInstallationAccount refuses a tenant action on an account that runs the installation.
var errInstallationAccount = errors.New(errNotGoverned.Error() + ". Accounts that run this installation are " +
	"managed by its operators")

// defaultOperatorRole is the operator role where the authenticator names none (development sign-in).
const defaultOperatorRole = "matura-operator"

// operatorRole is the realm role that makes an account an operator's; empty when no account is.
func (s *Server) operatorRole() string {
	switch a := s.auth.(type) {
	case JWTAuthenticator:
		return a.OperatorRole
	case *JWTAuthenticator:
		return a.OperatorRole
	}
	return defaultOperatorRole
}

// installationAccount says whether the account holds the operator role. Such an account is outside tenant
// governance (§16.3): verifying its address's domain, or having once created it, gives a tenant no say over it. When
// Keycloak cannot say, the error is keycloak.ErrUnavailable (503), so a failure never reads as "no".
func (s *Server) installationAccount(ctx context.Context, uid uuid.UUID) (bool, error) {
	role := s.operatorRole()
	if s.kc == nil || role == "" {
		return false, nil
	}
	has, err := s.kc.HasRealmRole(ctx, uid.String(), role)
	switch {
	case errors.Is(err, keycloak.ErrNotFound): // no sign-in account to protect
		return false, nil
	case err != nil: // %v: whatever Keycloak answered, the caller is to try again
		return false, fmt.Errorf("%w: reading the realm roles of account %s: %v", keycloak.ErrUnavailable, uid, err)
	}
	return has, nil
}

// governedMember checks a tenant owner or admin may act on a member's Keycloak account: the target is a member,
// admins do not act on owners, and the tenant governs the person (store.GovernsUser). Operators (with approved
// support access) skip the governance rule. An operator's account is for operators only (installationAccount).
func (s *Server) governedMember(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, store.Scope, bool) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return tid, uuid.Nil, store.Scope{}, false
	}
	raw := r.PathValue("uid")
	if i := strings.IndexByte(raw, ':'); i >= 0 {
		raw = raw[:i]
	}
	uid, err := uuid.Parse(raw)
	if err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return tid, uid, store.Scope{}, false
	}
	sc, me, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return tid, uid, sc, false
	}
	if !s.needKeycloak(w) {
		return tid, uid, sc, false
	}
	target, err := s.store.MembershipOf(r.Context(), tid, uid)
	if err != nil {
		s.fail(w, r, err)
		return tid, uid, sc, false
	}
	if me.TenantRole == "admin" && target.TenantRole == "owner" {
		s.fail(w, r, errForbidden)
		return tid, uid, sc, false
	}
	if !sc.Operator {
		governs, err := s.store.GovernsUser(r.Context(), tid, uid)
		if err != nil {
			s.fail(w, r, err)
			return tid, uid, sc, false
		}
		if !governs {
			problem(w, http.StatusForbidden, "not-governed", errNotGoverned.Error())
			return tid, uid, sc, false
		}
	}
	// after the governance rule, so that only a tenant that would otherwise act learns whose account it is
	if !principalFrom(r.Context()).Operator {
		operators, err := s.installationAccount(r.Context(), uid)
		if err != nil {
			s.kcFail(w, r, err)
			return tid, uid, sc, false
		}
		if operators {
			problem(w, http.StatusForbidden, "not-governed", errInstallationAccount.Error())
			return tid, uid, sc, false
		}
	}
	return tid, uid, sc, true
}

func (s *Server) memberSessions(w http.ResponseWriter, r *http.Request) {
	_, uid, _, ok := s.governedMember(w, r)
	if !ok {
		return
	}
	out, err := s.sessionsOf(r.Context(), uid, "")
	if err != nil {
		s.kcFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// memberAction serves POST …/members/{uid}:sign-out and …/members/{uid}:reset-mfa.
func (s *Server) memberAction(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("uid")
	var action string
	switch {
	case strings.HasSuffix(raw, ":sign-out"):
		action = "sign-out"
	case strings.HasSuffix(raw, ":reset-mfa"):
		action = "reset-mfa"
	case strings.HasSuffix(raw, ":revoke-tokens"):
		// this tenant's tokens only: needs no Keycloak and no governance (§21)
		tid, err := uuid.Parse(r.PathValue("tid"))
		uid, err2 := uuid.Parse(strings.TrimSuffix(raw, ":revoke-tokens"))
		if err != nil || err2 != nil {
			problem(w, http.StatusNotFound, "not-found", "not found")
			return
		}
		s.revokeMemberTokens(w, r, tid, uid)
		return
	default:
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	tid, uid, _, ok := s.governedMember(w, r)
	if !ok {
		return
	}
	target := "tenants/" + tid.String() + "/members/" + uid.String()
	switch action {
	case "sign-out":
		if err := s.kc.LogoutUser(r.Context(), uid.String()); err != nil {
			s.kcFail(w, r, err)
			return
		}
		if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, uid, "", store.RevokeSignedOut); err != nil {
			s.fail(w, r, err)
			return
		}
		s.auditKeycloak(r, tid, "member.signed_out", target, nil)
		w.WriteHeader(http.StatusNoContent)
	case "reset-mfa":
		if uid == principalFrom(r.Context()).UserID {
			problem(w, http.StatusUnprocessableEntity, "invalid",
				"change your own second factors on your account page, not through your organisation")
			return
		}
		n, err := s.kc.ResetSecondFactors(r.Context(), uid.String())
		if err != nil {
			s.kcFail(w, r, err)
			return
		}
		if err := s.revokeTokens(r.Context(), store.Scope{Operator: true}, uuid.Nil, uid, "", store.RevokeMFAReset); err != nil {
			s.fail(w, r, err)
			return
		}
		s.auditKeycloak(r, tid, "member.mfa_reset", target, map[string]any{"removed": n})
		writeJSON(w, http.StatusOK, map[string]any{"removed": n})
	}
}
