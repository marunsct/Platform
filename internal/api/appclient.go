// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// The states of an app's sign-in client after an apply, or the state a dry run says it would reach.
const (
	clientCreated       = "created"
	clientUpdated       = "updated"
	clientUnchanged     = "unchanged"
	clientUnmanaged     = "unmanaged"      // exists, and Matura did not create it for this app
	clientRefused       = "refused"        // the manifest asks for what Matura does not give a client
	clientFailed        = "failed"         // Keycloak could not be asked or refused; applying again retries
	clientNotConfigured = "not-configured" // maturad has no Keycloak admin access
)

// ClientResult is what an apply did to the app's Keycloak client, or with a dry run would do (RL-1).
type ClientResult struct {
	ClientID string `json:"client_id"`
	State    string `json:"state"`
	// Detail says why the client was left alone or what failed.
	Detail  string                 `json:"detail,omitempty"`
	Changes []store.ManifestChange `json:"changes"`
	// Secret is a confidential client's, in the response that created it only.
	Secret string `json:"secret,omitempty"`
}

// reservedClientIDs are Keycloak's own clients and those of the shipped realm. Whatever a manifest calls its client,
// Matura neither creates nor changes one of these, nor the ones this installation is configured with.
var reservedClientIDs = []string{"account", "account-console", "admin-cli", "broker", "realm-management",
	"security-admin-console", "matura-admin", "matura-api", "matura-console", store.CLIClientID}

func (s *Server) reservedClient(clientID string) bool {
	id := strings.ToLower(clientID)
	own := []string{s.apiAudience, s.invites.ClientID}
	if s.kc != nil {
		own = append(own, s.kc.ClientID())
	}
	return slices.Contains(reservedClientIDs, id) || strings.HasSuffix(id, "-realm") ||
		strings.HasPrefix(id, store.PortalClientPrefix) || // organisations' own portals (portalsettings.go)
		slices.ContainsFunc(own, func(o string) bool { return o != "" && strings.EqualFold(o, id) })
}

// redirectProblem says why a redirect URI would let a client send sign-ins further than one app's pages; "" when it
// would not. A wildcard may only end the path.
func redirectProblem(raw string) string {
	stem := strings.TrimSuffix(raw, "*")
	if raw == "" || strings.Contains(stem, "*") {
		return "may hold a * only at the end of its path"
	}
	u, err := url.Parse(stem)
	switch {
	case err != nil || u.Scheme == "":
		return "is not an absolute URI"
	case slices.Contains([]string{"javascript", "data", "file", "vbscript", "blob", "about"}, u.Scheme):
		return "has a scheme that is not an app's address"
	case u.Fragment != "" || u.User != nil:
		return "may not hold a fragment or a user name"
	case (u.Scheme == "http" || u.Scheme == "https") && u.Host == "":
		return "names no host"
	case stem != raw && u.Host != "" && !strings.HasPrefix(u.Path, "/"):
		return "may hold a * only at the end of its path, after the host and a /"
	case stem != raw && u.Host == "" && u.Path == "" && u.Opaque == "":
		return "is a wildcard for a whole scheme"
	}
	return ""
}

// clientOf is the client the manifest asks for.
func clientOf(app store.App) (keycloak.AppClient, string) {
	auth := app.Manifest.Auth
	out := keycloak.AppClient{ClientID: app.ClientID, Name: app.Name, Public: auth.PublicClient,
		RedirectURIs: auth.RedirectURIs, PostLogoutRedirectURIs: auth.PostLogoutRedirectURIs,
		BackchannelLogoutURI: auth.BackchannelLogoutURI}
	for _, uri := range auth.RedirectURIs {
		if why := redirectProblem(uri); why != "" {
			return out, fmt.Sprintf("redirect URI %q %s", uri, why)
		}
	}
	for _, uri := range auth.PostLogoutRedirectURIs {
		if uri == "+" { // Keycloak: the redirect URIs
			continue
		}
		if why := redirectProblem(uri); why != "" || strings.Contains(uri, "##") {
			return out, fmt.Sprintf("post-logout redirect URI %q %s", uri, why)
		}
	}
	switch {
	case auth.WebOrigins != nil:
		out.WebOrigins = auth.WebOrigins
	case auth.PublicClient && len(auth.RedirectURIs) > 0:
		out.WebOrigins = []string{"+"} // a browser app calls the token endpoint from the pages it signs in to
	}
	return out, ""
}

// appliedManifest answers PUT /admin/v1/apps/{slug}: what happened to the app, and to its client.
type appliedManifest struct {
	store.ApplyResult
	Client ClientResult `json:"client"`
	// Webhook is what happened to the app's webhook endpoint when the manifest names an address (events.webhook_url),
	// or did before; absent otherwise. Its secret is shown in the response that makes the endpoint only.
	Webhook *store.WebhookResult `json:"webhook,omitempty"`
}

// applyClient keeps the app's Keycloak client in step with the manifest just applied, or for a dry run says what
// that would take. The manifest is stored whatever happens to the client: applying it again retries.
func (s *Server) applyClient(ctx context.Context, sc store.Scope, applied store.ApplyResult,
	dryRun bool) ClientResult {
	if dryRun || s.kc == nil {
		app := applied.App
		if dryRun && applied.Created {
			app.ID = uuid.Nil // it has none until the apply is real, so no client is its own yet
		}
		res, _ := s.reconcileClient(ctx, app, dryRun)
		return res
	}
	var res ClientResult
	var done bool
	err := s.store.WithAppClient(ctx, sc, applied.App.Slug,
		func(app store.App) (*store.AppClient, string, any) {
			var record *store.AppClient
			res, record = s.reconcileClient(ctx, app, false)
			done = true
			event := map[string]string{clientCreated: "app.client.created", clientUpdated: "app.client.updated"}[res.State]
			// never the secret
			return record, event, map[string]any{"app": app.Slug, "client_id": res.ClientID, "changes": res.Changes}
		})
	if err != nil {
		s.log.ErrorContext(ctx, "keeping an app's Keycloak client", "app", applied.App.Slug, "err", err)
		if !done {
			res = ClientResult{ClientID: applied.App.ClientID, Changes: []store.ManifestChange{}}
		}
		// A client made or changed may not be recorded as Matura's: applying again records it. A new secret is told
		// all the same, since no later apply tells it.
		res.State, res.Detail = clientFailed, "maturad could not record the app's client; apply the manifest again"
	}
	return res
}

// reconcileClient makes the app's client what its manifest asks for, or says what that would take. It creates a
// client that is missing and changes only one it created for this very app; of that one, only what the manifest
// decides. record is the client to remember as Matura's own, if it is one.
func (s *Server) reconcileClient(ctx context.Context, app store.App, dryRun bool) (res ClientResult,
	record *store.AppClient) {
	res = ClientResult{ClientID: app.ClientID, Changes: []store.ManifestChange{}}
	if s.kc == nil {
		res.State, res.Detail = clientNotConfigured, "this installation has not configured Keycloak's admin API "+
			"(MATURA_KEYCLOAK_CLIENT_SECRET): create the app's client in Keycloak yourself"
		return res, nil
	}
	if s.reservedClient(app.ClientID) {
		res.State, res.Detail = clientRefused, fmt.Sprintf("%q is a client of Keycloak's or of Matura's own: "+
			"give the app another client_id", app.ClientID)
		return res, nil
	}
	want, why := clientOf(app)
	if why != "" {
		res.State, res.Detail = clientRefused, why+": the client was not created or changed"
		return res, nil
	}
	fail := func(err error) (ClientResult, *store.AppClient) {
		s.log.WarnContext(ctx, "keeping an app's Keycloak client", "app", app.Slug, "client", app.ClientID, "err", err)
		res.State, res.Changes, res.Secret = clientFailed, []store.ManifestChange{}, ""
		switch {
		case errors.Is(err, keycloak.ErrUnavailable):
			res.Detail = "Keycloak did not answer; apply the manifest again"
		case errors.Is(err, keycloak.ErrForbidden):
			res.Detail = "Keycloak refused: maturad's client needs the realm-management roles view-clients and " +
				"manage-clients, and the realm must allow it the matura-token-mapper (docs/guide/kubernetes.md)"
		default:
			res.Detail = "Keycloak refused the request; maturad's log says why. Apply the manifest again once fixed"
		}
		return res, nil
	}
	cur, err := s.kc.FindClient(ctx, app.ClientID)
	switch {
	case errors.Is(err, keycloak.ErrNotFound):
		res.State, res.Changes = clientCreated, clientChanges(want.Differences(nil))
		if dryRun {
			return res, nil
		}
		uuid, secret, err := s.kc.CreateAppClient(ctx, app.ID.String(), want)
		if err != nil {
			if uuid == "" {
				return fail(err)
			}
			// the client exists and is Matura's; only its secret could not be read
			s.log.WarnContext(ctx, "reading a new client's secret", "app", app.Slug, "err", err)
			res.Detail = "the client was created, and its secret could not be read: take it from the Keycloak admin console"
		}
		res.Secret = secret
		return res, &store.AppClient{ClientID: app.ClientID, UUID: uuid}
	case err != nil:
		return fail(err)
	case cur.Attributes[keycloak.AppOwnerAttribute] != app.ID.String() || app.ID == uuid.Nil:
		res.State, res.Detail = clientUnmanaged, fmt.Sprintf("the realm already has a client %q that Matura did not "+
			"create for this app, so it is left as it is: it needs the matura-token-mapper, the app as audience and the "+
			"manifest's redirect URIs", app.ClientID)
		return res, nil
	}
	record = &store.AppClient{ClientID: app.ClientID, UUID: cur.UUID}
	diff := want.Differences(&cur)
	if len(diff) == 0 {
		res.State = clientUnchanged
		return res, record
	}
	res.State, res.Changes = clientUpdated, clientChanges(diff)
	if dryRun {
		return res, nil
	}
	if res.Secret, err = s.kc.UpdateAppClient(ctx, cur, want); err != nil {
		return fail(err)
	}
	return res, record
}

func clientChanges(diff []keycloak.Setting) []store.ManifestChange {
	out := make([]store.ManifestChange, 0, len(diff))
	for _, d := range diff {
		action := "changed"
		if d.Before == nil {
			action = "added"
		}
		out = append(out, store.ManifestChange{Path: d.Name, Action: action, Before: d.Before, After: d.After})
	}
	return out
}
