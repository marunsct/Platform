// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"

	"github.com/google/uuid"
)

// rotateWebhookSecret is POST /admin/v1/apps/{slug}/webhooks/{id}:rotate-secret (webhookAction dispatches it).
func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request, _ uuid.UUID) {
	notImplemented(w)
}
