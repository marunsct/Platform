// SPDX-License-Identifier: Apache-2.0

package api

import "net/http"

// The installation's own audit log: its streaming destinations and its export, for operators.

func (s *Server) listInstallationSinks(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

func (s *Server) createInstallationSink(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

func (s *Server) patchInstallationSink(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

func (s *Server) deleteInstallationSink(w http.ResponseWriter, r *http.Request) { notImplemented(w) }

func (s *Server) exportInstallationAudit(w http.ResponseWriter, r *http.Request) { notImplemented(w) }
