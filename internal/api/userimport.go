// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// User import (TS27, technical specification §5.4): operators move people from another identity system (Auth0,
// Clerk, Keycloak; `matura import` converts their exports) into Matura with their organisations and roles.

const (
	importPath = "/admin/v1/users:import"
	// maxImportBody lets a request hold the 1,000 people an import takes with their organisations, roles and collections
	maxImportBody = 8 << 20
)

type importTenant struct {
	Slug       string              `json:"slug"`
	Name       string              `json:"name"`
	TenantRole string              `json:"tenant_role"` // owner, admin, billing or member (default)
	AppRoles   []store.InvitedRole `json:"app_roles"`
	// Collections are the organisation's role collections to give, by name (ignoring case); they must exist there
	Collections []string `json:"collections"`
}

type importUser struct {
	Email         string         `json:"email"`
	EmailVerified bool           `json:"email_verified"`
	FirstName     string         `json:"first_name"`
	LastName      string         `json:"last_name"`
	Disabled      bool           `json:"disabled"`
	Source        string         `json:"source"`      // auth0, clerk, keycloak…
	ExternalID    string         `json:"external_id"` // the id there, kept as a Keycloak attribute
	Tenants       []importTenant `json:"tenants"`
}

type importResult struct {
	Email   string   `json:"email"`
	Status  string   `json:"status"` // created, existing or error
	UserID  string   `json:"user_id,omitempty"`
	Error   string   `json:"error,omitempty"`
	Joined  []string `json:"joined,omitempty"` // tenant slugs
	Created []string `json:"created_tenants,omitempty"`
	Issues  []string `json:"issues,omitempty"` // memberships or roles that could not be made
}

// importRequest is what POST /admin/v1/users:import takes, and what an import job keeps until it has run.
type importRequest struct {
	Users             []importUser `json:"users"`
	SendPasswordEmail bool         `json:"send_password_email"`
}

// POST /admin/v1/users:import {users, send_password_email}: accounts are created at Keycloak (or found by email),
// then tenants are created for their owners, then everyone joins with their tenant and app roles. A tenant that
// exists and has an active owner gets no further owner from an import (store.ImportOwners), and the operator's own
// account joins only tenants it owns (store.ImportSelf). Idempotent: running it again finds the accounts and
// memberships it made. With "Prefer: respond-async" it answers 202 with a job that does the work (jobs.go).
func (s *Server) importUsers(w http.ResponseWriter, r *http.Request) {
	if !principalFrom(r.Context()).Operator {
		problem(w, http.StatusForbidden, "forbidden", "operators only")
		return
	}
	if !s.needKeycloak(w) {
		return
	}
	var in importRequest
	if !decode(w, r, &in) {
		return
	}
	if len(in.Users) == 0 || len(in.Users) > 1000 {
		problem(w, http.StatusUnprocessableEntity, "invalid", "send 1 to 1000 users per request")
		return
	}
	if respondAsync(r) {
		s.startJob(w, r, store.JobUsersImport, in)
		return
	}
	writeJSON(w, http.StatusOK, s.runImport(r.Context(), principalFrom(r.Context()).UserID, in, nil))
}

// importAnswer is what an import answers: the counts and each person's result.
type importAnswer struct {
	Created  int            `json:"created"`
	Existing int            `json:"existing"`
	Failed   int            `json:"failed"`
	Results  []importResult `json:"results"`
}

// runImport does an import for the operator self. progress, when not nil, is told how many of 2 × the people are done:
// each person counts once their account is, and again once their memberships are.
func (s *Server) runImport(ctx context.Context, self uuid.UUID, in importRequest, progress func(done, total int)) importAnswer {
	op := store.Scope{Operator: true}
	results := make([]importResult, len(in.Users))
	ids := make([]uuid.UUID, len(in.Users))
	total, done := 2*len(in.Users), 0
	step := func() {
		done++
		if progress != nil {
			progress(done, total)
		}
	}
	if progress != nil {
		progress(0, total)
	}

	// 1. accounts
	for i, u := range in.Users {
		if i > 0 {
			step()
		}
		res := &results[i]
		res.Email = strings.TrimSpace(u.Email)
		if !strings.Contains(res.Email, "@") {
			res.Status, res.Error = "error", "email is required"
			continue
		}
		acct, err := s.kc.AccountByEmail(ctx, res.Email)
		switch {
		case err == nil:
			res.Status = "existing"
		case errors.Is(err, keycloak.ErrNotFound):
			attrs := map[string][]string{}
			if u.Source != "" {
				attrs["matura_import_source"] = []string{u.Source}
			}
			if u.ExternalID != "" {
				attrs["matura_import_id"] = []string{u.ExternalID}
			}
			id, err := s.kc.CreateAccount(ctx, keycloak.Account{Username: strings.ToLower(res.Email), Email: res.Email,
				EmailVerified: u.EmailVerified, FirstName: u.FirstName, LastName: u.LastName, Enabled: !u.Disabled,
				Attributes: attrs, RequiredActions: []string{"UPDATE_PASSWORD"}})
			if err != nil {
				res.Status, res.Error = "error", "identity provider: "+err.Error()
				continue
			}
			acct = keycloak.Account{ID: id}
			res.Status = "created"
			if in.SendPasswordEmail && !u.Disabled {
				if err := s.kc.ExecuteActionsEmail(ctx, id, []string{"UPDATE_PASSWORD"}); err != nil {
					res.Issues = append(res.Issues, "password email not sent: "+err.Error())
				}
			}
		default:
			res.Status, res.Error = "error", "identity provider: "+err.Error()
			continue
		}
		uid, err := uuid.Parse(acct.ID)
		if err != nil {
			res.Status, res.Error = "error", "identity provider returned an id that is not a UUID"
			continue
		}
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if _, err := s.store.UpsertUser(ctx, store.UserProfile{ID: uid, Email: res.Email, EmailVerified: u.EmailVerified,
			DisplayName: name}); err != nil {
			res.Status, res.Error = "error", err.Error()
			continue
		}
		if u.Disabled {
			if _, err := s.store.SetUserStatus(ctx, op, uid, "deactivated"); err != nil {
				res.Issues = append(res.Issues, "not deactivated: "+err.Error())
			}
		}
		ids[i], res.UserID = uid, uid.String()
	}
	step()

	// 2. owners: tenants that do not exist yet are made with all their owners in the request; in the others the
	// owner role is assigned only if there is no active owner
	type owned struct {
		slug, name string
		users      []int // indexes in in.Users of those it lists as owners
	}
	var asked []*owned // in the order the request names them
	bySlug := map[string]*owned{}
	for i, u := range in.Users {
		if ids[i] == uuid.Nil {
			continue
		}
		for _, t := range u.Tenants {
			if t.TenantRole != "owner" {
				continue
			}
			o := bySlug[t.Slug]
			if o == nil {
				o = &owned{slug: t.Slug, name: t.Name}
				bySlug[t.Slug] = o
				asked = append(asked, o)
			}
			if !slices.ContainsFunc(o.users, func(j int) bool { return ids[j] == ids[i] }) {
				o.users = append(o.users, i)
			}
		}
	}
	tenants := map[string]uuid.UUID{}
	refused := map[string]map[uuid.UUID]string{} // slug → people not made owners, and why
	for _, o := range asked {
		first := o.users[0]
		owners := make([]uuid.UUID, len(o.users))
		for k, i := range o.users {
			owners[k] = ids[i]
		}
		got, err := s.store.TenantBySlug(ctx, o.slug)
		switch {
		case err == nil:
			no, err := s.store.ImportOwners(ctx, op, got.ID, owners)
			if err != nil {
				no = map[uuid.UUID]string{}
				for _, id := range owners {
					no[id] = errorMessage(err)
				}
			}
			tenants[o.slug], refused[o.slug] = got.ID, no
		case errors.Is(err, store.ErrNotFound):
			name := o.name
			if name == "" {
				name = o.slug
			}
			created, err := s.store.CreateTenant(ctx, op, store.NewTenant{Slug: o.slug, Name: name}, owners[0],
				owners[1:]...)
			if err != nil {
				results[first].Issues = append(results[first].Issues, o.slug+": "+err.Error())
				continue
			}
			tenants[o.slug] = created.ID
			results[first].Created = append(results[first].Created, o.slug)
		default:
			results[first].Issues = append(results[first].Issues, o.slug+": "+errorMessage(err))
		}
	}
	for _, u := range in.Users {
		for _, t := range u.Tenants {
			if _, ok := tenants[t.Slug]; ok {
				continue
			}
			if got, err := s.store.TenantBySlug(ctx, t.Slug); err == nil {
				tenants[t.Slug] = got.ID
			}
		}
	}

	// 3. memberships and app roles
	for i, u := range in.Users {
		step()
		if ids[i] == uuid.Nil {
			continue
		}
		res := &results[i]
		for _, t := range u.Tenants {
			tid, ok := tenants[t.Slug]
			if !ok {
				res.Issues = append(res.Issues, t.Slug+": no such organisation, and no owner of it in this import")
				continue
			}
			if t.TenantRole == "owner" { // pass 2 made them one, or says why not; nothing here assigns the role
				if why := refused[t.Slug][ids[i]]; why != "" {
					res.Issues = append(res.Issues, t.Slug+": not made owner: "+why)
					continue
				}
			}
			if ids[i] == self {
				allowed, err := s.store.ImportSelf(ctx, op, tid, self)
				if err != nil {
					res.Issues = append(res.Issues, t.Slug+": "+errorMessage(err))
					continue
				}
				if !allowed {
					res.Issues = append(res.Issues, t.Slug+": not added: "+store.SelfImportRefused)
					continue
				}
			}
			if t.TenantRole != "owner" {
				role := t.TenantRole
				if role == "" {
					role = "member"
				}
				_, err := s.store.AddMember(ctx, op, tid, ids[i], role)
				switch {
				case err == nil, errors.Is(err, store.ErrConflict): // already a member (a rerun)
				default:
					res.Issues = append(res.Issues, t.Slug+": "+errorMessage(err))
					continue
				}
			}
			res.Joined = append(res.Joined, t.Slug)
			if err := s.store.GiveRoleCollections(ctx, op, tid, ids[i], t.Collections); err != nil {
				res.Issues = append(res.Issues, t.Slug+": collections: "+errorMessage(err))
			}
			for _, ar := range t.AppRoles {
				if _, err := s.store.EnableApp(ctx, op, tid, ar.App); err != nil && !errors.Is(err, store.ErrConflict) {
					res.Issues = append(res.Issues, t.Slug+"/"+ar.App+": "+errorMessage(err))
					continue
				}
				if _, err := s.store.CreateGrant(ctx, op, tid, store.NewGrant{App: ar.App, UserID: ids[i], Role: ar.Role,
					WorkspaceID: ar.WorkspaceID}); err != nil && !errors.Is(err, store.ErrConflict) {
					res.Issues = append(res.Issues, t.Slug+"/"+ar.App+":"+ar.Role+": "+errorMessage(err))
				}
			}
		}
	}
	counts := map[string]int{}
	for _, res := range results {
		counts[res.Status]++
	}
	return importAnswer{Created: counts["created"], Existing: counts["existing"], Failed: counts["error"],
		Results: results}
}

func errorMessage(err error) string {
	var inv *store.InvalidError
	var lim *store.LimitError
	switch {
	case errors.As(err, &inv):
		return inv.Msg
	case errors.As(err, &lim):
		return lim.Msg
	}
	return err.Error()
}
