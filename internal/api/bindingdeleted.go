// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"strings"

	"github.com/marunsct/Platform/internal/store"
)

// adminBindingAction is POST /admin/v1/tenants/{tid}/apps/{app}/bindings/{service}:data-deleted: an operator vouches
// that a deleted tenant's data is gone, for an app that cannot confirm it. The router lets only operators (with a
// second factor when the installation requires one) reach /admin; the store refuses unless the tenant is deleting
// and records it in the tenant's and the installation's audit logs. Where a check login is registered the word is
// weighed against Matura's own count (ADR 0012 §5.2): 202 queues one, 409 data-held refuses, and override_hold with a
// reason finishes the deletion on purpose; only an operator's own sign-in may override.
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
	var in struct {
		OverrideHold bool   `json:"override_hold"`
		Reason       string `json:"reason"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	// ending a deletion against Matura's own count is a person's decision, like approving a map (review M7)
	if in.OverrideHold && !personalOperator(w, r) {
		return
	}
	b, queued, err := s.store.VouchBindingDataDeleted(r.Context(), operatorScope(r), tid, r.PathValue("app"), service,
		store.DataVouch{OverrideHold: in.OverrideHold, Reason: in.Reason})
	if err != nil {
		if !dataHeld(w, err) {
			s.fail(w, r, err)
		}
		return
	}
	if queued != nil {
		// a check login is registered and no check is recent: Matura counts first, and the operator asks again
		writeJSON(w, http.StatusAccepted, map[string]any{"run": queued, "binding": b, "detail": "Matura is counting " +
			"what the app still holds; call this again when the run has finished"})
		return
	}
	writeJSON(w, http.StatusOK, b)
}
