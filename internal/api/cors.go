// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"
)

// CORS for the Portal API only (docs/review/2026-11-30-portals-roles-linking.md §1.3). A preflight, which carries no
// token, is answered when its Origin is a registered origin of an organisation's own portal; the real answer names the
// origin only when it is one of the portal's the token belongs to (portalOfToken). Never "*", never credentials: the
// API takes bearer tokens, not cookies.

// originsEvery is how often a replica reads the registered origins again; a change on this replica is seen at once.
const originsEvery = time.Minute

// originSet is the origins of every connected portal, as this replica last read them.
type originSet struct {
	mu   sync.Mutex
	list []string // sorted
	at   time.Time
}

// portalOriginSets holds each Server's origin set (one per Server, so that tests' servers do not share one).
var portalOriginSets sync.Map // *Server -> *originSet

func (s *Server) portalOrigins() *originSet {
	if o, ok := portalOriginSets.Load(s); ok {
		return o.(*originSet)
	}
	o, _ := portalOriginSets.LoadOrStore(s, &originSet{})
	return o.(*originSet)
}

// forget makes the next question read the origins again.
func (o *originSet) forget() {
	o.mu.Lock()
	o.at = time.Time{}
	o.mu.Unlock()
}

// has says whether origin is a registered origin of a connected portal. A failed read keeps the last list (none at
// first), and is tried again on the next question.
func (o *originSet) has(s *Server, origin string) bool {
	if origin == "" || s.externalPortalsOff {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if time.Since(o.at) >= originsEvery {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		list, err := s.store.PortalOrigins(ctx)
		cancel()
		if err != nil {
			s.log.Warn("reading the origins of organisations' portals", "err", err)
		} else {
			o.list, o.at = list, time.Now()
		}
	}
	_, found := slices.BinarySearch(o.list, origin)
	return found
}

// portalPreflight is OPTIONS /v1/portal/…, outside authentication.
func (s *Server) portalPreflight(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Origin")
	if origin := r.Header.Get("Origin"); s.portalOrigins().has(s, origin) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Methods", "GET")
		h.Set("Access-Control-Allow-Headers", "Authorization")
		h.Set("Access-Control-Max-Age", "600")
	}
	w.WriteHeader(http.StatusNoContent)
}

// allowPortalOrigin names the request's origin in the answer when it is one of the origins of the portal whose token
// the request carries.
func allowPortalOrigin(w http.ResponseWriter, r *http.Request, origins []string) {
	if origin := r.Header.Get("Origin"); origin != "" && slices.Contains(origins, origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}

// allowPortalRefusal lets an organisation's own portal read why the Portal API refused its call before the token's
// portal is known (an expired or revoked token, a rate limit): the answer names the request's origin when it is a
// registered origin of any connected portal, and shows Retry-After and WWW-Authenticate. Such an answer holds only the
// refusal; a successful answer still names only the origins of the token's own portal (portalOfToken).
func (s *Server) allowPortalRefusal(w http.ResponseWriter, r *http.Request) {
	if !portalAPIRoute(r) {
		return
	}
	h := w.Header()
	h.Add("Vary", "Origin")
	if origin := r.Header.Get("Origin"); s.portalOrigins().has(s, origin) {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Expose-Headers", "Retry-After, WWW-Authenticate")
	}
}
