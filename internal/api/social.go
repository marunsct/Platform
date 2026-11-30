// SPDX-License-Identifier: Apache-2.0

package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/social"
	"github.com/marunsct/Platform/internal/store"
)

// Social sign-in with Google and GitHub (access features §2). The operator's settings are taken by SetSocial;
// RunSocial makes the providers in Keycloak (internal/social) and keeps each one's state here, for GET
// /admin/v1/stats, the portal's config and the join and accept pages; socialLogin applies the rules of a first social
// sign-in, which the extension's matura-social step asks before Keycloak makes or links an account.

// SocialProvider is one provider's settings (MATURA_SOCIAL_<NAME>_*); never logged.
type SocialProvider struct {
	ClientID, ClientSecret string
	HostedDomain           string // Google only: accounts of this Workspace domain only
}

// SocialSettings are the providers the operator configured; a provider without a client id is off.
type SocialSettings struct {
	Google, GitHub SocialProvider
}

// socialProviderNames are the aliases of the providers, in the order they are shown. Organisations' SSO connections
// may never use them.
var socialProviderNames = social.Names

// socialState is what the providers are, as GET /admin/v1/stats reports it: on, off, realm-outdated or error.
type socialState struct {
	mu       sync.Mutex
	settings SocialSettings
	states   map[string]string // by alias; missing: off
}

// SetSocial takes the operator's social sign-in settings. Nothing is made in Keycloak until RunSocial.
func (s *Server) SetSocial(c SocialSettings) {
	s.social.mu.Lock()
	defer s.social.mu.Unlock()
	s.social.settings = c
}

// RunSocial makes and keeps the social providers in Keycloak until ctx ends; leader, when set, lets one replica write
// (the others read, to report the state). It needs SetKeycloak, and returns at once without it. It retries until
// Keycloak answers and never blocks the start.
func (s *Server) RunSocial(ctx context.Context, leader social.Leader) {
	if s.kc == nil {
		return
	}
	s.social.mu.Lock()
	c := s.social.settings
	s.social.mu.Unlock()
	r := &social.Reconciler{KC: s.kc, Leader: leader, Log: s.log.With(slog.String("worker", "social")),
		Settings: social.Settings{
			"google": {ClientID: c.Google.ClientID, ClientSecret: c.Google.ClientSecret, HostedDomain: c.Google.HostedDomain},
			"github": {ClientID: c.GitHub.ClientID, ClientSecret: c.GitHub.ClientSecret}},
		Report: func(states map[string]string) {
			s.social.mu.Lock()
			s.social.states = states
			s.social.mu.Unlock()
		}}
	r.Run(ctx)
}

// socialStates is each provider's state, for GET /admin/v1/stats.
func (s *Server) socialStates() map[string]string {
	s.social.mu.Lock()
	defer s.social.mu.Unlock()
	out := map[string]string{}
	for _, name := range socialProviderNames {
		out[name] = social.Off
		if st, ok := s.social.states[name]; ok {
			out[name] = st
		}
	}
	return out
}

// socialProviders are the providers that are on, for the sign-in buttons (the portal, the join and accept pages).
func (s *Server) socialProviders() []string {
	states := s.socialStates()
	out := []string{}
	for _, name := range socialProviderNames {
		if states[name] == social.On {
			out = append(out, name)
		}
	}
	return out
}

// socialLabel is how a provider is named in a message; "" for one that is not Google or GitHub.
func socialLabel(alias string) string {
	switch alias {
	case "google":
		return "Google"
	case "github":
		return "GitHub"
	}
	return ""
}

// socialLogin is POST /internal/v1/social-login, asked by the extension's matura-social step at a first social
// sign-in, before Keycloak makes an account or links the identity to one (access features §2.3). The rules, in order:
// the provider gave no address; the address is in a verified domain of an active organisation with single sign-on
// only; an account with the address exists and never confirmed it (no link is ever made to it: whoever registered it
// may know its password); an account exists and confirmed it (Keycloak goes on to ask for proof of that account); no
// account, and the realm takes new accounts; else only an invitation waiting for exactly this address, or a usable
// sign-up code in the request, lets the account be made.
func (s *Server) socialLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider             string `json:"provider"`
		Email                string `json:"email"`
		AccountExists        bool   `json:"account_exists"`
		AccountEmailVerified bool   `json:"account_email_verified"`
		RegistrationAllowed  bool   `json:"registration_allowed"`
		Signup               string `json:"signup"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Provider == "" {
		problem(w, http.StatusBadRequest, "bad-request", "provider is required")
		return
	}
	email := strings.TrimSpace(in.Email)
	if email == "" || store.EmailDomain(email) == "" {
		msg := "Your account at that provider shows no email address. Make one public there, or sign in another way."
		if l := socialLabel(in.Provider); l != "" {
			msg = "Your " + l + " account shows no email address. Make one public in " + l + ", or sign in another way."
		}
		refuseSocial(w, "social_no_email", msg)
		return
	}
	// the registration rule of the sign-in policy, applied before an account exists: owners have no break-glass here
	if _, err := s.store.SignInPolicy(r.Context(), uuid.Nil, email, store.SignInRegistration); refusal(w, err) {
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	switch {
	case in.AccountExists && !in.AccountEmailVerified:
		refuseSocial(w, "account_unconfirmed", "An account with this address exists and its address was never "+
			"confirmed. Sign in to it with its password (use Forgot password if you do not know it), confirm the "+
			"address, then add "+cmp.Or(socialLabel(in.Provider), "this sign-in")+" under Account.")
		return
	case in.AccountExists, in.RegistrationAllowed:
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	invited, err := s.store.PendingInvitationFor(r.Context(), email)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !invited && in.Signup != "" && s.signup().On {
		ok, err := s.store.SignupCodeUsable(r.Context(), in.Signup)
		if err != nil && !errors.Is(err, store.ErrSignupClosed) {
			s.fail(w, r, err)
			return
		}
		invited = ok
	}
	if !invited {
		refuseSocial(w, "registration_closed", "This installation does not take new accounts. Ask for an invitation.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

// refuseSocial answers like the other internal routes' refusals: the extension shows detail on Keycloak's page.
func refuseSocial(w http.ResponseWriter, code, detail string) {
	writeJSON(w, http.StatusForbidden, map[string]any{"error": "access_denied", "error_description": code,
		"detail": detail})
}
