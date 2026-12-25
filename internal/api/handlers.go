// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	u, err := s.store.GetUser(r.Context(), p.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	create, err := s.canCreateTenant(r.Context(), p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{"user": u, "operator": p.Operator, "tenant_signup": s.tenantSignup(),
		"can_create_tenant": create && p.isPerson()}
	if p.refused == errOperatorSecondFactor { // the portal leads them to give one
		out["operator_second_factor_required"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

var errSignupMemberTenant = &apiProblem{http.StatusForbidden, "tenant-signup-closed", "people who joined through a " +
	"sign-up link do not create organisations here; ask the installation's operators"}

// --- tenants ------------------------------------------------------------------------------------------------------

// listTenants is GET /v1/tenants: the caller's organisations (an operator's: every one), by slug, a page at a time.
func (s *Server) listTenants(w http.ResponseWriter, r *http.Request) {
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	p := principalFrom(r.Context())
	q := store.TenantListQuery{Page: page}
	if !p.isPerson() { // an agent learns of its token's organisation only
		q.Only = p.TokenTenant
		if q.Only == uuid.Nil {
			writeJSON(w, http.StatusOK, listPage([]store.Tenant{}, ""))
			return
		}
	}
	ts, next, err := s.store.ListTenants(r.Context(), store.Scope{UserID: p.UserID, Operator: p.Operator}, q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(s.tenantsWithPortals(r.Context(), ts), next)) // portalapi.go
}

func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Slug    string     `json:"slug"`
		Name    string     `json:"name"`
		Kind    string     `json:"kind"`
		Plan    string     `json:"plan"`
		OwnerID *uuid.UUID `json:"owner_id"` // operators only: create on someone's behalf
		// operators only: create it without a member and invite this address to be its owner
		OwnerEmail *string `json:"owner_email"`
	}
	if !decode(w, r, &in) {
		return
	}
	p := principalFrom(r.Context())
	extras := in.Plan != "" || in.OwnerID != nil || in.OwnerEmail != nil || (in.Kind != "" && in.Kind != "company")
	if p.refused != nil && (s.operatorSignup || extras) {
		s.fail(w, r, p.refused)
		return
	}
	if s.operatorSignup && !p.Operator {
		s.auditDenied(r, "tenant-signup-closed")
		problem(w, http.StatusForbidden, "tenant-signup-closed",
			"only the installation's operators create organisations here; ask one of them")
		return
	}
	owner := p.UserID
	if !p.Operator && extras {
		s.fail(w, r, errForbidden)
		return
	}
	if create, err := s.canCreateTenant(r.Context(), p); err != nil {
		s.fail(w, r, err)
		return
	} else if !create {
		s.auditDenied(r, "tenant-signup-closed")
		s.fail(w, r, errSignupMemberTenant)
		return
	}
	if in.OwnerEmail != nil {
		if in.OwnerID != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid", "give owner_id or owner_email, not both")
			return
		}
		s.createTenantAwaitingOwner(w, r, store.NewTenant{Slug: in.Slug, Name: in.Name, Kind: in.Kind, Plan: in.Plan},
			*in.OwnerEmail)
		return
	}
	if in.OwnerID != nil {
		owner = *in.OwnerID
	}
	t, err := s.store.CreateTenant(r.Context(), store.Scope{UserID: p.UserID, Operator: p.Operator},
		store.NewTenant{Slug: in.Slug, Name: in.Name, Kind: in.Kind, Plan: in.Plan}, owner)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) getTenant(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	t, err := s.store.GetTenant(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := tenantOut{Tenant: tenantFor(sc, t)}
	switch m.TenantRole {
	case "owner", "admin", "support": // how access to apps works here, for those who manage it (and support reads)
		a, err := s.store.GetTenantAccess(r.Context(), sc, tid)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out.Access = &a
	}
	w.Header().Set("ETag", etag(t.Version))
	writeJSON(w, http.StatusOK, out)
}

// tenantOut is a tenant as GET /v1/tenants/{tid} shows it: with Access for owners, admins and support access.
type tenantOut struct {
	store.Tenant
	Access *store.TenantAccess `json:"access,omitempty"`
}

func etag(v int64) string { return `"` + strconv.FormatInt(v, 10) + `"` }

func (s *Server) patchTenant(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Name          *string `json:"name"`
		Plan          *string `json:"plan"`
		Status        *string `json:"status"`
		Reason        string  `json:"reason"`
		SupportAccess *string `json:"support_access"`
		// Assistant is the organisation's own setting for the in-product assistant: on, off, or default
		Assistant *string `json:"assistant"`
	}
	if !decode(w, r, &in) {
		return
	}
	// each of these is its own change, made in one transaction: a request that named one of them with other fields
	// could commit half of what it asked (docs/review/2026-11-29-backend.md A12 item 3)
	fields := 0
	for _, set := range []bool{in.Name != nil, in.Plan != nil, in.SupportAccess != nil, in.Status != nil,
		in.Assistant != nil} {
		if set {
			fields++
		}
	}
	if fields > 1 && (in.Status != nil || in.Assistant != nil) {
		problem(w, http.StatusUnprocessableEntity, "invalid", "status and assistant are each changed on their own, "+
			"not with other fields (or use POST /admin/v1/tenants/{tid}:suspend and :resume)")
		return
	}
	var assistantOn *bool
	if in.Assistant != nil {
		switch *in.Assistant {
		case "on", "off":
			on := *in.Assistant == "on"
			assistantOn = &on
		case "default":
		default:
			problem(w, http.StatusUnprocessableEntity, "invalid", "assistant must be on, off or default")
			return
		}
	}
	sc, m, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if (in.Plan != nil || in.Status != nil) && !sc.Operator {
		s.fail(w, r, errForbidden)
		return
	}
	if in.SupportAccess != nil || in.Assistant != nil {
		// the tenant's owners decide about support access (§5.3) and the assistant (assistant design §8.2): operator scope does not, so an operator needs to be
		// an owner here, not merely to hold the operator role
		if sc.Operator {
			m, err = s.store.MembershipOf(r.Context(), tid, principalFrom(r.Context()).UserID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.fail(w, r, err)
				return
			}
		}
		if m.TenantRole != "owner" {
			s.fail(w, r, errForbidden)
			return
		}
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	var t store.Tenant
	switch {
	case in.Assistant != nil:
		t, err = s.store.SetTenantAssistant(r.Context(), sc, tid, assistantOn, ver)
		if err != nil {
			s.fail(w, r, err)
			return
		}
	case in.Status != nil: // the same as :suspend and :resume
		act := map[string]string{"suspended": "suspend", "active": "resume"}[*in.Status]
		if act == "" {
			problem(w, http.StatusUnprocessableEntity, "invalid",
				"status can be set to active or suspended; delete a tenant with DELETE")
			return
		}
		t, err = s.store.ChangeTenantStatus(r.Context(), sc, tid, store.TenantAction{Do: act, Reason: in.Reason,
			IfVersion: ver})
		if err != nil {
			s.fail(w, r, err)
			return
		}
	default:
		t, err = s.store.UpdateTenant(r.Context(), sc, tid, store.TenantPatch{Name: in.Name, Plan: in.Plan,
			SupportAccess: in.SupportAccess}, ver)
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	w.Header().Set("ETag", etag(t.Version))
	writeJSON(w, http.StatusOK, tenantFor(sc, t))
}

// tenantFor hides the operator's status reason from everyone else.
func tenantFor(sc store.Scope, t store.Tenant) store.Tenant {
	if !sc.Operator {
		t.StatusReason = nil
	}
	return t
}

// deleteTenant starts the grace period (TN-3): the tenant is pending deletion and can be restored until
// purge_after, when the purger deletes it (TN-5). Owners and operators.
func (s *Server) deleteTenant(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !sc.Operator && m.TenantRole != "owner" {
		s.fail(w, r, errForbidden)
		return
	}
	s.startDeletion(w, r, sc, tid)
}

// startDeletion reads the deletion options (operators: grace_days and reason) and marks the tenant pending deletion.
func (s *Server) startDeletion(w http.ResponseWriter, r *http.Request, sc store.Scope, tid uuid.UUID) {
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	q := r.URL.Query()
	grace := s.deleteGrace
	if g := q.Get("grace_days"); g != "" {
		days, err := strconv.Atoi(g)
		if err != nil || days < 0 || days > 365 {
			problem(w, http.StatusBadRequest, "bad-request", "grace_days must be a whole number from 0 to 365")
			return
		}
		if !sc.Operator {
			s.fail(w, r, errForbidden)
			return
		}
		grace = time.Duration(days) * 24 * time.Hour
	}
	reason := q.Get("reason")
	if reason != "" && !sc.Operator {
		reason = ""
	}
	t, err := s.store.ChangeTenantStatus(r.Context(), sc, tid, store.TenantAction{Do: "delete", Grace: grace,
		Reason: reason, IfVersion: ver})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, tenantFor(sc, t))
}

// tenantAction serves POST /v1/tenants/{tid}:restore (owners and operators).
func (s *Server) tenantAction(w http.ResponseWriter, r *http.Request) {
	raw, found := strings.CutSuffix(r.PathValue("tid"), ":restore")
	tid, err := uuid.Parse(raw)
	if !found || err != nil {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	sc, m, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !sc.Operator && m.TenantRole != "owner" {
		s.fail(w, r, errForbidden)
		return
	}
	t, err := s.store.ChangeTenantStatus(r.Context(), sc, tid, store.TenantAction{Do: "restore"})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tenantFor(sc, t))
}

// --- workspaces ---------------------------------------------------------------------------------------------------

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	ws, next, err := s.store.ListWorkspaces(r.Context(), sc, tid, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(ws, next))
}

func (s *Server) createWorkspace(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ws, err := s.store.CreateWorkspace(r.Context(), sc, tid, in.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, ws)
}

func (s *Server) patchWorkspace(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	wid, ok := pathUUID(w, r, "wid")
	if !ok {
		return
	}
	var in struct {
		Name   *string `json:"name"`
		Status *string `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ws, err := s.store.UpdateWorkspace(r.Context(), sc, tid, wid, store.WorkspacePatch{Name: in.Name, Status: in.Status,
		IfVersion: ver})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(ws.Version))
	writeJSON(w, http.StatusOK, ws)
}

// --- members ------------------------------------------------------------------------------------------------------

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	q := store.MemberQuery{Page: page}
	if q.Q, ok = searchOf(w, r); !ok {
		return
	}
	if q.Role, ok = oneOf(w, r, "role", "owner", "admin", "billing", "member"); !ok {
		return
	}
	if q.Status, ok = oneOf(w, r, "status", "active", "deactivated"); !ok {
		return
	}
	if q.Source, ok = oneOf(w, r, "source", "other", "signup"); !ok {
		return
	}
	if q.Users, ok = userIDsOf(w, r); !ok {
		return
	}
	if q.Count, ok = countOf(w, r); !ok {
		return
	}
	ms, next, count, err := s.store.ListMembers(r.Context(), sc, tid, q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := listPage(ms, next)
	if q.Count {
		out["count"] = count
	}
	writeJSON(w, http.StatusOK, out)
}

var errDirectAdd = &apiProblem{http.StatusForbidden, "domain-not-verified", "only people whose email is in a " +
	"domain your organisation has verified can be added directly; invite everyone else"}

// addMember adds someone who already has an account, without asking them: operators may add anyone, others only
// accounts whose verified email is in a domain the tenant verified (§5.1.2). Everyone else is invited and accepts.
// Refusals do not depend on whether an account exists.
func (s *Server) addMember(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		UserID     *uuid.UUID `json:"user_id"`
		Email      string     `json:"email"`
		TenantRole string     `json:"tenant_role"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.TenantRole == "" {
		in.TenantRole = "member"
	}
	if in.TenantRole == "owner" && !sc.Operator && m.TenantRole != "owner" {
		s.fail(w, r, errForbidden)
		return
	}
	uid, err := s.userToAdd(r, tid, in.UserID, in.Email)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.AddMember(r.Context(), sc, tid, uid, in.TenantRole)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// userToAdd finds the account addMember names and checks the caller may add it without its consent.
func (s *Server) userToAdd(r *http.Request, tid uuid.UUID, id *uuid.UUID, email string) (uuid.UUID, error) {
	ctx, operator := r.Context(), principalFrom(r.Context()).Operator
	if id == nil && email == "" {
		return uuid.Nil, &apiProblem{http.StatusUnprocessableEntity, "invalid", "give user_id or email"}
	}
	verified := func(email string) error {
		ok, err := s.store.IsVerifiedDomain(ctx, tid, email)
		if err == nil && !ok {
			err = errDirectAdd
		}
		return err
	}
	if id == nil {
		if !operator { // before the lookup, so the answer says nothing about the address
			if err := verified(email); err != nil {
				return uuid.Nil, err
			}
		}
		u, err := s.store.FindUserByEmail(ctx, email)
		if errors.Is(err, store.ErrNotFound) {
			err = &apiProblem{http.StatusUnprocessableEntity, "invalid",
				"no account uses this email yet; invite the person instead"}
		}
		return u.ID, err
	}
	if operator {
		return *id, nil
	}
	u, err := s.store.GetUser(ctx, *id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return uuid.Nil, errDirectAdd
	case err != nil:
		return uuid.Nil, err
	case u.Email == nil || !u.EmailVerified:
		return uuid.Nil, errDirectAdd
	}
	return u.ID, verified(*u.Email)
}

func (s *Server) patchMember(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	uid, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	var in struct {
		TenantRole *string `json:"tenant_role"`
		Status     *string `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// the store refuses anyone but an owner a change to or from owner
	out, err := s.store.UpdateMember(r.Context(), sc, tid, uid, store.MemberPatch{TenantRole: in.TenantRole,
		Status: in.Status, IfVersion: ver})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	uid, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	p := principalFrom(r.Context())
	if uid == p.UserID && !p.isPerson() { // leaving an organisation is the person's own decision
		person(w, r)
		return
	}
	// anyone may leave a tenant; removing others needs owner or admin
	sc, _, err := s.tenantAccess(r, tid, uid != p.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.RemoveMember(r.Context(), sc, tid, uid); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- apps ---------------------------------------------------------------------------------------------------------

// appsOf are the apps a caller who is not an operator sees: those the organisations they belong to have or had, for an
// owner or admin also the names of the others, and for an agent's token, its own or one delegated to it, those of the
// organisation it was issued for alone (§20.3).
func (s *Server) appsOf(r *http.Request, p Principal) ([]store.PublicApp, error) {
	var in *uuid.UUID
	if !p.isPerson() {
		in = &p.TokenTenant
	}
	return s.store.ListAppsFor(r.Context(), p.UserID, in)
}

// listApps lists every app, whole, to operators, and to anyone else the public part of those appsOf gives.
func (s *Server) listApps(w http.ResponseWriter, r *http.Request) {
	if p := principalFrom(r.Context()); !p.Operator {
		apps, err := s.appsOf(r, p)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(apps)})
		return
	}
	apps, err := s.store.ListApps(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(apps)})
}

// applyApp registers or updates an app from its manifest. ?dry_run=true answers what that would do and stores
// nothing; any other value is refused, so that a mistyped one never applies.
func (s *Server) applyApp(w http.ResponseWriter, r *http.Request) {
	var dryRun bool
	if v, asked := r.URL.Query()["dry_run"]; asked {
		if len(v) != 1 || (v[0] != "true" && v[0] != "false") {
			problem(w, http.StatusBadRequest, "bad-request", "dry_run is true or false")
			return
		}
		dryRun = v[0] == "true"
	}
	var m store.Manifest
	if !decode(w, r, &m) {
		return
	}
	if m.Slug == "" {
		m.Slug = r.PathValue("slug")
	}
	if m.Slug != r.PathValue("slug") {
		problem(w, http.StatusUnprocessableEntity, "invalid", "manifest slug and URL differ")
		return
	}
	p := principalFrom(r.Context())
	out, err := s.applyManifest(r.Context(), store.Scope{UserID: p.UserID, Operator: true}, m, dryRun)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if out.Client.Secret != "" || (out.Webhook != nil && out.Webhook.Secret != "") {
		w.Header().Set("Cache-Control", "no-store")
	}
	writeJSON(w, http.StatusOK, out)
}

// applyManifest registers or updates the app the manifest describes, with its Keycloak client and webhook endpoint,
// or for a dry run says what that would do. sc is an operator's.
func (s *Server) applyManifest(ctx context.Context, sc store.Scope, m store.Manifest, dryRun bool) (out appliedManifest,
	err error) {
	listed := map[string][]string{"tenancy extension": m.Tenancy.Extensions}
	for _, svc := range m.Services {
		listed[fmt.Sprintf("service %q: extension", svc.Name)] = svc.Extensions
	}
	for _, what := range slices.Sorted(maps.Keys(listed)) {
		for _, name := range listed[what] {
			if !slices.Contains(s.postgresExtensions, name) {
				return out, &apiProblem{http.StatusUnprocessableEntity, "invalid", fmt.Sprintf(
					"%s %q is not on this installation's allow-list (MATURA_POSTGRES_EXTENSIONS)", what, name)}
			}
		}
	}
	if raw := m.Auth.BackchannelLogoutURI; raw != "" && s.kc != nil {
		// Keycloak makes this call, so the address is held to the outbound policy as an identity provider's is
		if err := s.outbound.CheckURL(ctx, raw); err != nil {
			return out, &apiProblem{http.StatusUnprocessableEntity, "invalid", "auth.backchannel_logout_uri is an address " +
				"Keycloak may not call: it must be public, or the operator must allow it (MATURA_OUTBOUND_ALLOW)"}
		}
	}
	res, err := s.store.ApplyManifest(ctx, sc, m, dryRun)
	if err != nil {
		return out, err
	}
	client := s.applyClient(ctx, sc, res, dryRun)
	// the address the manifest had before this apply: what an endpoint made from it is found by
	was := res.App.Manifest.WebhookURL()
	for _, c := range res.Changes {
		if c.Path == "events.webhook_url" || c.Path == "events" {
			was = webhookURLOf(c.Before)
		}
	}
	hook, err := s.store.ReconcileManifestWebhook(ctx, sc, s.keys, res.App.Slug, was, res.App.Manifest.WebhookURL(), dryRun)
	if err != nil {
		// the manifest is stored; applying it again retries the endpoint
		s.log.ErrorContext(ctx, "keeping an app's webhook endpoint", "app", res.App.Slug, "err", err)
		hook = &store.WebhookResult{State: "failed", URL: res.App.Manifest.WebhookURL(),
			Detail: "maturad could not make or change the webhook endpoint; apply the manifest again"}
	}
	return appliedManifest{res, client, hook}, nil
}

func (s *Server) listTenantApps(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, member, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.ListTenantApps(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// role collections are read by who manages the organisation, and by operators
	if !slices.Contains([]string{"owner", "admin", "operator", "support"}, member.TenantRole) {
		for i := range out {
			out[i].EveryoneRole = nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) enableApp(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, member, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		DefaultRole string `json:"default_role"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	out, err := s.store.EnableAppFor(r.Context(), sc, tid, r.PathValue("app"), in.DefaultRole)
	if err != nil {
		s.fail(w, r, defaultRoleProblem(err))
		return
	}
	if out.Placement != nil && !seesInstallation(r, member) {
		out.Placement.HideInstallation()
	}
	writeJSON(w, http.StatusOK, out)
}

// defaultRoleProblem is the answer to a refused choice of who gets the app's default role; any other error is itself.
func defaultRoleProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrDefaultRoleFullAccess):
		return &apiProblem{http.StatusUnprocessableEntity, "default-role-full-access", err.Error()}
	case errors.Is(err, store.ErrEveryoneNotOnJoin):
		return &apiProblem{http.StatusConflict, "everyone-not-on-join", err.Error()}
	case errors.Is(err, store.ErrEveryoneFullAccess):
		return &apiProblem{http.StatusConflict, "everyone-full-access", err.Error()}
	case errors.Is(err, store.ErrAccessChangePending):
		return &apiProblem{http.StatusConflict, "access-change-pending", err.Error()}
	}
	return err
}

func (s *Server) disableApp(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.DisableApp(r.Context(), sc, tid, r.PathValue("app")); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- grants -------------------------------------------------------------------------------------------------------

func (s *Server) listGrants(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := store.GrantFilter{App: r.URL.Query().Get("app")}
	if f.Users, ok = userIDsOf(w, r); !ok {
		return
	}
	if f.EarlierRule, ok = oneOf(w, r, "earlier_rule", "default", "admin"); !ok {
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	out, next, err := s.store.ListGrants(r.Context(), sc, tid, f, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(out, next))
}

func (s *Server) createGrant(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		App         string     `json:"app"`
		UserID      uuid.UUID  `json:"user_id"`
		Role        string     `json:"role"`
		WorkspaceID *uuid.UUID `json:"workspace_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.CreateGrant(r.Context(), sc, tid, store.NewGrant{App: in.App, UserID: in.UserID, Role: in.Role,
		WorkspaceID: in.WorkspaceID})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) revokeGrant(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.RevokeGrant(r.Context(), sc, tid, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- app roles (ADR 0008) ----------------------------------------------------------------------------------------

// listRoles lists an app's roles; an app no organisation of the caller's has or had is answered like a missing one.
func (s *Server) listRoles(w http.ResponseWriter, r *http.Request) {
	if p := principalFrom(r.Context()); !p.Operator {
		apps, err := s.appsOf(r, p)
		if err == nil && !slices.ContainsFunc(apps, func(a store.PublicApp) bool { return a.Used && a.Slug == r.PathValue("slug") }) {
			err = store.ErrNotFound
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	out, err := s.store.ListRoles(r.Context(), r.PathValue("slug"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func operatorScope(r *http.Request) store.Scope {
	return store.Scope{UserID: principalFrom(r.Context()).UserID, Operator: true}
}

func (s *Server) createRole(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.CreateRole(r.Context(), operatorScope(r), r.PathValue("slug"),
		store.NewRole{Name: in.Name, Description: in.Description, Permissions: in.Permissions})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchRole(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        *string   `json:"name"`
		Description *string   `json:"description"`
		Permissions *[]string `json:"permissions"`
		IsDefault   *bool     `json:"is_default"`
	}
	if !decode(w, r, &in) {
		return
	}
	ver, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	out, err := s.store.UpdateRole(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("name"),
		store.RolePatch{Name: in.Name, Description: in.Description, Permissions: in.Permissions, IsDefault: in.IsDefault,
			IfVersion: ver})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteRole(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteRole(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("name")); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// webhookURLOf reads an address out of a change's before value, which is the address, or the whole events block when
// that was added or removed as one.
func webhookURLOf(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		u, _ := x["webhook_url"].(string)
		return u
	}
	return ""
}
