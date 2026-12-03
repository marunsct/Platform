// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The launcher (access features §3): the apps of an organisation a person may open, with the address that opens each
// in that organisation.

// LauncherItem is one app of the launcher.
type LauncherItem struct {
	App         string `json:"app"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
	// URL is what the tile opens; only when launchable. The store gives the app's launch address for this organisation;
	// the API replaces it with maturad's launch address and a ticket when the caller's token names its sign-in session
	// (internal/api/launch.go), and the app's own address is then in AppURL.
	URL    string `json:"url,omitempty"`
	AppURL string `json:"app_url,omitempty"`
	// ClientID is the app's client, for the ticket; never sent.
	ClientID   string   `json:"-"`
	Roles      []string `json:"roles"` // the person's roles in the app here, in any workspace
	Launchable bool     `json:"launchable"`
	// State is ready, or setting-up while the app's storage for the organisation is not ready yet (launchable only).
	State string `json:"state,omitempty"`
	// Reason says why an app is not launchable: no-launch-url.
	Reason string `json:"reason,omitempty"`
}

// Launcher lists the apps enabled in the tenant, active, in which the user holds a role: an active grant in the
// tenant or any of its workspaces, or the app's owner role, which owners hold implicitly (and admins until the
// organisation's change to access only through roles: implicitRole). An app without a
// launch address is listed as not launchable; the API shows those to owners and admins only.
func (s *Store) Launcher(ctx context.Context, sc Scope, tenantID, userID uuid.UUID, tenantRole string) ([]LauncherItem, error) {
	out := []LauncherItem{}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var slug string
		var workspace *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT t.slug, (SELECT w.id FROM workspace w WHERE w.tenant_id = t.id
				AND w.is_default AND w.status = 'active')
			FROM tenant t WHERE t.id = $1`, tenantID).Scan(&slug, &workspace); err != nil {
			return mapErr(err)
		}
		wid := ""
		if workspace != nil {
			wid = workspace.String()
		}
		implicit, err := implicitRole(ctx, tx, tenantID, tenantRole)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT a.slug, a.name, a.client_id, a.manifest,
				coalesce((SELECT array_agg(DISTINCT g.role ORDER BY g.role) FROM role_grant g
					WHERE g.tenant_id = ta.tenant_id AND g.app_id = a.id AND g.subject_type = 'user'
					  AND g.subject_id = $2 AND g.status = 'active'), '{}'),
				(SELECT b.state FROM binding b WHERE b.tenant_id = ta.tenant_id AND b.app_id = a.id
					AND b.service = 'main')
			FROM tenant_app ta JOIN app a ON a.id = ta.app_id AND a.status = 'active'
			WHERE ta.tenant_id = $1 AND ta.status = 'enabled'
			ORDER BY lower(a.name), a.slug`, tenantID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it LauncherItem
			var raw []byte
			var state *string
			if err := rows.Scan(&it.App, &it.Name, &it.ClientID, &raw, &it.Roles, &state); err != nil {
				return err
			}
			var m Manifest
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			if m.OwnerRole != "" && implicit && !slices.Contains(it.Roles, m.OwnerRole) {
				it.Roles = append(it.Roles, m.OwnerRole)
				slices.Sort(it.Roles)
			}
			if len(it.Roles) == 0 {
				continue // no role, no tile
			}
			if l := m.Launch; l != nil {
				it.Description, it.Icon = l.Description, l.Icon
			}
			if it.URL = m.Launch.Expand(slug, tenantID.String(), wid); it.URL == "" {
				it.Reason = "no-launch-url"
			} else {
				it.Launchable, it.State = true, "ready"
				if state != nil && *state != "ready" {
					it.State = "setting-up"
				}
			}
			out = append(out, it)
		}
		return rows.Err()
	})
	return out, err
}
