// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"

	"github.com/marunsct/Platform/internal/store"
)

// Operator API tokens: scoped, expiring credentials for operator automation.

func (s *Server) listOperatorTokens(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

func (s *Server) createOperatorToken(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

func (s *Server) revokeOperatorToken(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

// serveOperatorToken takes a request that carries an operator token: it authenticates it, serves it with next, and
// answers true. False leaves the request to the sign-in's authentication. No token exists yet, so it is always
// false, and such a bearer value is refused like any other that is not an access token.
func (s *Server) serveOperatorToken(http.ResponseWriter, *http.Request, store.Actor, http.Handler) bool {
	return false
}
