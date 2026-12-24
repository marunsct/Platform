// SPDX-License-Identifier: Apache-2.0

package api

import "net/http"

// getMember is one member as the member list shows it, with the ETag that a change takes as If-Match.
func (s *Server) getMember(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	uid, ok := pathUUID(w, r, "uid")
	if !ok {
		return
	}
	sc, _, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.store.GetMember(r.Context(), sc, tid, uid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(out.Version))
	writeJSON(w, http.StatusOK, out)
}
