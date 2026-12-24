// SPDX-License-Identifier: Apache-2.0

package api

import "net/http"

// getWorkspace is one workspace, with the ETag that a change takes as If-Match.
func (s *Server) getWorkspace(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	wid, ok := pathUUID(w, r, "wid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.GetWorkspace(r.Context(), sc, tid, wid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}
