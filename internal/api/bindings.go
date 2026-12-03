// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/reqinfo"
	"github.com/marunsct/Platform/internal/store"
)

// An app's bindings (technical specification §7.9.4): each tenant's share of each service the app declares. The
// tenant is named in the query or the body; the placement calls (placements.go) are these for the service "main".

// bindingService returns the calling app and the service a binding path names ("{service}" or "{service}:<action>").
func bindingService(w http.ResponseWriter, r *http.Request) (store.App, string, string, bool) {
	app, ok := ownApp(w, r)
	if !ok {
		return app, "", "", false
	}
	service, action, _ := strings.Cut(r.PathValue("service"), ":")
	return app, service, action, true
}

// namedTenant is the tenant a call names, which it must; it is noted for the request log.
func namedTenant(w http.ResponseWriter, r *http.Request, raw string) (uuid.UUID, bool) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		problem(w, http.StatusUnprocessableEntity, "invalid", "tenant is required: a tenant id")
		return uuid.Nil, false
	}
	if info := reqinfo.From(r.Context()); info != nil {
		noteTenant(info, raw)
	}
	return id, true
}

func (s *Server) appListBindings(w http.ResponseWriter, r *http.Request) {
	app, ok := ownApp(w, r)
	if !ok {
		return
	}
	// without a tenant, ?state= lists the app's bindings of every tenant in that state: what the agent beside the app
	// catches up with after a restart (ADR 0012 §7.3)
	if state := r.URL.Query().Get("state"); state != "" && r.URL.Query().Get("tenant") == "" {
		if !slices.Contains([]string{"requested", "provisioned", "ready", "retiring", "deleted", "failed"}, state) {
			problem(w, http.StatusUnprocessableEntity, "invalid", "state is requested, provisioned, ready, retiring, deleted or failed")
			return
		}
		out, err := s.store.AppBindingsByState(r.Context(), app, state)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
		return
	}
	tid, ok := namedTenant(w, r, r.URL.Query().Get("tenant"))
	if !ok {
		return
	}
	out, err := s.store.AppBindings(r.Context(), app, tid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) appGetBinding(w http.ResponseWriter, r *http.Request) {
	app, service, action, ok := bindingService(w, r)
	if !ok {
		return
	}
	if action != "" {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	tid, ok := namedTenant(w, r, r.URL.Query().Get("tenant"))
	if !ok {
		return
	}
	b, err := s.store.AppBinding(r.Context(), app, tid, service)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// appPutBinding registers storage the app created itself (manager: app).
func (s *Server) appPutBinding(w http.ResponseWriter, r *http.Request) {
	app, service, action, ok := bindingService(w, r)
	if !ok {
		return
	}
	if action != "" {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		Tenant string `json:"tenant"`
		store.AppStorage
	}
	if !decode(w, r, &in) {
		return
	}
	tid, ok := namedTenant(w, r, in.Tenant)
	if !ok {
		return
	}
	b, err := s.store.RegisterBinding(r.Context(), app, tid, service, in.AppStorage)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// appBindingAction handles POST {service}:ready and {service}:deleted.
func (s *Server) appBindingAction(w http.ResponseWriter, r *http.Request) {
	app, service, action, ok := bindingService(w, r)
	if !ok {
		return
	}
	if action != "ready" && action != "deleted" {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		Tenant string `json:"tenant"`
		// Report is the app's own account of what it deleted, with :deleted (ADR 0012 §5.1)
		Report json.RawMessage `json:"report"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Report) > 0 && action != "deleted" {
		problem(w, http.StatusUnprocessableEntity, "invalid", "report goes with :deleted only")
		return
	}
	report, err := store.ParseAppDataReport(in.Report)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tid, ok := namedTenant(w, r, in.Tenant)
	if !ok {
		return
	}
	var b store.Binding
	if action == "deleted" {
		b, err = s.store.BindingDataDeletedWith(r.Context(), app, tid, service, report)
	} else {
		b, err = s.store.BindingReady(r.Context(), app, tid, service)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// appBindingCredentials returns the login of a platform-managed binding; without a tenant, of the app binding that
// the app's shared tenants use.
func (s *Server) appBindingCredentials(w http.ResponseWriter, r *http.Request) {
	app, service, action, ok := bindingService(w, r)
	if !ok {
		return
	}
	if action != "" {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	var in struct {
		Tenant  *string `json:"tenant"`
		Purpose string  `json:"purpose"`
	}
	if r.ContentLength != 0 && !decode(w, r, &in) {
		return
	}
	if in.Purpose != "" && in.Purpose != "runtime" && in.Purpose != "migrate" {
		problem(w, http.StatusUnprocessableEntity, "invalid", "purpose is runtime (default) or migrate")
		return
	}
	var tid uuid.UUID
	// a tenant that is named must be one: a mistake must not answer with what belongs to no tenant
	if in.Tenant != nil {
		if tid, ok = namedTenant(w, r, *in.Tenant); !ok {
			return
		}
	}
	c, err := s.store.BindingCredentials(r.Context(), s.keys, app, tid, service, in.Purpose == "migrate")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, c)
}
