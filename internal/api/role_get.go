// SPDX-License-Identifier: Apache-2.0

package api

import "net/http"

// getRole is one role of an app (operators), with the ETag that a change takes as If-Match.
func (s *Server) getRole(w http.ResponseWriter, r *http.Request) {
	out, err := s.store.GetRole(r.Context(), operatorScope(r), r.PathValue("slug"), r.PathValue("name"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}
