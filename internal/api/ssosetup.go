// SPDX-License-Identifier: Apache-2.0

package api

import (
	"errors"
	"net/http"

	"github.com/marunsct/Platform/internal/store"
)

type ssoSetupOut struct {
	RedirectURI   string `json:"redirect_uri"`
	EntityID      string `json:"entity_id"`
	SPMetadataURL string `json:"sp_metadata_url,omitempty"`
	IdPHint       string `json:"idp_hint"`
	SCIMBaseURL   string `json:"scim_base_url"`
	// Domains are the verified ones: only their addresses can sign in through the connection
	Domains []string `json:"domains"`
}

// getSSOSetup is GET /v1/tenants/{tid}/sso/setup (owners and admins): what the identity provider's administrator needs,
// known before anything is connected because the alias follows from the tenant's slug. Nothing in it is secret.
func (s *Server) getSSOSetup(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.needKeycloak(w) { // the addresses are Keycloak's
		return
	}
	t, err := s.store.GetTenant(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if t.Kind != "company" {
		s.fail(w, r, &store.InvalidError{Msg: "single sign-on is for company tenants"})
		return
	}
	c, err := s.store.GetSSO(r.Context(), sc, tid)
	if errors.Is(err, store.ErrNotFound) {
		c = store.SSOConnection{Alias: ssoAlias(t.Slug)}
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	domains, err := s.store.ListDomains(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	served := c.Protocol == "saml" // Keycloak serves the metadata once there is a SAML connection
	c.Protocol = "saml"            // has all the values; the redirect URI is the same for both protocols
	v := s.toSSOOut(c)
	out := ssoSetupOut{RedirectURI: v.RedirectURI, EntityID: v.EntityID, IdPHint: v.IdPHint,
		SCIMBaseURL: s.scimBase(r, tid), Domains: []string{}}
	if served {
		out.SPMetadataURL = v.MetadataURL
	}
	for _, d := range domains {
		if d.VerifiedAt != nil {
			out.Domains = append(out.Domains, d.Domain)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
