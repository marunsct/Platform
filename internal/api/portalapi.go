// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// The Portal API (docs/review/2026-11-30-portals-roles-linking.md §1.3; docs/spec/04-portal-api.md): what a portal, the
// built-in one or an organisation's own, shows a member: the organisation, its branding and the apps the member may
// open. It takes the console's token for any organisation the person is an active member of, and a portal client's
// token for that client's organisation only.

type portalTokenKey struct{}

// portalTokenFrom is the organisation's own portal whose token the request carries, if it carries one.
func portalTokenFrom(ctx context.Context) (store.PortalClient, bool) {
	pc, ok := ctx.Value(portalTokenKey{}).(store.PortalClient)
	return pc, ok
}

// portalOfToken takes a token that is not for maturad's audience, sent to the Portal API (portalAPIRoute): it must be
// an active portal client's token (issued to that client and for it) for the organisation of its tid, the one the
// path names, of an active person, not an agent. It answers the context the Portal API's handlers read, or refuses
// and answers false. The person's profile is not recorded: the portal's claims are not maturad's.
func (s *Server) portalOfToken(w http.ResponseWriter, r *http.Request, p Principal, c tokenClients) (context.Context, bool) {
	refuse := func() (context.Context, bool) {
		s.unauthenticated(w, "invalid access token")
		return r.Context(), false
	}
	if !strings.HasPrefix(c.azp, store.PortalClientPrefix) || !slices.Contains(c.audience, c.azp) {
		return refuse()
	}
	pc, err := s.store.PortalOfClient(r.Context(), c.azp)
	if errors.Is(err, store.ErrNotFound) {
		return refuse()
	}
	if err != nil {
		s.fail(w, r, err)
		return r.Context(), false
	}
	if !pc.Connected || !s.portalAllowed(pc.PlanAllows) {
		return refuse()
	}
	// from here the portal is known: its own origin may read the refusals too
	allowPortalOrigin(w, r, pc.Origins)
	if p.Actor != nil || kindOf(p.Kind) != "human" || p.TokenTenant != pc.TenantID {
		return refuse()
	}
	org, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/portal/"), "/")
	if id, err := uuid.Parse(org); !(org == pc.Slug || (err == nil && id == pc.TenantID)) {
		return refuse()
	}
	active, err := s.store.UserActive(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, r, err)
		return r.Context(), false
	}
	if !active {
		problem(w, http.StatusForbidden, "user-inactive", "this account is deactivated")
		return r.Context(), false
	}
	return context.WithValue(r.Context(), portalTokenKey{}, pc), true
}

// portalMember finds the organisation the path names and the caller's membership of it: an active member, of an
// active organisation, from an address its allow-list takes. Anyone else is told the organisation does not exist,
// whether it does or not. Agents are refused.
func (s *Server) portalMember(w http.ResponseWriter, r *http.Request) (store.Tenant, store.Membership, store.Scope, bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Origin")
	p := principalFrom(r.Context())
	pc, viaPortal := portalTokenFrom(r.Context())
	fail := func(err error) (store.Tenant, store.Membership, store.Scope, bool) {
		s.fail(w, r, err)
		return store.Tenant{}, store.Membership{}, store.Scope{}, false
	}
	if !p.isPerson() {
		return fail(&apiProblem{http.StatusForbidden, "forbidden", "the Portal API is for people, not agents"})
	}
	t, err := s.store.PortalOrganisation(r.Context(), r.PathValue("org"))
	if err != nil {
		return fail(err)
	}
	if viaPortal && t.ID != pc.TenantID { // portalOfToken checked it; never answer for another organisation
		s.unauthenticated(w, "invalid access token")
		return store.Tenant{}, store.Membership{}, store.Scope{}, false
	}
	m, status, err := s.store.TenantAccessOf(r.Context(), t.ID, p.UserID)
	if err != nil {
		return fail(err)
	}
	if gone, err := s.revokedIn(r.Context(), p, t.ID); err != nil {
		return fail(err)
	} else if gone {
		return fail(errTokenRevoked)
	}
	switch status {
	case "active":
	case "suspended":
		return fail(errTenantSuspended)
	case "pending_deletion":
		return fail(errTenantPendingDeletion)
	default:
		return fail(store.ErrNotFound)
	}
	if err := s.checkIP(r, t.ID); err != nil {
		return fail(err)
	}
	return t, m, store.Scope{UserID: p.UserID}.InTenant(t.ID), true
}

// portalPlace is where the organisation's members land: its own portal once connected, allowed and sent to, else
// Matura's portal for it.
func (s *Server) portalPlace(p store.TenantPortal) store.PortalPlace {
	if p.Connected && p.SendMembers && p.ExternalURL != nil && s.portalAllowed(p.PlanAllows) {
		return store.PortalPlace{Mode: store.PortalExternal, URL: *p.ExternalURL}
	}
	return store.PortalPlace{Mode: store.PortalBuiltin, URL: s.publicBase() + store.PortalPath(p.Slug)}
}

type portalOrganisation struct {
	ID         uuid.UUID `json:"id"`
	Slug       string    `json:"slug"`
	Name       string    `json:"name"`
	Logo       *string   `json:"logo"`
	Accent     *string   `json:"accent"`
	Welcome    *string   `json:"welcome"`
	SupportURL *string   `json:"support_url"`
}

type portalMe struct {
	ID         uuid.UUID `json:"id"`
	Name       *string   `json:"name"`
	Email      *string   `json:"email"`
	TenantRole string    `json:"tenant_role"`
}

type portalLinks struct {
	Account       string `json:"account"`
	Organisations string `json:"organisations"`
	Manage        string `json:"manage,omitempty"`
}

type portalInfo struct {
	Organisation portalOrganisation `json:"organisation"`
	Me           portalMe           `json:"me"`
	Portal       store.PortalPlace  `json:"portal"`
	Links        portalLinks        `json:"links"`
}

// getPortal is GET /v1/portal/{org}: the organisation (its address name or id), its branding, who is asking and where
// its members land.
func (s *Server) getPortal(w http.ResponseWriter, r *http.Request) {
	t, m, sc, ok := s.portalMember(w, r)
	if !ok {
		return
	}
	p, err := s.store.GetTenantPortal(r.Context(), sc, t.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	u, err := s.store.GetUser(r.Context(), m.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	base := s.publicBase()
	out := portalInfo{
		Organisation: portalOrganisation{ID: t.ID, Slug: t.Slug, Name: t.Name, Logo: p.Logo, Accent: p.Accent,
			Welcome: p.Welcome, SupportURL: p.SupportURL},
		Me:     portalMe{ID: u.ID, Name: u.DisplayName, Email: u.Email, TenantRole: m.TenantRole},
		Portal: s.portalPlace(p),
		Links: portalLinks{Account: base + store.PortalPath(t.Slug) + "/account",
			Organisations: base + "/portal/organisations"},
	}
	if m.TenantRole == "owner" || m.TenantRole == "admin" {
		out.Links.Manage = base + "/portal/t/" + t.ID.String()
	}
	writeJSON(w, http.StatusOK, out)
}

type portalApp struct {
	App         string `json:"app"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
	URL         string `json:"url,omitempty"`
	// AppURL is the app's own address when URL is maturad's launch address with a ticket (launch.go)
	AppURL string   `json:"app_url,omitempty"`
	Roles  []string `json:"roles"`
	State  string   `json:"state"`
	// Isolation is how the app keeps organisations apart, as the isolation level says it, in a line short enough for a
	// tile (docs/guide/isolation-levels.md). Left out when the app declared nothing, or when it cannot be read.
	Isolation *portalIsolation `json:"isolation,omitempty"`
}

// portalIsolation is the short form of an app's isolation level.
type portalIsolation struct {
	Level string `json:"level"`
	Label string `json:"label"`
	Short string `json:"short"`
}

// listPortalApps is GET /v1/portal/{org}/apps: the launcher's launchable items for the caller; one being set up has
// no address yet.
func (s *Server) listPortalApps(w http.ResponseWriter, r *http.Request) {
	t, m, sc, ok := s.portalMember(w, r)
	if !ok {
		return
	}
	items, err := s.store.Launcher(r.Context(), sc, t.ID, m.UserID, m.TenantRole)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.withLaunchTickets(r, t.ID, items) // launch.go
	out := []portalApp{}
	var slugs []string
	for _, it := range items {
		if it.Launchable {
			slugs = append(slugs, it.App)
		}
	}
	levels, err := s.levels.get(r.Context(), t.ID, slugs, s.store.PublicLevels)
	if err != nil { // the level is information: the tiles are shown without it
		s.log.WarnContext(r.Context(), "reading the isolation levels of an organisation's apps", "err", err)
	}
	for _, it := range items {
		if !it.Launchable {
			continue
		}
		a := portalApp{App: it.App, Name: it.Name, Description: it.Description, Icon: it.Icon, URL: it.URL,
			AppURL: it.AppURL, Roles: nonNil(it.Roles), State: it.State}
		if a.State != "ready" {
			a.URL, a.AppURL = "", ""
		}
		if lv, ok := levels[it.App]; ok && lv.Level != store.LevelNotDeclared {
			a.Isolation = &portalIsolation{Level: lv.Level, Label: lv.Label, Short: lv.Short}
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// organisationPortal is GET /o/{slug}: a short address to hand out, answered with a redirect to the organisation's
// built-in portal (/portal/o/{slug}), whether or not the name exists, so that it says nothing before sign-in.
func (s *Server) organisationPortal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Location", "/portal/o/"+url.PathEscape(r.PathValue("slug")))
	w.WriteHeader(http.StatusFound)
}

// --- where each organisation's members land, in the lists of organisations ---------------------------------------

// portalPlaces is where the members of each of these organisations land. A failure to read it leaves the places out
// (they are optional) rather than failing the list.
func (s *Server) portalPlaces(ctx context.Context, ids []uuid.UUID, slugs []string) []*store.PortalPlace {
	out := make([]*store.PortalPlace, len(ids))
	external := map[uuid.UUID]string{}
	if !s.externalPortalsOff {
		var err error
		if external, err = s.store.ExternalPortalPlaces(ctx, ids); err != nil {
			s.log.WarnContext(ctx, "reading where organisations' members land", "err", err)
			return out
		}
	}
	base := s.publicBase()
	for i, id := range ids {
		if u, ok := external[id]; ok {
			out[i] = &store.PortalPlace{Mode: store.PortalExternal, URL: u}
		} else {
			out[i] = &store.PortalPlace{Mode: store.PortalBuiltin, URL: base + store.PortalPath(slugs[i])}
		}
	}
	return out
}

type tenantWithPortal struct {
	store.Tenant
	Portal *store.PortalPlace `json:"portal,omitempty"`
}

// tenantsWithPortals is GET /v1/tenants's items, each with where its members land.
func (s *Server) tenantsWithPortals(ctx context.Context, ts []store.Tenant) []tenantWithPortal {
	ids, slugs := make([]uuid.UUID, len(ts)), make([]string, len(ts))
	for i, t := range ts {
		ids[i], slugs[i] = t.ID, t.Slug
	}
	places := s.portalPlaces(ctx, ids, slugs)
	out := make([]tenantWithPortal, len(ts))
	for i, t := range ts {
		out[i] = tenantWithPortal{Tenant: t, Portal: places[i]}
	}
	return out
}

type choiceWithPortal struct {
	store.TenantChoice
	Portal *store.PortalPlace `json:"portal,omitempty"`
}

// choicesWithPortals is GET /v1/me/tenants's items (for maturad's own tokens), each with where its members land.
func (s *Server) choicesWithPortals(ctx context.Context, cs []store.TenantChoice) []choiceWithPortal {
	ids, slugs := make([]uuid.UUID, len(cs)), make([]string, len(cs))
	for i, c := range cs {
		ids[i], slugs[i] = c.ID, c.Slug
	}
	places := s.portalPlaces(ctx, ids, slugs)
	out := make([]choiceWithPortal, len(cs))
	for i, c := range cs {
		out[i] = choiceWithPortal{TenantChoice: c, Portal: places[i]}
	}
	return out
}
