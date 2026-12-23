// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type project struct{ ID, TenantID, Name string }

type task struct{ ID, TenantID, ProjectID, Title string }

// ownsProject says whether the project exists and belongs to the tenant. The caller holds a.mu.
func (a *notesApp) ownsProject(id, tenant string) bool {
	for _, p := range a.projects {
		if p.ID == id && p.TenantID == tenant {
			return true
		}
	}
	return false
}

// nestedRoutes are projects, and tasks that live in a project: the nested resources of the manifest.
func (a *notesApp) nestedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/projects", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.write")
		if !ok {
			return
		}
		var in struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		p := project{ID: uuid.NewString(), TenantID: c.TenantID, Name: in.Name}
		a.mu.Lock()
		a.projects = append(a.projects, p)
		a.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": p.ID, "name": p.Name})
	})
	mux.HandleFunc("GET /api/projects", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.read")
		if !ok {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		out := []project{}
		for _, p := range a.projects {
			if p.TenantID == c.TenantID {
				out = append(out, p)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /api/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.read")
		if !ok {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, p := range a.projects {
			if p.ID == r.PathValue("id") && p.TenantID == c.TenantID {
				_ = json.NewEncoder(w).Encode(p)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})

	mux.HandleFunc("POST /api/projects/{pid}/tasks", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.write")
		if !ok {
			return
		}
		var in struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.leak.taskCreateAnyParent && !a.ownsProject(r.PathValue("pid"), c.TenantID) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		t := task{ID: uuid.NewString(), TenantID: c.TenantID, ProjectID: r.PathValue("pid"), Title: in.Title}
		a.tasks = append(a.tasks, t)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": t.ID, "title": t.Title})
	})
	// the tasks of a project that hold q
	tasksOf := func(perm string, any bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c, ok := a.auth(w, r, perm)
			if !ok {
				return
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if !any && !a.ownsProject(r.PathValue("pid"), c.TenantID) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			out := []task{}
			for _, t := range a.tasks {
				if t.ProjectID == r.PathValue("pid") && strings.Contains(t.Title, r.URL.Query().Get("q")) &&
					(any || t.TenantID == c.TenantID) {
					out = append(out, t)
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		}
	}
	mux.HandleFunc("GET /api/projects/{pid}/tasks", tasksOf("note.read", a.leak.taskListAnyParent))
	mux.HandleFunc("GET /api/projects/{pid}/tasks/export", tasksOf("note.read", false))
	// found: the task is the caller's, in the project of the path (or by its id alone, when the app was told to)
	found := func(r *http.Request, c *appClaims) int {
		for i, t := range a.tasks {
			if t.ID != r.PathValue("id") {
				continue
			}
			if a.leak.taskByIDOnly || (t.TenantID == c.TenantID && t.ProjectID == r.PathValue("pid")) {
				return i
			}
		}
		return -1
	}
	mux.HandleFunc("GET /api/projects/{pid}/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.read")
		if !ok {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if i := found(r, c); i >= 0 {
			_ = json.NewEncoder(w).Encode(a.tasks[i])
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("PATCH /api/projects/{pid}/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.write")
		if !ok {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if i := found(r, c); i >= 0 {
			var in struct{ Title string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			a.tasks[i].Title = in.Title
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("DELETE /api/projects/{pid}/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := a.auth(w, r, "note.write")
		if !ok {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if i := found(r, c); i >= 0 {
			a.tasks = slices.Delete(a.tasks, i, i+1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
}
