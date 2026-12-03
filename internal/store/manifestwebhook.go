// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/secrets"
)

// The states of the app's webhook endpoint after an apply of a manifest with events.webhook_url, or the state a dry
// run says it would reach.
const (
	WebhookCreated   = "created"
	WebhookUpdated   = "updated"
	WebhookUnchanged = "unchanged"
	// WebhookKept: the manifest no longer names an address, and the endpoint stays until a person deletes it.
	WebhookKept = "kept"
)

// WebhookResult is what an apply did to the app's webhook endpoint, or with a dry run would do (P3).
type WebhookResult struct {
	State string `json:"state"`
	ID    string `json:"id,omitempty"`
	URL   string `json:"url,omitempty"`
	// PreviousURL is the address an updated endpoint had.
	PreviousURL string `json:"previous_url,omitempty"`
	Detail      string `json:"detail,omitempty"`
	// Secret is the signing secret of an endpoint just made, in the response that made it only. Never stored in clear,
	// never in the audit log.
	Secret string `json:"secret,omitempty"`
}

// ReconcileManifestWebhook makes the app's webhook endpoint what its manifest asks for, or says what that would take.
// want is the address the manifest now declares, was the one the manifest had before this apply (the same when the
// apply changed nothing about it).
//
//   - An endpoint with the address already exists: nothing happens, however often the manifest is applied.
//   - The address changed and an endpoint has the old one: that endpoint gets the new address and keeps its secret and
//     position.
//   - Otherwise an endpoint is made, with a new secret.
//   - The address is gone from the manifest: an endpoint at the old address is left as it is and the result says so.
//     A webhook is never deleted by leaving a line out.
//
// It returns nil when the manifest declares no address and did not before. sc must be operator scope.
func (s *Store) ReconcileManifestWebhook(ctx context.Context, sc Scope, km secrets.KeyManager, appSlug, was, want string,
	dryRun bool) (*WebhookResult, error) {
	if want == "" && was == "" {
		return nil, nil
	}
	if want != "" {
		if err := validWebhookURL(want, AllowHTTPWebhooks); err != nil {
			return nil, err
		}
		if !dryRun {
			if _, err := s.Sequence(ctx); err != nil {
				return nil, err
			}
		}
	}
	var res WebhookResult
	var secret string
	var sealed []byte
	id := ids.New()
	if want != "" && !dryRun {
		// made before the transaction: the secret is only used when it turns out an endpoint is made
		var err error
		if secret, err = randomSecret("whsec_"); err != nil {
			return nil, err
		}
		if sealed, err = km.Seal([]byte(secret), webhookAAD(id)); err != nil {
			return nil, err
		}
	}
	err := s.tx(ctx, sc, func(tx pgx.Tx) error {
		app, err := getAppBySlug(ctx, tx, appSlug)
		if errors.Is(err, ErrNotFound) && dryRun && want != "" { // the app is not registered yet: it would get its endpoint
			res = WebhookResult{State: WebhookCreated, URL: want}
			return nil
		}
		if err != nil {
			return err
		}
		if !dryRun { // two applies at once make one endpoint
			if _, err := tx.Exec(ctx, `SELECT 1 FROM app WHERE id = $1 FOR UPDATE`, app.ID); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT id, url FROM webhook_endpoint WHERE app_id = $1 ORDER BY created_at`, app.ID)
		if err != nil {
			return err
		}
		type endpoint struct {
			ID  uuid.UUID
			URL string
		}
		have, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (endpoint, error) {
			var e endpoint
			return e, r.Scan(&e.ID, &e.URL)
		})
		if err != nil {
			return err
		}
		find := func(u string) *endpoint {
			for i := range have {
				if have[i].URL == u && u != "" {
					return &have[i]
				}
			}
			return nil
		}
		switch {
		case want == "":
			old := find(was)
			if old == nil {
				res = WebhookResult{}
				return nil
			}
			res = WebhookResult{State: WebhookKept, ID: old.ID.String(), URL: old.URL,
				Detail: "the manifest no longer names a webhook address; the endpoint stays and keeps receiving events " +
					"until it is deleted (Webhooks of the app)"}
		case find(want) != nil:
			res = WebhookResult{State: WebhookUnchanged, ID: find(want).ID.String(), URL: want}
		case was != want && find(was) != nil:
			old := find(was)
			res = WebhookResult{State: WebhookUpdated, ID: old.ID.String(), URL: want, PreviousURL: old.URL}
			if dryRun {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE webhook_endpoint SET url = $2, updated_at = now() WHERE id = $1`,
				old.ID, want); err != nil {
				return mapErr(err)
			}
			return auditManifestWebhook(ctx, tx, "app.webhook.updated", app.Slug, old.ID, want, old.URL)
		default:
			res = WebhookResult{State: WebhookCreated, URL: want}
			if dryRun {
				return nil
			}
			if _, err := tx.Exec(ctx, `INSERT INTO webhook_endpoint (id, app_id, url, secret, cursor)
				VALUES ($1, $2, $3, $4, (`+feedHead+`))`, id, app.ID, want, sealed); err != nil {
				return mapErr(err)
			}
			res.ID, res.Secret = id.String(), secret
			return auditManifestWebhook(ctx, tx, "app.webhook.created", app.Slug, id, want, "")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res.State == "" {
		return nil, nil
	}
	return &res, nil
}

// auditManifestWebhook records an endpoint made or changed by applying a manifest. The secret is never in it.
func auditManifestWebhook(ctx context.Context, tx pgx.Tx, action, app string, id uuid.UUID, url, previous string) error {
	data := map[string]any{"id": id, "app": app, "url": url, "source": "manifest"}
	if previous != "" {
		data["previous_url"] = previous
	}
	return audit(ctx, tx, uuid.Nil, action, "apps/"+app+"/webhooks/"+id.String(), data)
}
