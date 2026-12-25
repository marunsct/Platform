// SPDX-License-Identifier: Apache-2.0

package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/social"
	"github.com/marunsct/Platform/internal/store"
)

// A person's sign-in methods (docs/review/2026-11-30-portals-roles-linking.md §3.3): the Google and GitHub accounts
// linked to theirs. Connecting goes through Keycloak (kc_action=idp_link:<alias>); maturad lists, records and
// disconnects. Every route is the person's own (personOnly) and calls Keycloak's admin API for the token's own subject
// only. Reading the methods also records what changed since they were last read (store.SyncUserIdentities), so a link
// made on Keycloak's own account page is audited and announced when it is next seen.

// recentSignIn is how old a sign-in may be for disconnecting a provider (decision D7).
const recentSignIn = 5 * time.Minute

// identityProviderOut is one of Google and GitHub, as the account page shows it.
type identityProviderOut struct {
	Alias     string     `json:"alias"`
	Name      string     `json:"name"`
	Linked    bool       `json:"linked"`
	Enabled   bool       `json:"enabled"` // false: the operator turned it off, and its link cannot be used
	Username  string     `json:"username,omitempty"`
	Since     *time.Time `json:"since,omitempty"`
	CanUnlink bool       `json:"can_unlink"`
	Reason    string     `json:"reason,omitempty"` // last-sign-in-method
}

type organisationSSOOut struct {
	OrganisationID uuid.UUID `json:"organisation_id"`
	Organisation   string    `json:"organisation"`
	Linked         bool      `json:"linked"`
}

type myIdentitiesOut struct {
	Password        bool                  `json:"password"`
	Passkeys        int                   `json:"passkeys"`
	Providers       []identityProviderOut `json:"providers"`
	OrganisationSSO []organisationSSOOut  `json:"organisation_sso"`
	CanLink         bool                  `json:"can_link"`
	Reason          string                `json:"reason,omitempty"` // sso-only
}

// signInMethods is what Keycloak and maturad know of the ways into one account.
type signInMethods struct {
	password     bool
	passkeys     int
	secondFactor bool                                  // the account has a second factor, which the token must then show
	links        map[string]keycloak.FederatedIdentity // Google and GitHub, by alias
	rows         map[string]store.UserIdentity         // what user_identity holds now, by alias
	states       map[string]string                     // each social provider's state (social.On…)
	orgs         []store.SSOOrganisation
	ssoOnly      bool // the address is in a domain of an organisation that allows single sign-on only
}

// waysInBesides counts the ways into the account that remain without the link to alias: a password, a passkey,
// another linked provider that is on, or an organisation's provider the account is linked to and would sign in with.
func (m signInMethods) waysInBesides(alias string) int {
	n := m.passkeys
	if m.password {
		n++
	}
	for a := range m.links {
		if a != alias && m.states[a] == social.On {
			n++
		}
	}
	for _, o := range m.orgs {
		if o.SignIn {
			n++
		}
	}
	return n
}

// signInMethods reads the account's credentials and links from Keycloak and records what changed among its Google
// and GitHub links (disconnected: the alias the person disconnected through maturad just now). An account Keycloak
// does not have (development sign-in) has none.
func (s *Server) signInMethods(ctx context.Context, uid uuid.UUID, disconnected string) (signInMethods, error) {
	m := signInMethods{links: map[string]keycloak.FederatedIdentity{}, rows: map[string]store.UserIdentity{},
		states: s.socialStates()}
	links, err := s.kc.FederatedIdentities(ctx, uid.String())
	if err != nil && !errors.Is(err, keycloak.ErrNotFound) {
		return m, err
	}
	creds, err := s.kc.Credentials(ctx, uid.String())
	if err != nil && !errors.Is(err, keycloak.ErrNotFound) {
		return m, err
	}
	for _, c := range creds {
		switch {
		case c.Type == keycloak.CredentialPassword:
			m.password = true
		case c.Type == keycloak.CredentialPasskey:
			m.passkeys++
		}
		m.secondFactor = m.secondFactor || keycloak.IsSecondFactor(c.Type)
	}
	current := []store.LinkedIdentity{}
	others := []string{}
	for _, l := range links {
		if social.Reserved(l.Provider) {
			m.links[l.Provider] = l
			current = append(current, store.LinkedIdentity{Alias: l.Provider, Username: l.Username})
		} else {
			others = append(others, l.Provider)
		}
	}
	rows, _, err := s.store.SyncUserIdentities(ctx, uid, store.IdentitySync{Current: current,
		Disconnected: disconnected, Mail: s.identityMail})
	if err != nil {
		return m, err
	}
	for _, r := range rows {
		m.rows[r.Alias] = r
	}
	if m.orgs, err = s.store.IdentitySSO(ctx, uid, others); err != nil {
		return m, err
	}
	// the rule a social sign-in meets (SignInPolicy): it refuses an address an organisation keeps to its own sign-in
	var refused *store.TokenRefusal
	switch _, err := s.store.SignInPolicy(ctx, uid, "", store.SignInSocial); {
	case errors.As(err, &refused):
		m.ssoOnly = refused.Code == "sso_required"
	case err != nil:
		return m, err
	}
	return m, nil
}

func (m signInMethods) out() myIdentitiesOut {
	out := myIdentitiesOut{Password: m.password, Passkeys: m.passkeys, Providers: []identityProviderOut{},
		OrganisationSSO: []organisationSSOOut{}, CanLink: !m.ssoOnly}
	if m.ssoOnly {
		out.Reason = "sso-only"
	}
	for _, alias := range socialProviderNames {
		link, linked := m.links[alias]
		on := m.states[alias] == social.On
		if !on && !linked {
			continue
		}
		p := identityProviderOut{Alias: alias, Name: socialLabel(alias), Linked: linked, Enabled: on}
		if linked {
			p.Username = link.Username
			if r, ok := m.rows[alias]; ok {
				since := r.FirstSeenAt.UTC()
				p.Since = &since
			}
			p.CanUnlink = m.waysInBesides(alias) > 0
			if !p.CanUnlink {
				p.Reason = "last-sign-in-method"
			}
		}
		out.Providers = append(out.Providers, p)
	}
	for _, o := range m.orgs {
		out.OrganisationSSO = append(out.OrganisationSSO, organisationSSOOut{OrganisationID: o.TenantID,
			Organisation: o.Name, Linked: o.Linked})
	}
	return out
}

// listMyIdentities is GET /v1/me/identities, which also records what changed since it was last seen.
func (s *Server) listMyIdentities(w http.ResponseWriter, r *http.Request) {
	s.serveMyIdentities(w, r)
}

// syncMyIdentities is POST /v1/me/identities:sync, which the portal calls on its return from Keycloak.
func (s *Server) syncMyIdentities(w http.ResponseWriter, r *http.Request) {
	s.serveMyIdentities(w, r)
}

func (s *Server) serveMyIdentities(w http.ResponseWriter, r *http.Request) {
	if !s.needKeycloak(w) {
		return
	}
	m, err := s.signInMethods(r.Context(), principalFrom(r.Context()).UserID, "")
	if err != nil {
		s.kcFail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m.out())
}

// unlinkMyIdentity is DELETE /v1/me/identities/{alias}: after a sign-in at most five minutes old (Principal.AuthTime),
// with the second factor when the account has one, and only while another way in remains.
func (s *Server) unlinkMyIdentity(w http.ResponseWriter, r *http.Request) {
	alias := r.PathValue("alias")
	if !social.Reserved(alias) { // an organisation's own provider is never disconnected here
		problem(w, http.StatusNotFound, "not-found", "only Google (google) and GitHub (github) can be disconnected here")
		return
	}
	if !s.needKeycloak(w) {
		return
	}
	p := principalFrom(r.Context())
	served := false
	err := s.store.SerializeIdentityChange(r.Context(), p.UserID, func(context.Context) error {
		served = true
		s.unlinkSerialized(w, r, p, alias)
		return nil
	})
	if err != nil && !served {
		s.fail(w, r, err)
	} else if err != nil {
		s.log.ErrorContext(r.Context(), "ending a disconnect", "err", err)
	}
}

// unlinkSerialized is unlinkMyIdentity's work, while no other disconnect of the person runs: the check that another
// way in remains holds until the link is gone.
func (s *Server) unlinkSerialized(w http.ResponseWriter, r *http.Request, p Principal, alias string) {
	m, err := s.signInMethods(r.Context(), p.UserID, "")
	if err != nil {
		s.kcFail(w, r, err)
		return
	}
	if _, linked := m.links[alias]; !linked {
		problem(w, http.StatusNotFound, "not-found", socialLabel(alias)+" is not connected to your account")
		return
	}
	if m.waysInBesides(alias) == 0 {
		problem(w, http.StatusConflict, "last-sign-in-method", socialLabel(alias)+" is your only way to sign in. "+
			"Set a password first, then disconnect it.")
		return
	}
	// D7: a sign-in from the last five minutes, and the second factor when the account has one
	stale := p.AuthTime.IsZero() || time.Since(p.AuthTime) > recentSignIn
	if stale || (m.secondFactor && !p.SecondFactor) {
		insufficientAuthentication(w, s.bearerChallenge(), m.secondFactor && !p.SecondFactor)
		return
	}
	if err := s.kc.RemoveFederatedIdentity(r.Context(), p.UserID.String(), alias); err != nil &&
		!errors.Is(err, keycloak.ErrNotFound) { // gone meanwhile: the sync below records it all the same
		s.kcFail(w, r, err)
		return
	}
	if _, err := s.signInMethods(context.WithoutCancel(r.Context()), p.UserID, alias); err != nil {
		s.kcFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// insufficientAuthentication answers 401 as RFC 9470 says, so that the caller signs in again (max_age) and, when
// secondFactor, with the second factor (acr_values), and retries.
func insufficientAuthentication(w http.ResponseWriter, challenge string, secondFactor bool) {
	maxAge := strconv.Itoa(int(recentSignIn.Seconds()))
	header := challenge + `, error="insufficient_user_authentication", error_description="` +
		`a sign-in from the last five minutes is required", max_age="` + maxAge + `"`
	ext := map[string]any{"max_age": int(recentSignIn.Seconds())}
	detail := "Disconnecting needs a sign-in from the last five minutes. Sign in again (max_age=" + maxAge +
		") and retry."
	if secondFactor {
		header += `, acr_values="` + strconv.Itoa(secondFactorLevel) + `"`
		ext["acr_values"] = strconv.Itoa(secondFactorLevel)
		detail = "Disconnecting needs a sign-in from the last five minutes with your second factor. Sign in again " +
			"(max_age=" + maxAge + ", acr_values=" + strconv.Itoa(secondFactorLevel) + ") and retry."
	}
	w.Header().Set("WWW-Authenticate", header)
	problemWith(w, http.StatusUnauthorized, "insufficient-user-authentication", detail, ext)
}

// needSecondFactor answers 401 as RFC 9470 says, for what takes a sign-in with a second factor, however old.
func needSecondFactor(w http.ResponseWriter, challenge, detail string) {
	level := strconv.Itoa(secondFactorLevel)
	w.Header().Set("WWW-Authenticate", challenge+`, error="insufficient_user_authentication", error_description="`+
		`a second factor is required", acr_values="`+level+`"`)
	problemWith(w, http.StatusUnauthorized, "insufficient-user-authentication", detail, map[string]any{"acr_values": level})
}

// identityMail is the message a person gets when Google or GitHub was connected to their account or disconnected
// from it, wherever that was done.
func (s *Server) identityMail(c store.IdentityChange) store.Email {
	label := cmp.Or(socialLabel(c.Alias), c.Alias)
	product := cmp.Or(s.invites.Product, "Matura")
	// a name with a line break must not add lines that read as ours
	who := strings.Join(strings.Fields(c.ExternalUsername), " ")
	account := label + " account"
	if who != "" {
		account = label + " account " + who
	}
	when := time.Now().UTC().Format("2 January 2006 15:04 MST")
	subject := label + " was connected to your " + product + " account"
	text := "The " + account + " was connected to your " + product + " account on " + when + ". It can now be used " +
		"to sign in to your account."
	if !c.Linked {
		subject = label + " was disconnected from your " + product + " account"
		text = "The " + account + " was disconnected from your " + product + " account on " + when + ". It can no " +
			"longer be used to sign in to your account."
	}
	next := "If this was not you, change your password and sign out everywhere"
	if base := strings.TrimRight(s.invites.PublicURL, "/"); base != "" {
		next += ", on your account page:\n" + base + "/portal/account"
	} else {
		next += " on your account page."
	}
	return store.Email{Subject: subject, Body: "Hello,\n\n" + text + "\n\n" + next + "\n"}
}
