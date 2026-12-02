// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strings"
)

// adminBindingAction is POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted: an operator vouches
// that a deleted tenant's data is gone, for an app that cannot confirm it. The router lets only operators (with a
// second factor when the installation requires one) reach /admin; the store refuses unless the tenant is deleting
// and records it in the tenant's and the installation's audit logs.
func (s *Server) adminBindingAction(w http.ResponseWriter, r *http.Request) {
	service, ok := strings.CutSuffix(r.PathValue("service"), ":data-deleted")
	if !ok || service == "" {
		problem(w, http.StatusNotFound, "not-found", "not found")
		return
	}
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	b, err := s.store.ConfirmBindingDataDeleted(r.Context(), operatorScope(r), tid, r.PathValue("app"), service)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}
