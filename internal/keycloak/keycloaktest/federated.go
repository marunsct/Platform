// SPDX-License-Identifier: Apache-2.0

package keycloaktest

import (
	"encoding/json"
	"net/http"
	"sort"
)

// FederatedIdentity is a fake link of an account to an identity provider, as Keycloak represents it.
type FederatedIdentity struct {
	IdentityProvider string `json:"identityProvider"`
	UserID           string `json:"userId"`
	UserName         string `json:"userName"`
}

// Link links the account to the identity provider alias, as a sign-in through it or kc_action=idp_link would, under
// the provider's id extID and name username. An earlier link to the same provider is replaced.
func (f *Server) Link(userID, alias, extID, username string) {
	f.Lock()
	defer f.Unlock()
	f.unlink(userID, alias)
	f.Federated[userID] = append(f.Federated[userID],
		FederatedIdentity{IdentityProvider: alias, UserID: extID, UserName: username})
}

// Unlink removes the account's link to the provider, as Keycloak's account page would; it says whether there was one.
func (f *Server) Unlink(userID, alias string) bool {
	f.Lock()
	defer f.Unlock()
	return f.unlink(userID, alias)
}

// Links returns the aliases of the providers the account is linked to, sorted.
func (f *Server) Links(userID string) []string {
	f.Lock()
	defer f.Unlock()
	out := []string{}
	for _, l := range f.Federated[userID] {
		out = append(out, l.IdentityProvider)
	}
	sort.Strings(out)
	return out
}

func (f *Server) unlink(userID, alias string) bool {
	list := f.Federated[userID]
	for i, l := range list {
		if l.IdentityProvider == alias {
			f.Federated[userID] = append(list[:i:i], list[i+1:]...)
			return true
		}
	}
	return false
}

// serveFederated answers the federated-identity routes of the admin API as Keycloak 26.8.2 was seen to: a missing
// account is 404; a second link to the same provider is 409; removing a link that is not there is 404 ("Link not
// found"), except for a provider the realm does not have, which is 204, as is adding a link to one (nothing is
// stored). It says whether the route was one of them. The server is locked.
func (f *Server) serveFederated(w http.ResponseWriter, r *http.Request, route string, parts []string) bool {
	switch route {
	case "GET users/*/federated-identity", "POST users/*/federated-identity/*", "DELETE users/*/federated-identity/*":
	default:
		return false
	}
	if f.FederatedDown {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return true
	}
	uid := parts[1]
	if _, ok := f.Accounts[uid]; !ok && f.Federated[uid] == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return true
	}
	switch route {
	case "GET users/*/federated-identity":
		list := append([]FederatedIdentity{}, f.Federated[uid]...)
		sort.Slice(list, func(i, j int) bool { return list[i].IdentityProvider < list[j].IdentityProvider })
		writeJSON(w, http.StatusOK, list)
	case "POST users/*/federated-identity/*":
		alias := parts[3]
		if _, ok := f.IdPs[alias]; !ok {
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		for _, l := range f.Federated[uid] {
			if l.IdentityProvider == alias {
				writeJSON(w, http.StatusConflict, map[string]string{"errorMessage": "User is already linked with provider"})
				return true
			}
		}
		var in FederatedIdentity
		_ = json.NewDecoder(r.Body).Decode(&in)
		in.IdentityProvider = alias
		f.Federated[uid] = append(f.Federated[uid], in)
		w.WriteHeader(http.StatusNoContent)
	case "DELETE users/*/federated-identity/*":
		if _, ok := f.IdPs[parts[3]]; !ok {
			f.unlink(uid, parts[3])
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		if !f.unlink(uid, parts[3]) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Link not found"})
			return true
		}
		w.WriteHeader(http.StatusNoContent)
	}
	return true
}
