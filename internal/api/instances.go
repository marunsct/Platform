// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"

	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/store"
)

// The instances operators register for bindings (technical specification §7.9): every kind of engine. The db-servers
// calls (operator.go) are these for Postgres.

func (s *Server) listInstances(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.ListServiceInstances(r.Context(), operatorScope(r), r.URL.Query().Get("kind"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(out)})
}

func (s *Server) createInstance(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind          string          `json:"kind"`
		Name          string          `json:"name"`
		Host          string          `json:"host"`
		Port          int             `json:"port"`
		AdminUser     string          `json:"admin_user"`
		AdminPassword string          `json:"admin_password"`
		SSLMode       string          `json:"sslmode"`
		Region        string          `json:"region"`
		Dedicated     bool            `json:"dedicated"`
		Labels        json.RawMessage `json:"labels"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Kind == "" {
		problem(w, http.StatusUnprocessableEntity, "invalid", "kind is required: postgres or valkey")
		return
	}
	out, err := s.store.CreateServiceInstance(r.Context(), operatorScope(r), s.keys, store.NewDBServer{Kind: in.Kind,
		Name: in.Name, Host: in.Host, Port: in.Port, AdminUser: in.AdminUser, AdminPassword: in.AdminPassword,
		SSLMode: in.SSLMode, Region: in.Region, Dedicated: in.Dedicated, Labels: in.Labels})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) patchInstance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	var in struct {
		Status        *string         `json:"status"`
		Region        *string         `json:"region"`
		Dedicated     *bool           `json:"dedicated"`
		Labels        json.RawMessage `json:"labels"`
		AdminPassword *string         `json:"admin_password"`
	}
	if !decode(w, r, &in) {
		return
	}
	out, err := s.store.UpdateServiceInstance(r.Context(), operatorScope(r), s.keys, id, "", store.DBServerPatch{
		Status: in.Status, Region: in.Region, Dedicated: in.Dedicated, Labels: in.Labels, AdminPassword: in.AdminPassword})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteInstance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteServiceInstance(r.Context(), operatorScope(r), id, ""); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// instanceCheck is what the connection test of an instance found.
type instanceCheck struct {
	OK            bool   `json:"ok"`
	Kind          string `json:"kind"`
	Provider      string `json:"provider,omitempty"`
	ServerVersion string `json:"server_version,omitempty"`
	Cluster       bool   `json:"cluster,omitempty"`
	Error         string `json:"error,omitempty"`
}

// testInstance connects with the stored admin credentials and reports whether bindings can be made on the instance.
func (s *Server) testInstance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUUID(w, r, "id")
	if !ok {
		return
	}
	kind, err := s.store.ServiceInstanceKind(r.Context(), operatorScope(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var c store.ServerCheck
	switch kind {
	case "valkey":
		c, err = (&placement.Valkey{Store: s.store, Keys: s.keys}).Check(r.Context(), id)
	default:
		c, err = s.store.CheckDBServer(r.Context(), operatorScope(r), s.keys, id)
		c.Provider = "postgresql"
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, instanceCheck{OK: c.OK, Kind: kind, Provider: c.Provider, ServerVersion: c.ServerVersion,
		Cluster: c.Cluster, Error: c.Error})
}
