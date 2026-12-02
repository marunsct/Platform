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

// The Google and GitHub identities linked to a person's account, as maturad last saw them in Keycloak
// (docs/review/2026-11-30-portals-roles-linking.md §3.3; migration 0074). Keycloak holds the links; user_identity is
// what lets maturad notice a link made or removed anywhere (the portal's connect, Keycloak's own account page, a
// disconnect through maturad) and record and announce it once: an audit record in the installation's log and in each
// of the person's organisations', and a mail to the account's address.

// UserIdentity is one linked identity, as a person's own export shows it.
type UserIdentity struct {
	Alias            string    `json:"alias"`
	ExternalUsername string    `json:"external_username"`
	FirstSeenAt      time.Time `json:"first_seen_at"`
}

// LinkedIdentity is a link as Keycloak reports it now: the provider's alias and its name for the account.
type LinkedIdentity struct {
	Alias    string
	Username string
}

// IdentityChange is a link maturad saw made (Linked) or gone since it last looked.
type IdentityChange struct {
	Alias            string
	ExternalUsername string
	Linked           bool
	// Here says the person disconnected it through maturad just now; otherwise it was seen in Keycloak.
	Here bool
}

// IdentitySync is what SyncUserIdentities compares and how it announces a change.
type IdentitySync struct {
	// Current are the person's links to Google and GitHub now; links to any other provider are left out by the
	// caller (an organisation's own provider is never listed here).
	Current []LinkedIdentity
	// Disconnected is the alias the person disconnected through maturad just now, if any.
	Disconnected string
	// Mail writes the message for a change; To is filled in here. nil sends none.
	Mail func(IdentityChange) Email
}

// Audit actions of a link made or gone.
const (
	AuditIdentityLinked   = "account.identity.linked"
	AuditIdentityUnlinked = "account.identity.unlinked"
)

// maxExternalUsername is the longest provider name user_identity keeps (its check constraint).
const maxExternalUsername = 320

// SyncUserIdentities brings user_identity in line with sync.Current and records each difference once: a new link,
// a link gone, or a link to the same provider now naming another account (gone, then made). Each is audited in the
// installation's log and in the log of each organisation the person is an active member of, and announced by mail
// to the account's address when it is confirmed. Two syncs at once record a change once: only the statement that
// changed the row records it. It returns the rows as they now are, by alias, and the changes.
func (s *Store) SyncUserIdentities(ctx context.Context, userID uuid.UUID, sync IdentitySync) ([]UserIdentity,
	[]IdentityChange, error) {
	current := map[string]string{}
	aliases := []string{}
	for _, l := range sync.Current {
		if _, dup := current[l.Alias]; dup {
			continue
		}
		current[l.Alias] = storable(l.Username, maxExternalUsername)
		aliases = append(aliases, l.Alias)
	}
	slices.Sort(aliases)
	var rows []UserIdentity
	var changes []IdentityChange
	err := s.tx(ctx, Scope{UserID: userID}, func(tx pgx.Tx) error {
		changes = nil
		// gone: the rows of providers Keycloak no longer links
		gone, err := tx.Query(ctx, `DELETE FROM user_identity WHERE user_id = $1 AND NOT (alias = ANY($2))
			RETURNING alias, external_username`, userID, aliases)
		if err != nil {
			return err
		}
		removed, err := pgx.CollectRows(gone, func(r pgx.CollectableRow) (IdentityChange, error) {
			var c IdentityChange
			return c, r.Scan(&c.Alias, &c.ExternalUsername)
		})
		if err != nil {
			return err
		}
		changes = append(changes, removed...)
		for _, alias := range aliases {
			name := current[alias]
			// another account at the same provider: the old link is gone and a new one made
			var old string
			err := tx.QueryRow(ctx, `WITH old AS (SELECT external_username FROM user_identity
					WHERE user_id = $1 AND alias = $2 FOR UPDATE)
				UPDATE user_identity u SET external_username = $3, first_seen_at = now() FROM old
				WHERE u.user_id = $1 AND u.alias = $2 AND old.external_username <> $3
				RETURNING old.external_username`, userID, alias, name).Scan(&old)
			switch {
			case err == nil:
				changes = append(changes, IdentityChange{Alias: alias, ExternalUsername: old},
					IdentityChange{Alias: alias, ExternalUsername: name, Linked: true})
				continue
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO user_identity (user_id, alias, external_username) VALUES ($1, $2, $3)
				ON CONFLICT (user_id, alias) DO NOTHING`, userID, alias, name)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				changes = append(changes, IdentityChange{Alias: alias, ExternalUsername: name, Linked: true})
			}
		}
		for i := range changes {
			changes[i].Here = !changes[i].Linked && changes[i].Alias == sync.Disconnected
		}
		if len(changes) > 0 {
			if err := recordIdentityChanges(ctx, tx, userID, changes, sync.Mail); err != nil {
				return err
			}
		}
		rows, err = listUserIdentities(ctx, tx, userID)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return rows, changes, nil
}

// identityLockClass is the first key of the advisory lock that serialises one person's disconnects (the two-key
// space of pg_advisory_xact_lock, apart from the one-key locks of leaders).
const identityLockClass = 7351074

// SerializeIdentityChange runs fn while no other call for the same person runs, on any replica: a disconnect checks
// that another way in remains and then removes the link in Keycloak, and two at once (Google and GitHub) must not
// each count the other as that way in. fn's own database work uses other connections.
func (s *Store) SerializeIdentityChange(ctx context.Context, userID uuid.UUID, fn func(context.Context) error) error {
	return s.tx(ctx, Scope{UserID: userID}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, identityLockClass,
			userID.String()); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// UserIdentities is what user_identity holds for the person, by alias.
func (s *Store) UserIdentities(ctx context.Context, userID uuid.UUID) ([]UserIdentity, error) {
	var out []UserIdentity
	err := s.tx(ctx, Scope{UserID: userID}, func(tx pgx.Tx) (err error) {
		out, err = listUserIdentities(ctx, tx, userID)
		return err
	})
	return out, err
}

func listUserIdentities(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]UserIdentity, error) {
	out, err := exportUserIdentities(ctx, tx, userID)
	if out == nil {
		out = []UserIdentity{}
	}
	return out, err
}

// recordIdentityChanges audits the changes in each active organisation of the person, in the order of their ids,
// and then in the installation's log (whose chain is held for the shortest time, as auditOperator's), and queues a
// mail for each to the account's confirmed address.
func recordIdentityChanges(ctx context.Context, tx pgx.Tx, userID uuid.UUID, changes []IdentityChange,
	mail func(IdentityChange) Email) error {
	rows, err := tx.Query(ctx, `SELECT tenant_id FROM membership WHERE user_id = $1 AND status = 'active'
		ORDER BY tenant_id`, userID)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	target := "users/" + userID.String() + "/identities/"
	for _, chain := range append(tenants, uuid.Nil) {
		if chain != uuid.Nil {
			if err := setTenant(ctx, tx, chain); err != nil {
				return err
			}
		}
		for _, c := range changes {
			action, source := AuditIdentityUnlinked, "keycloak"
			if c.Linked {
				action = AuditIdentityLinked
			}
			if c.Here {
				source = "matura"
			}
			if err := audit(ctx, tx, chain, action, target+c.Alias, map[string]any{"user_id": userID,
				"provider": c.Alias, "external_username": c.ExternalUsername, "source": source}); err != nil {
				return err
			}
		}
	}
	if mail == nil {
		return nil
	}
	var to string
	err = tx.QueryRow(ctx, `SELECT coalesce(email, '') FROM app_user WHERE id = $1 AND status = 'active'
		AND kind = 'human' AND email_verified`, userID).Scan(&to)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && strings.TrimSpace(to) == "") {
		return nil
	}
	if err != nil {
		return err
	}
	for _, c := range changes {
		m := mail(c)
		if m.Subject == "" {
			continue
		}
		m.To = to
		if err := enqueueEmail(ctx, tx, uuid.Nil, m); err != nil {
			return err
		}
	}
	return nil
}

// SSOOrganisation is an organisation whose own identity provider a person's account is linked to, or would sign in
// through: the provider of the organisation that verified the domain of their address, when they are its member.
type SSOOrganisation struct {
	TenantID uuid.UUID
	Name     string
	Alias    string // the provider's alias in the realm
	// Linked says the account is linked to the provider (its alias is among the links given).
	Linked bool
	// SignIn says the link lets the person in: linked, the organisation is active and verified the domain of the
	// account's confirmed address (what a sign-in through the provider checks, SSOLogin).
	SignIn bool
}

// IdentitySSO lists the organisations' own providers among the account's links (aliases: the providers it is
// linked to other than Google and GitHub), and the provider of the organisation that verified the domain of the
// account's address when the person is its active member. It reads across organisations (operator scope), for the
// person's own account page only.
func (s *Store) IdentitySSO(ctx context.Context, userID uuid.UUID, aliases []string) ([]SSOOrganisation, error) {
	if aliases == nil {
		aliases = []string{}
	}
	var out []SSOOrganisation
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH me AS (
				SELECT lower(split_part(coalesce(email, ''), '@', 2)) AS domain, email_verified FROM app_user WHERE id = $1)
			SELECT t.id, t.name, c.alias, c.alias = ANY($2),
				c.alias = ANY($2) AND t.status = 'active' AND me.email_verified AND EXISTS (SELECT 1 FROM tenant_domain d
					WHERE d.tenant_id = t.id AND d.verified_at IS NOT NULL AND d.domain = me.domain)
			FROM tenant_sso c JOIN tenant t ON t.id = c.tenant_id CROSS JOIN me
			WHERE c.alias = ANY($2)
				OR (t.status = 'active' AND EXISTS (SELECT 1 FROM tenant_domain d WHERE d.tenant_id = t.id
						AND d.verified_at IS NOT NULL AND d.domain = me.domain AND me.domain <> '')
					AND EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id = t.id AND m.user_id = $1
						AND m.status = 'active'))
			ORDER BY t.name, t.id`, userID, aliases)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SSOOrganisation, error) {
			var o SSOOrganisation
			return o, r.Scan(&o.TenantID, &o.Name, &o.Alias, &o.Linked, &o.SignIn)
		})
		return err
	})
	if out == nil {
		out = []SSOOrganisation{}
	}
	return out, err
}

// eraseUserIdentities forgets a person's linked identities (their erasure, users.go). Keycloak's links go with their
// sign-in account (directorydeletion.go).
func eraseUserIdentities(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	_, err := tx.Exec(ctx, `DELETE FROM user_identity WHERE user_id = $1`, userID)
	return err
}

// exportUserIdentities is a person's linked identities for their own export (userdata.go).
func exportUserIdentities(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]UserIdentity, error) {
	rows, err := tx.Query(ctx, `SELECT alias, external_username, first_seen_at FROM user_identity WHERE user_id = $1
		ORDER BY alias`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserIdentity, error) {
		var i UserIdentity
		return i, r.Scan(&i.Alias, &i.ExternalUsername, &i.FirstSeenAt)
	})
}
