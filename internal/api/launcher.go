// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"slices"

	"github.com/marunsct/Platform/internal/store"
)

// launcher is GET /v1/tenants/{tid}/launcher (access features §3.2): the apps of the organisation the caller may open,
// each with the address that opens it in this organisation. Any active member; an app the caller holds no role in is
// not listed, and apps without a launch address are listed (not launchable) to owners and admins only, so that they
// see what is missing. Not cached by anyone: it follows role changes at once. A launchable item's url is maturad's
// launch address with a ticket when the caller's token names its sign-in session, and app_url the app's own address.
func (s *Server) launcher(w http.ResponseWriter, r *http.Request) {
	tid, ok := pathUUID(w, r, "tid")
	if !ok {
		return
	}
	sc, m, err := s.tenantAccess(r, tid, false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items, err := s.store.Launcher(r.Context(), sc, tid, principalFrom(r.Context()).UserID, m.TenantRole)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if manager := m.TenantRole == "owner" || m.TenantRole == "admin"; !manager {
		items = slices.DeleteFunc(items, func(it store.LauncherItem) bool { return !it.Launchable })
	}
	s.withLaunchTickets(r, tid, items) // launch.go: the tile opens the app in this organisation
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(items)})
}
