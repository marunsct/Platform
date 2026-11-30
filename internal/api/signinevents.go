// SPDX-License-Identifier: Apache-2.0

package api

import "net/http"

// signInEvents is POST /internal/v1/sign-in-events: Keycloak reports a sign-in, a failed one or a sign-out, for the
// audit log.
func (s *Server) signInEvents(w http.ResponseWriter, r *http.Request) { notImplemented(w) }
