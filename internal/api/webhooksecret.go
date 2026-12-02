// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// defaultWebhookSecretOverlap is how long a replaced webhook signing secret goes on signing when the request does not
// say.
const defaultWebhookSecretOverlap = 24 * time.Hour

// rotateWebhookSecret is POST /admin/v1/apps/{slug}/webhooks/{id}:rotate-secret (webhookAction dispatches it):
// operators give an endpoint a new signing secret, shown once. The one it replaces goes on signing beside it for
// overlap_seconds (default a day; 0 stops it at once), so the receiver can change over without refusing an event.
func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
	var in struct {
		OverlapSeconds *int64 `json:"overlap_seconds"`
	}
	if !decode(w, r, &in) {
		return
	}
	overlap := defaultWebhookSecretOverlap
	if in.OverlapSeconds != nil {
		if *in.OverlapSeconds < 0 || *in.OverlapSeconds > int64(store.MaxWebhookSecretOverlap/time.Second) {
			problem(w, http.StatusUnprocessableEntity, "invalid", "overlap_seconds must be from 0 to 604800 (7 days)")
			return
		}
		overlap = time.Duration(*in.OverlapSeconds) * time.Second
	}
	out, err := s.store.RotateWebhookSecret(r.Context(), operatorScope(r), s.keys, r.PathValue("slug"), id, overlap)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // shown once; the idempotency store keeps no copy
	writeJSON(w, http.StatusOK, out)
}
