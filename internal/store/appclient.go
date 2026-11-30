// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AppClient is a Keycloak client maturad created for an app.
type AppClient struct {
	ClientID string // Keycloak clientId
	UUID     string // Keycloak's internal id
}

// WithAppClient runs keep while no one else, on any replica, is keeping this app's client, so that the client ends up
// as the manifest stored last says. keep gets the app as stored now; the client it returns, if any, is remembered as
// Matura's own, and event, if not empty, is recorded in the installation's audit log with data. sc must be operator
// scope.
func (s *Store) WithAppClient(ctx context.Context, sc Scope, slug string,
	keep func(app App) (client *AppClient, event string, data any)) error {
	// what was done in Keycloak is recorded even when the caller has gone away meanwhile
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	ctx = LongWork(ctx)
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		// whoever holds the app's lock keeps it while Keycloak answers, longer than the lock timeout allows: the wait
		// ends with ctx instead
		if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', '0', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7351002, hashtext($1))`, slug); err != nil {
			return err
		}
		if err := s.setLimits(ctx, tx); err != nil {
			return err
		}
		app, err := getAppBySlug(ctx, tx, slug)
		if err != nil {
			return err
		}
		client, event, data := keep(app)
		if client != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO app_client (app_id, client_id, client_uuid) VALUES ($1, $2, $3)
				ON CONFLICT (app_id) DO UPDATE SET client_id = EXCLUDED.client_id, client_uuid = EXCLUDED.client_uuid,
					updated_at = now()
				WHERE app_client.client_id <> EXCLUDED.client_id OR app_client.client_uuid <> EXCLUDED.client_uuid`,
				app.ID, client.ClientID, client.UUID); err != nil {
				return err
			}
		}
		if event == "" {
			return nil
		}
		return audit(ctx, tx, uuid.Nil, event, "apps/"+app.Slug, data)
	})
}

// ownsClient says whether maturad created the app's client under this client id.
func ownsClient(ctx context.Context, tx pgx.Tx, appID uuid.UUID, clientID string) (bool, error) {
	var out bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_client WHERE app_id = $1 AND client_id = $2)`,
		appID, clientID).Scan(&out)
	return out, err
}
