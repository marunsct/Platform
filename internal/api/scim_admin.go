// SPDX-License-Identifier: Apache-2.0

package api

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// SCIM setup in a tenant (TS14): owners manage the bearer tokens their identity provider uses; owners and admins
// map SCIM groups (by name, externalId or id) to app roles or to role collections.

func (s *Server) listSCIMTokens(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.store.ListSCIMTokens(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(list), "scim_base_url": s.scimBase(r, tid)})
}

// createSCIMToken makes a token and shows it once; only its SHA-256 is kept. Rotation: create a new token, put it
// in the identity provider, then revoke the old one.
func (s *Server) createSCIMToken(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Name      string     `json:"name"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if !decode(w, r, &in) {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		s.fail(w, r, err)
		return
	}
	token := "scim_" + base64.RawURLEncoding.EncodeToString(b)
	t, err := s.store.CreateSCIMToken(r.Context(), sc, tid, in.Name, hashSCIMToken(token), token[:12], in.ExpiresAt)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"id": t.ID, "tenant_id": t.TenantID, "name": t.Name,
		"prefix": t.Prefix, "created_by": t.CreatedBy, "created_at": t.CreatedAt, "expires_at": t.ExpiresAt,
		"last_used_at": t.LastUsedAt, "token": token, "scim_base_url": s.scimBase(r, tid)})
}

func (s *Server) revokeSCIMToken(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	sc, err := s.ownerAccess(r, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.RevokeSCIMToken(r.Context(), sc, tid, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listSCIMGroupMappings(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, err := s.store.ListSCIMGroupMappings(r.Context(), sc, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(list)})
}

// createSCIMGroupMapping maps a directory group to an app role ({group, app, role}) or to a role collection
// ({group, collection_id}), which is the collection's assignment to the group (202 when the group's members are more
// than one request handles: the collection shows applying until the worker has given them its roles).
func (s *Server) createSCIMGroupMapping(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	var in struct {
		Group        string     `json:"group"`
		App          string     `json:"app"`
		Role         string     `json:"role"`
		CollectionID *uuid.UUID `json:"collection_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.CollectionID != nil && (in.App != "" || in.Role != "") {
		problem(w, http.StatusUnprocessableEntity, "invalid", "give app and role, or collection_id, not both")
		return
	}
	sc, _, err := s.tenantAccess(r, tid, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if in.CollectionID != nil {
		if strings.TrimSpace(in.Group) == "" {
			problem(w, http.StatusUnprocessableEntity, "invalid", "group is required (at most 256 characters)")
			return
		}
		c, err := s.store.GetRoleCollection(r.Context(), sc, tid, *in.CollectionID)
		if errors.Is(err, store.ErrNotFound) {
			problem(w, http.StatusUnprocessableEntity, "invalid", "role collection "+in.CollectionID.String()+
				" does not exist in this organisation")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		a, applying, err := s.store.AssignRoleCollection(r.Context(), sc, tid, c.ID, uuid.Nil, in.Group, "directory")
		if err != nil {
			s.fail(w, r, err)
			return
		}
		status := http.StatusCreated
		if applying {
			status = http.StatusAccepted
		}
		writeJSON(w, status, store.SCIMMappingOfCollection(a, tid, c.Name))
		return
	}
	m, err := s.store.CreateSCIMGroupMapping(r.Context(), sc, tid, in.Group, in.App, in.Role)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) deleteSCIMGroupMapping(w http.ResponseWriter, r *http.Request) {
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
	err = s.store.DeleteSCIMGroupMapping(r.Context(), sc, tid, id)
	if errors.Is(err, store.ErrNotFound) { // perhaps a mapping to a role collection: the collection's assignment
		collection, cerr := s.store.GroupCollectionOf(r.Context(), sc, tid, id)
		if cerr != nil {
			s.fail(w, r, cerr)
			return
		}
		applying, err := s.store.UnassignRoleCollection(r.Context(), sc, tid, collection, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if applying {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
