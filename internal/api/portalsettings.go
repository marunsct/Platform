// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// An organisation's portal settings (docs/review/2026-11-30-portals-roles-linking.md §1.2, §1.3, §1.5): the built-in
// portal's branding, which owners and admins set, and the organisation's own portal, which only owners connect, as a
// Keycloak client maturad makes and binds to the organisation.
//
// mode is external while the organisation's own portal is connected (its client enabled); send_members says whether
// members are sent there. Disconnecting keeps the addresses and the client (disabled), so it can be connected again.

// SetExternalPortals says whether organisations may connect a portal of their own (MATURA_EXTERNAL_PORTALS, on by
// default, decision D3). Off, none can be connected, Keycloak issues no token to those that are, and the Portal API
// refuses their tokens.
func (s *Server) SetExternalPortals(on bool) {
	s.externalPortalsOff = !on
	if s.store != nil {
		s.store.SetExternalPortals(on)
	}
	s.portalOrigins().forget()
}

var errExternalPortalsOff = &apiProblem{http.StatusForbidden, "external-portals-off", "this organisation may not " +
	"connect a portal of its own: the installation (MATURA_EXTERNAL_PORTALS) or its plan (features.external_portal) " +
	"does not allow it"}

// publicBase is where people reach maturad, without a trailing slash.
func (s *Server) publicBase() string {
	if base := strings.TrimRight(s.invites.PublicURL, "/"); base != "" {
		return base
	}
	return strings.TrimRight(s.resource, "/")
}

// portalAllowed says whether the organisation may use a portal of its own: the installation and its plan allow it.
func (s *Server) portalAllowed(planAllows bool) bool { return !s.externalPortalsOff && planAllows }

// portalOut is the settings as owners, admins and operators with support access read them.
func (s *Server) portalOut(p store.TenantPortal) store.TenantPortal {
	p.Address = s.publicBase() + store.PortalPath(p.Slug)
	allowed := s.portalAllowed(p.PlanAllows)
	p.Allowed = &allowed
	return p
}

// portalMemberOut is what a member reads of the settings: the address and the branding.
type portalMemberOut struct {
	TenantID    uuid.UUID `json:"tenant_id"`
	Mode        string    `json:"mode"`
	Address     string    `json:"address"`
	Logo        *string   `json:"logo"`
	Accent      *string   `json:"accent"`
	Welcome     *string   `json:"welcome"`
	SupportURL  *string   `json:"support_url"`
	SendMembers bool      `json:"send_members"`
	Version     int64     `json:"version"`
}

// portalConnection is what an organisation's own portal is configured with; the secret only in the answer that made
// it.
type portalConnection struct {
	Issuer       string `json:"issuer"`
	APIURL       string `json:"api_url"`
	Organisation string `json:"organisation"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
}

func (s *Server) connectionOf(p store.TenantPortal, secret string) *portalConnection {
	if p.ClientID == nil {
		return nil
	}
	return &portalConnection{Issuer: s.issuer, APIURL: s.publicBase(), Organisation: p.Slug, ClientID: *p.ClientID,
		ClientSecret: secret}
}

// portalClientOf is the Keycloak client p asks for.
func portalClientOf(p store.TenantPortal, t string) keycloak.PortalClient {
	c := keycloak.PortalClient{ClientID: store.PortalClientID(p.TenantID), Name: t + "'s portal",
		TenantID: p.TenantID.String(), Public: p.ClientKind != nil && *p.ClientKind == store.PortalPublic,
		RedirectURIs: p.RedirectURIs, PostLogoutRedirectURIs: p.PostLogoutURIs, WebOrigins: p.Origins}
	return c
}

// getPortalSettings is GET /v1/tenants/{tid}/portal: members read the branding; owners and admins read everything.
func (s *Server) getPortalSettings(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := s.store.GetTenantPortal(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(p.Version))
	switch m.TenantRole {
	case "owner", "admin", "support":
		writeJSON(w, http.StatusOK, s.portalOut(p))
	default:
		p = s.portalOut(p)
		writeJSON(w, http.StatusOK, portalMemberOut{TenantID: p.TenantID, Mode: p.Mode, Address: p.Address,
			Logo: p.Logo, Accent: p.Accent, Welcome: p.Welcome, SupportURL: p.SupportURL, SendMembers: p.SendMembers,
			Version: p.Version})
	}
}

// optionalString is a body field that may be left out (keep), null (clear) or a string.
type optionalString struct {
	set   bool
	value *string
}

func (o *optionalString) UnmarshalJSON(b []byte) error {
	o.set = true
	if string(b) == "null" {
		o.value = nil
		return nil
	}
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.value = &v
	return nil
}

type portalIn struct {
	Mode           *string        `json:"mode"`
	Logo           optionalString `json:"logo"`
	Accent         optionalString `json:"accent"`
	Welcome        optionalString `json:"welcome"`
	SupportURL     optionalString `json:"support_url"`
	ExternalURL    optionalString `json:"external_url"`
	RedirectURIs   *[]string      `json:"redirect_uris"`
	PostLogoutURIs *[]string      `json:"post_logout_redirect_uris"`
	Client         *string        `json:"client"`
	SendMembers    *bool          `json:"send_members"`
}

// branding applies and checks the branding fields to next, returning the names of those that changed.
func (in portalIn) branding(cur store.TenantPortal, next *store.TenantPortal) ([]string, error) {
	var changed []string
	for _, f := range []struct {
		name  string
		in    optionalString
		to    **string
		check func(string) error
	}{
		{"logo", in.Logo, &next.Logo, store.CheckPortalLogo},
		{"accent", in.Accent, &next.Accent, store.CheckPortalAccent},
		{"welcome", in.Welcome, &next.Welcome, store.CheckPortalWelcome},
		{"support_url", in.SupportURL, &next.SupportURL, store.CheckPortalSupportURL},
	} {
		if !f.in.set {
			continue
		}
		if f.in.value != nil {
			if err := f.check(*f.in.value); err != nil {
				return nil, err
			}
		}
		*f.to = f.in.value
	}
	if !strEq(cur.Logo, next.Logo) {
		changed = append(changed, "logo")
	}
	if !strEq(cur.Accent, next.Accent) {
		changed = append(changed, "accent")
	}
	if !strEq(cur.Welcome, next.Welcome) {
		changed = append(changed, "welcome")
	}
	if !strEq(cur.SupportURL, next.SupportURL) {
		changed = append(changed, "support_url")
	}
	return changed, nil
}

// external applies the fields of the organisation's own portal to next, returning the names of those that changed.
func (in portalIn) external(cur store.TenantPortal, next *store.TenantPortal) ([]string, error) {
	if in.Mode != nil {
		if *in.Mode != store.PortalBuiltin && *in.Mode != store.PortalExternal {
			return nil, &store.InvalidError{Msg: "mode must be builtin or external"}
		}
		next.Mode = *in.Mode
	}
	if in.ExternalURL.set {
		next.ExternalURL = in.ExternalURL.value
	}
	if in.RedirectURIs != nil {
		next.RedirectURIs = slices.Clone(*in.RedirectURIs)
	}
	if in.PostLogoutURIs != nil {
		next.PostLogoutURIs = slices.Clone(*in.PostLogoutURIs)
	}
	if in.Client != nil {
		if *in.Client != store.PortalPublic && *in.Client != store.PortalConfidential {
			return nil, &store.InvalidError{Msg: "client must be public or confidential"}
		}
		next.ClientKind = in.Client
	}
	if in.SendMembers != nil {
		next.SendMembers = *in.SendMembers
	}
	var changed []string
	if cur.Mode != next.Mode {
		changed = append(changed, "mode")
	}
	if !strEq(cur.ExternalURL, next.ExternalURL) {
		changed = append(changed, "external_url")
	}
	if !slices.Equal(cur.RedirectURIs, next.RedirectURIs) {
		changed = append(changed, "redirect_uris")
	}
	if !slices.Equal(cur.PostLogoutURIs, next.PostLogoutURIs) {
		changed = append(changed, "post_logout_redirect_uris")
	}
	if !strEq(cur.ClientKind, next.ClientKind) {
		changed = append(changed, "client")
	}
	if cur.SendMembers != next.SendMembers {
		changed = append(changed, "send_members")
	}
	return changed, nil
}

// putPortalSettings is PUT /v1/tenants/{tid}/portal: owners and admins set the branding; only owners connect, change
// or point members at the organisation's own portal.
func (s *Server) putPortalSettings(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in portalIn
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	var secret string
	var connect bool // the answer says what to paste into the portal
	out, err := s.store.WithTenantPortal(r.Context(), sc, tid, ver,
		func(cur store.TenantPortal, owner bool) (store.PortalChange, error) {
			next := cur
			next.RedirectURIs, next.PostLogoutURIs = slices.Clone(cur.RedirectURIs), slices.Clone(cur.PostLogoutURIs)
			branding, err := in.branding(cur, &next)
			if err != nil {
				return store.PortalChange{}, err
			}
			external, err := in.external(cur, &next)
			if err != nil {
				return store.PortalChange{}, err
			}
			var audits []store.PortalAudit
			if len(external) > 0 {
				if !owner {
					return store.PortalChange{}, &store.OwnerOnlyError{
						Msg: "only the organisation's owners connect, change or send members to its own portal"}
				}
				var a []store.PortalAudit
				if secret, a, err = s.applyExternalPortal(r.Context(), cur, &next); err != nil {
					return store.PortalChange{}, err
				}
				audits = append(audits, a...)
				connect = next.Mode == store.PortalExternal
			}
			if len(branding)+len(external) == 0 {
				return store.PortalChange{}, nil
			}
			data := map[string]any{"changed": append(branding, external...), "mode": next.Mode,
				"send_members": next.SendMembers}
			if next.ExternalURL != nil {
				data["external_url"] = *next.ExternalURL
			}
			return store.PortalChange{Next: &next,
				Audit: append([]store.PortalAudit{{Action: "tenant.portal.updated", Data: data}}, audits...)}, nil
		})
	if err != nil {
		var kerr *keycloak.Error
		if errors.Is(err, keycloak.ErrUnavailable) || errors.As(err, &kerr) {
			s.kcFail(w, r, err)
			return
		}
		s.fail(w, r, err)
		return
	}
	s.portalOrigins().forget()
	body := struct {
		store.TenantPortal
		Connection *portalConnection `json:"connection,omitempty"`
	}{TenantPortal: s.portalOut(out)}
	if connect {
		body.Connection = s.connectionOf(out, secret)
	}
	if secret != "" { // never stored for a replay (idempotency.go)
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, body)
}

// applyExternalPortal makes Keycloak follow next, the organisation's own portal as an owner changed it, checking the
// addresses; it fills next's origins and client and returns a new secret, when one was made, and what to record.
func (s *Server) applyExternalPortal(ctx context.Context, cur store.TenantPortal, next *store.TenantPortal) (
	string, []store.PortalAudit, error) {
	if next.Mode == store.PortalBuiltin {
		if next.SendMembers {
			return "", nil, &store.InvalidError{Msg: "send_members needs the organisation's own portal connected " +
				"(mode external)"}
		}
		if !slices.Equal(cur.RedirectURIs, next.RedirectURIs) || !slices.Equal(cur.PostLogoutURIs, next.PostLogoutURIs) ||
			!strEq(cur.ExternalURL, next.ExternalURL) || !strEq(cur.ClientKind, next.ClientKind) {
			return "", nil, &store.InvalidError{Msg: "the addresses and client of the organisation's own portal are " +
				"changed together with mode external, which connects it"}
		}
		if !cur.Connected {
			return "", nil, nil
		}
		s.disablePortalClient(ctx, cur)
		return "", []store.PortalAudit{{Action: "tenant.portal.external.disconnected",
			Data: map[string]any{"client_id": deref(cur.ClientID)}}}, nil
	}
	if cur.Connected && next.Mode == cur.Mode && strEq(cur.ExternalURL, next.ExternalURL) &&
		slices.Equal(cur.RedirectURIs, next.RedirectURIs) && slices.Equal(cur.PostLogoutURIs, next.PostLogoutURIs) &&
		strEq(cur.ClientKind, next.ClientKind) {
		// only send_members: Keycloak has nothing to do, and members can always be brought back to Matura's portal
		if next.SendMembers && !s.portalAllowed(cur.PlanAllows) {
			return "", nil, errExternalPortalsOff
		}
		return "", nil, nil
	}
	// connecting, or changing a connected portal
	if !s.portalAllowed(cur.PlanAllows) {
		return "", nil, errExternalPortalsOff
	}
	if next.ExternalURL == nil {
		return "", nil, &store.InvalidError{Msg: "external_url is required to connect the organisation's own portal"}
	}
	if next.ClientKind == nil {
		return "", nil, &store.InvalidError{Msg: "client is required to connect the organisation's own portal: public " +
			"or confidential"}
	}
	origins, err := store.PortalAddresses{ExternalURL: *next.ExternalURL, RedirectURIs: next.RedirectURIs,
		PostLogoutURIs: next.PostLogoutURIs, ClientKind: *next.ClientKind}.Check()
	if err != nil {
		return "", nil, err
	}
	next.Origins = origins
	if s.kc == nil {
		return "", nil, errKeycloakNotConfigured
	}
	name, err := s.tenantName(ctx, cur.TenantID)
	if err != nil {
		return "", nil, err
	}
	client := portalClientOf(*next, name)
	var secret string
	if cur.ClientUUID == nil {
		var id string
		if id, secret, err = s.kc.CreatePortalClient(ctx, client); err != nil {
			return "", nil, portalClientError(err)
		}
		clientID, kind := client.ClientID, *next.ClientKind
		next.ClientID, next.ClientUUID, next.ClientKind = &clientID, &id, &kind
	} else {
		secret, err = s.kc.UpdatePortalClient(ctx, client, true)
		if errors.Is(err, keycloak.ErrNotFound) { // removed in Keycloak meanwhile: made again
			var id string
			if id, secret, err = s.kc.CreatePortalClient(ctx, client); err == nil {
				next.ClientUUID = &id
			}
		}
		if err != nil {
			return "", nil, portalClientError(err)
		}
	}
	data := map[string]any{"client_id": client.ClientID, "client": *next.ClientKind, "origins": next.Origins,
		"redirect_uris": next.RedirectURIs}
	var audits []store.PortalAudit
	if !cur.Connected {
		audits = append(audits, store.PortalAudit{Action: "tenant.portal.external.connected", Data: data})
	}
	if secret != "" && cur.Connected {
		audits = append(audits, store.PortalAudit{Action: "tenant.portal.external.secret_rotated",
			Data: map[string]any{"client_id": client.ClientID}})
	}
	return secret, audits, nil
}

var errKeycloakNotConfigured = &apiProblem{http.StatusServiceUnavailable, "keycloak-not-configured",
	"This needs Keycloak's admin API, which the installation's operator has not set up yet (MATURA_KEYCLOAK_CLIENT_SECRET)."}

// portalClientError says why a portal's client could not be made: a client of that id that is not the
// organisation's portal is never taken over.
func portalClientError(err error) error {
	if errors.Is(err, keycloak.ErrNotPortalClient) {
		return fmt.Errorf("%w: a Keycloak client with this portal's client id exists and Matura did not make it for "+
			"this organisation; ask the installation's operators", store.ErrConflict)
	}
	return err
}

// disablePortalClient turns the portal's client off in Keycloak. maturad already refuses its tokens once the portal
// is stored as disconnected, so a failure here is logged, not returned: connecting again enables the client.
func (s *Server) disablePortalClient(ctx context.Context, cur store.TenantPortal) {
	if s.kc == nil || cur.ClientID == nil {
		return
	}
	name, _ := s.tenantName(ctx, cur.TenantID)
	if _, err := s.kc.UpdatePortalClient(ctx, portalClientOf(cur, name), false); err != nil &&
		!errors.Is(err, keycloak.ErrNotFound) {
		s.log.WarnContext(ctx, "disabling an organisation's portal client in Keycloak; its tokens are refused anyway",
			"tenant", cur.TenantID, "client", *cur.ClientID, "err", err)
	}
}

func (s *Server) tenantName(ctx context.Context, tid uuid.UUID) (string, error) {
	t, err := s.store.PortalOrganisation(ctx, tid.String())
	return t.Name, err
}

// rotatePortalSecret is POST /v1/tenants/{tid}/portal:rotate-secret: owners, for a portal that signs in on its server.
func (s *Server) rotatePortalSecret(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var secret string
	out, err := s.store.WithTenantPortal(r.Context(), sc, tid, 0,
		func(cur store.TenantPortal, owner bool) (store.PortalChange, error) {
			switch {
			case !owner:
				return store.PortalChange{}, &store.OwnerOnlyError{
					Msg: "only the organisation's owners rotate its portal's secret"}
			case !cur.Connected || cur.ClientKind == nil || *cur.ClientKind != store.PortalConfidential:
				return store.PortalChange{}, fmt.Errorf("%w: the organisation's own portal is not connected as a "+
					"confidential client (one that signs in on its server)", store.ErrConflict)
			case !s.portalAllowed(cur.PlanAllows):
				return store.PortalChange{}, errExternalPortalsOff
			case s.kc == nil:
				return store.PortalChange{}, errKeycloakNotConfigured
			}
			name, err := s.tenantName(r.Context(), tid)
			if err != nil {
				return store.PortalChange{}, err
			}
			if secret, err = s.kc.RotatePortalSecret(r.Context(), portalClientOf(cur, name)); err != nil {
				return store.PortalChange{}, portalClientError(err)
			}
			return store.PortalChange{Audit: []store.PortalAudit{{Action: "tenant.portal.external.secret_rotated",
				Data: map[string]any{"client_id": *cur.ClientID}}}}, nil
		})
	if err != nil {
		var kerr *keycloak.Error
		if errors.Is(err, keycloak.ErrUnavailable) || errors.As(err, &kerr) {
			s.kcFail(w, r, err)
			return
		}
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // never stored for a replay (idempotency.go)
	writeJSON(w, http.StatusOK, s.connectionOf(out, secret))
}

// disconnectExternalPortal is DELETE /v1/tenants/{tid}/portal/external: owners; the client is disabled and members
// land on Matura's portal again.
func (s *Server) disconnectExternalPortal(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.disconnectPortal(w, r, sc, tid)
}

// adminDisconnectExternalPortal is DELETE /admin/v1/tenants/{tid}/portal/external: an operator turns an
// organisation's own portal off.
func (s *Server) adminDisconnectExternalPortal(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	s.disconnectPortal(w, r, operatorScope(r), tid)
}

func (s *Server) disconnectPortal(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID) {
	_, err := s.store.WithTenantPortal(r.Context(), sc, tid, 0,
		func(cur store.TenantPortal, owner bool) (store.PortalChange, error) {
			if !owner {
				return store.PortalChange{}, &store.OwnerOnlyError{
					Msg: "only the organisation's owners disconnect its own portal"}
			}
			if !cur.Connected {
				return store.PortalChange{}, nil // nothing to do: the answer is the same
			}
			s.disablePortalClient(r.Context(), cur)
			next := cur
			next.Mode, next.SendMembers = store.PortalBuiltin, false
			return store.PortalChange{Next: &next, Audit: []store.PortalAudit{{
				Action: "tenant.portal.external.disconnected",
				Data:   map[string]any{"client_id": deref(cur.ClientID), "by_operator": sc.Operator}}}}, nil
		})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.portalOrigins().forget()
	w.WriteHeader(http.StatusNoContent)
}
