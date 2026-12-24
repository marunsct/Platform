// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// Role collections (docs/review/2026-11-30-portals-roles-linking.md §2.3, §2.4): bundles of roles of several apps,
// given to people directly, through an invitation, a sign-up link or a directory group. Owners and admins manage them
// (operators with support access read them); a member reads what they hold through their own access. A change that
// is more than one request handles (store.CollectionInRequest, store.CollectionWorkInRequest) answers 202 and the worker (internal/access) finishes it.

func (s *Server) listRoleCollections(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.store.ListRoleCollections(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) createRoleCollection(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Name        string                     `json:"name"`
		Description string                     `json:"description"`
		OnJoin      bool                       `json:"on_join"`
		Items       []store.RoleCollectionItem `json:"items"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.CreateRoleCollection(r.Context(), sc, tid, store.NewRoleCollection{Name: in.Name,
		Description: in.Description, OnJoin: in.OnJoin, Items: in.Items})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) getRoleCollection(w http.ResponseWriter, r *http.Request) {
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	out, err := s.store.GetRoleCollection(r.Context(), sc, tid, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}

// collectionRequest reads {tid} and {id} and checks that the caller manages the tenant's access (or reads it with
// support access).
func (s *Server) collectionRequest(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, store.Scope, bool) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return tid, uuid.Nil, store.Scope{}, false
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return tid, id, store.Scope{}, false
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return tid, id, sc, false
	}
	return tid, id, sc, true
}

// patchRoleCollection carries name, description, on_join and items, with the collection's version (If-Match).
func (s *Server) patchRoleCollection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        *string                     `json:"name"`
		Description *string                     `json:"description"`
		OnJoin      *bool                       `json:"on_join"`
		Items       *[]store.RoleCollectionItem `json:"items"`
	}
	if !decode(w, r, &in) {
		return
	}
	version, err := ifMatch(r)
	if err != nil {
		problem(w, http.StatusBadRequest, "bad-request", err.Error())
		return
	}
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	if in.Items != nil && *in.Items == nil {
		*in.Items = []store.RoleCollectionItem{}
	}
	out, err := s.store.UpdateRoleCollection(r.Context(), sc, tid, id, store.RoleCollectionPatch{Name: in.Name,
		Description: in.Description, OnJoin: in.OnJoin, Items: in.Items}, version)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	status := http.StatusOK
	if out.State == "applying" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, out)
}

// deleteRoleCollection deletes a collection; for many people it takes several transactions within the request
// (store.DeleteRoleCollection), so it answers 204 when it is gone.
func (s *Server) deleteRoleCollection(w http.ResponseWriter, r *http.Request) {
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteRoleCollection(r.Context(), sc, tid, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listCollectionAssignments(w http.ResponseWriter, r *http.Request) {
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	page, ok := pageOf(w, r)
	if !ok {
		return
	}
	list, next, err := s.store.ListCollectionAssignments(r.Context(), sc, tid, id, page)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listPage(list, next))
}

func (s *Server) assignRoleCollection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID *uuid.UUID `json:"user_id"`
		Group  string     `json:"group"`
	}
	if !decode(w, r, &in) {
		return
	}
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	user := uuid.Nil
	if in.UserID != nil {
		user = *in.UserID
	}
	out, applying, err := s.store.AssignRoleCollection(r.Context(), sc, tid, id, user, in.Group, "manual")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	status := http.StatusCreated
	if applying {
		status = http.StatusAccepted
	}
	writeJSON(w, status, out)
}

// assignRoleCollectionMany is POST /v1/tenants/{tid}/role-collections/{id}/assignments:bulk: the collection for several
// members, or for every active one, at once.
func (s *Server) assignRoleCollectionMany(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserIDs    []uuid.UUID `json:"user_ids"`
		AllMembers bool        `json:"all_members"`
	}
	if !decode(w, r, &in) {
		return
	}
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	out, applying, err := s.store.AssignCollectionMany(r.Context(), sc, tid, id, in.UserIDs, in.AllMembers)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if applying {
		status = http.StatusAccepted
	}
	writeJSON(w, status, out)
}

func (s *Server) unassignRoleCollection(w http.ResponseWriter, r *http.Request) {
	tid, id, sc, ok := s.collectionRequest(w, r)
	if !ok {
		return
	}
	aid, ok := pathUUID(w, r, "aid")
	if !ok {
		return
	}
	applying, err := s.store.UnassignRoleCollection(r.Context(), sc, tid, id, aid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if applying {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// getMemberAccess is GET /v1/tenants/{tid}/members/{uid}/access: per app, each role in effect and where it comes
// from (direct, collection, directory, owner). Owners and admins (and operators with support access); a member for
// themselves.
func (s *Server) getMemberAccess(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	uid, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := principalFrom(r.Context())
	switch {
	case m.TenantRole == "owner" || m.TenantRole == "admin" || m.TenantRole == "support":
		if !p.isPerson() && uid != p.UserID { // an agent, or a call delegated to one, reads its own only
			s.fail(w, r, errForbidden)
			return
		}
	case uid != p.UserID:
		s.fail(w, r, errForbidden)
		return
	}
	out, err := s.store.GetMemberAccess(r.Context(), sc, tid, uid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// revokeGrants is POST /v1/tenants/{tid}/grants:revoke: several grants at once, for the review after the change to
// the new access model (§2.5, screen R4). Grants a collection or a directory group made are listed, not revoked.
func (s *Server) revokeGrants(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		IDs []uuid.UUID `json:"ids"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.IDs) == 0 || len(in.IDs) > store.MaxRevokeGrants {
		problem(w, http.StatusBadRequest, "bad-request", "ids: 1 to 500 grant ids")
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.RevokeGrants(r.Context(), sc, tid, in.IDs)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// keepTenantAccess is POST /v1/tenants/{tid}/access:keep: "Keep all" on the review after the change to access only
// through roles (§2.5, screen R4). Owners and admins; it answers the organisation's access state, to_review 0.
func (s *Server) keepTenantAccess(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.KeepTenantAccess(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
