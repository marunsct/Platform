// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Why an organisation cannot be chosen.
const (
	ReasonSuspended       = "suspended"
	ReasonPendingDeletion = "pending_deletion"
	ReasonAppNotEnabled   = "app_not_enabled"
	ReasonInactive        = "inactive" // any other state that is not active
)

// TenantChoice is one organisation a person can choose between: the answer to "which organisations can this person
// open in this app" (technical specification §6). It informs a chooser; TokenContextFor and the API decide.
type TenantChoice struct {
	MyTenant
	LastUsed    bool   `json:"last_used"`             // the organisation an app token was last issued for
	AppEnabled  *bool  `json:"app_enabled,omitempty"` // only when an app was asked about
	Selectable  bool   `json:"selectable"`
	Reason      string `json:"reason,omitempty"` // why not: one of the Reason constants
	RequiresMFA bool   `json:"requires_mfa"`
}

// TenantChoices lists the organisations the user is an active member of, leaving out those being deleted: the one
// used last first when it can be chosen, then the other selectable ones by name, then the rest by name. With an app
// (uuid.Nil: none) it says where that app is enabled, and an organisation without it cannot be chosen. q filters by
// name or slug. It reads across tenants (operator scope), and only ever the given user's own memberships.
func (s *Store) TenantChoices(ctx context.Context, userID, appID uuid.UUID, q string) ([]TenantChoice, error) {
	var out []TenantChoice
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+tenantColsOf("t")+`, m.tenant_role,
				coalesce(t.id = u.last_tenant_id, false),
				EXISTS (SELECT 1 FROM tenant_app a WHERE a.tenant_id = t.id AND a.app_id = $2 AND a.status = 'enabled'),
				coalesce(p.require_mfa, false)
			FROM membership m
			JOIN tenant t ON t.id = m.tenant_id
			JOIN app_user u ON u.id = m.user_id
			LEFT JOIN security_policy p ON p.tenant_id = m.tenant_id
			WHERE m.user_id = $1 AND m.status = 'active' AND t.status NOT IN ('deleting','deleted')
				AND ($3 = '' OR strpos(lower(t.name), lower($3)) > 0 OR strpos(t.slug, lower($3)) > 0)
			ORDER BY t.name, t.slug`, userID, appID, strings.TrimSpace(q))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantChoice, error) {
			var c TenantChoice
			var enabled bool
			err := r.Scan(append(tenantDest(&c.Tenant), &c.TenantRole, &c.LastUsed, &enabled, &c.RequiresMFA)...)
			c.StatusReason = nil // operators only
			switch c.Status {
			case "active":
				if appID != uuid.Nil && !enabled {
					c.Reason = ReasonAppNotEnabled
				}
			case "suspended":
				c.Reason = ReasonSuspended
			case "pending_deletion":
				c.Reason = ReasonPendingDeletion
			default:
				c.Reason = ReasonInactive
			}
			c.Selectable = c.Reason == ""
			if appID != uuid.Nil {
				c.AppEnabled = &enabled
			}
			return c, err
		})
		return err
	})
	rank := func(c TenantChoice) int {
		switch {
		case !c.Selectable:
			return 2
		case c.LastUsed:
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b TenantChoice) int { return rank(a) - rank(b) })
	return out, err
}

// FindApp returns the active app with this client id, else this slug.
func (s *Store) FindApp(ctx context.Context, name string) (App, error) {
	var out App
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE status = 'active'
			AND (client_id = $1 OR slug = $1) ORDER BY client_id = $1 DESC LIMIT 1`, name))
		return err
	})
	return out, err
}

// AppOfAudience returns the active app a token with these audiences is for: the one it was issued to (azp) when that
// is among them, else the first by client id. ErrNotFound when no audience is an active app's client id.
func (s *Store) AppOfAudience(ctx context.Context, audience []string, azp string) (App, error) {
	var out App
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE status = 'active' AND client_id = ANY($1)
			ORDER BY client_id = $2 DESC, client_id LIMIT 1`, audience, azp))
		return err
	})
	return out, mapErr(err)
}

// How many organisations a sign-in has to choose between (SignInChoices.Mode).
const (
	ChoiceFixed   = "fixed"   // nothing to choose: an agent's client, or a client that is not an app (the portal's)
	ChoiceNone    = "none"    // no organisation can be chosen
	ChoiceOne     = "one"     // exactly one can
	ChoiceSeveral = "several" // two or more can
)

// SignInChoices is what Keycloak's chooser needs for one person and client.
type SignInChoices struct {
	Mode  string         `json:"mode"`
	Items []TenantChoice `json:"items"`
	// Preselected is the organisation whose identity provider was just used, else the one used last, else the first;
	// only ever a selectable one.
	Preselected *uuid.UUID `json:"preselected"`
	// Chosen is the organisation a launch from the portal recorded for this sign-in session and client
	// (launchchoice.go), and ChosenAt when, in Unix milliseconds: only when the request named its session, the record
	// is younger than LaunchChoiceTTL, and the organisation can be chosen now.
	Chosen   *uuid.UUID `json:"chosen,omitempty"`
	ChosenAt int64      `json:"chosen_at,omitempty"`
}

// SignInChoices answers which organisations a sign-in to the client may choose between. idpAlias is the tenant
// identity provider the person has just signed in through, if any; sessionID the Keycloak sign-in session the sign-in
// belongs to, if the extension sent it (older ones do not), for the organisation a launch recorded.
func (s *Store) SignInChoices(ctx context.Context, userID uuid.UUID, clientID, idpAlias, sessionID string) (SignInChoices, error) {
	out := SignInChoices{Mode: ChoiceFixed, Items: []TenantChoice{}}
	var appID, idpTenant, launched uuid.UUID
	var launchedAt time.Time
	var active bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if _, err := agentByClient(ctx, tx, clientID); !errors.Is(err, ErrNotFound) {
			return err // an agent's organisation is the agent's (err == nil: appID stays unset)
		}
		app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE client_id = $1`, clientID))
		if errors.Is(err, ErrNotFound) || (err == nil && app.Status != "active") {
			return nil
		}
		if err != nil {
			return err
		}
		appID = app.ID
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user WHERE id = $1 AND status = 'active')`,
			userID).Scan(&active); err != nil {
			return err
		}
		if idpAlias != "" {
			err := tx.QueryRow(ctx, `SELECT tenant_id FROM tenant_sso WHERE alias = $1`, idpAlias).Scan(&idpTenant)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if sessionID != "" {
			launched, launchedAt, err = launchChoice(ctx, tx, userID, sessionID, clientID)
		}
		return err
	})
	if err != nil || appID == uuid.Nil {
		return out, err
	}
	out.Mode = ChoiceNone
	if !active { // unknown here, or deactivated: token-context says what becomes of it
		return out, nil
	}
	items, err := s.TenantChoices(ctx, userID, appID, "")
	if err != nil {
		return out, err
	}
	selectable := 0
	for _, c := range items {
		if !c.Selectable {
			continue
		}
		selectable++
		// items start with the one used last, so the first selectable one is the fallback
		if out.Preselected == nil || c.ID == idpTenant {
			out.Preselected = &c.ID
		}
		if c.ID == launched {
			out.Chosen, out.ChosenAt = &c.ID, launchedAt.UnixMilli()
		}
	}
	switch {
	case selectable == 1:
		out.Mode = ChoiceOne
	case selectable > 1:
		out.Mode = ChoiceSeveral
	}
	if items != nil {
		out.Items = items
	}
	return out, nil
}
