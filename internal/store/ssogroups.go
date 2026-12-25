// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Groups an organisation's identity provider sends when a person signs in through it (docs/guide/sso.md, §7a). The
// connection's config names the claim or attribute that carries them (groups_claim). They are a way to roles only:
// group mappings read them beside the groups SCIM provisions (directoryGroups), apps do not see them.
//
// They count in the organisation that owns the connection; while single sign-on is required there, so that nobody
// keeps a role by signing in another way; and only while no directory says by SCIM who is in what.

const (
	// GroupsClaim is the key of the claim's or attribute's name in SSOConnection.Config.
	GroupsClaim = "groups_claim"

	maxSignInGroups  = 200 // of a person
	maxGroupNameSent = 255
	maxGroupsNamed   = 20 // of the groups added, and of those removed, in an audit event
)

var (
	// ErrSSONotRequired refuses a groups claim on a connection that does not require single sign-on.
	ErrSSONotRequired = errors.New("roles from sign-in groups need single sign-on to be required: turn that on " +
		"first (PATCH …/sso with sso_only)")
	// ErrGroupsClaimSet refuses to stop requiring single sign-on while a groups claim is set.
	ErrGroupsClaimSet = errors.New("this connection takes groups from sign-in, which needs single sign-on to be " +
		"required: remove the groups claim first")
)

// liveSCIMToken is the condition that tenant $1 has a SCIM token in use.
const liveSCIMToken = `EXISTS (SELECT 1 FROM scim_token WHERE tenant_id = $1
	AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))`

// cleanSignInGroups is what is kept of the groups sent: trimmed names of 1 to 255 characters without control
// characters, once each ignoring case, sorted, the first 200. cut says that there were more.
func cleanSignInGroups(sent []string) (kept []string, cut bool) {
	kept = []string{}
	for _, g := range sent {
		g = strings.TrimSpace(g)
		if g == "" || !utf8.ValidString(g) || utf8.RuneCountInString(g) > maxGroupNameSent ||
			strings.ContainsFunc(g, unicode.IsControl) {
			continue
		}
		kept = append(kept, g)
	}
	slices.SortFunc(kept, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	kept = slices.CompactFunc(kept, sameGroup)
	if len(kept) > maxSignInGroups {
		return kept[:maxSignInGroups], true
	}
	return kept, false
}

func sameGroup(a, b string) bool { return strings.ToLower(a) == strings.ToLower(b) }

// SetSignInGroups replaces the person's groups in the organisation whose identity provider has this alias by those it
// sent at the sign-in just made, and gives and takes the roles they are mapped to. It does nothing for a connection
// without a groups claim and for who is not an active member (SSOLogin decided the sign-in). An error must fail the
// sign-in: a removal would otherwise be missed. It finds the connection across tenants (operator scope); only the
// internal API calls it.
func (s *Store) SetSignInGroups(ctx context.Context, alias string, userID uuid.UUID, groups []string) error {
	sent, cut := cleanSignInGroups(groups)
	var tenantID uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT c.tenant_id FROM tenant_sso c
			JOIN tenant t ON t.id = c.tenant_id AND t.status = 'active'
			WHERE c.alias = $1 AND coalesce(c.config->>'`+GroupsClaim+`', '') <> ''`, alias).Scan(&tenantID))
	})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx = WithActor(ctx, Actor{Kind: "user", ID: userID})
	return s.tx(ctx, Scope{TenantID: tenantID, UserID: userID}, func(tx pgx.Tx) error {
		// what to store now, and whether that is a change
		read := func() (want []string, change bool, err error) {
			var claim, member, count bool
			err = tx.QueryRow(ctx, `SELECT coalesce(c.config->>'`+GroupsClaim+`', '') <> '',
					EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id = $1 AND m.user_id = $2 AND m.status = 'active'),
					c.sso_only AND NOT `+liveSCIMToken+`
				FROM tenant_sso c WHERE c.tenant_id = $1`, tenantID, userID).Scan(&claim, &member, &count)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && (!claim || !member) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, err
			}
			want = sent
			if !count {
				want = nil
			}
			have, err := signInGroupsOf(ctx, tx, tenantID, userID)
			return want, !slices.EqualFunc(have, want, sameGroup), err
		}
		if _, change, err := read(); err != nil || !change { // the usual sign-in: nothing to lock or write
			return err
		}
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before any row
			return err
		}
		want, change, err := read() // the connection, the membership or another sign-in may have changed it
		if err != nil || !change {
			return err
		}
		return replaceSignInGroups(ctx, tx, tenantID, userID, want, cut && len(want) > 0)
	})
}

// signInGroupsOf reads the person's groups in the order of cleanSignInGroups.
func signInGroupsOf(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT group_name FROM sso_group_member WHERE tenant_id = $1 AND user_id = $2`,
		tenantID, userID)
	if err != nil {
		return nil, err
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	have, _ = cleanSignInGroups(have)
	return have, nil
}

// replaceSignInGroups makes want the person's groups from sign-in, reconciles their roles and records the change. The
// caller holds the tenant's lock.
func replaceSignInGroups(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID, want []string, cut bool) error {
	have, err := signInGroupsOf(ctx, tx, tenantID, userID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sso_group_member WHERE tenant_id = $1 AND user_id = $2`, tenantID,
		userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO sso_group_member (tenant_id, user_id, group_name)
		SELECT $1, $2, unnest($3::text[])`, tenantID, userID, want); err != nil {
		return err
	}
	if err := reconcileGroupGrants(ctx, tx, tenantID, []uuid.UUID{userID}); err != nil {
		return err
	}
	added, removed := missingFrom(have, want), missingFrom(want, have)
	named := func(l []string) []string { return l[:min(len(l), maxGroupsNamed)] }
	return audit(ctx, tx, tenantID, "sso.groups_changed", memberSubject(tenantID, userID), map[string]any{
		"user_id": userID, "added": named(added), "removed": named(removed), "added_count": len(added),
		"removed_count": len(removed), "truncated": cut})
}

// missingFrom is the groups of list that known does not have.
func missingFrom(known, list []string) []string {
	has := map[string]bool{}
	for _, g := range known {
		has[strings.ToLower(g)] = true
	}
	out := []string{}
	for _, g := range list {
		if !has[strings.ToLower(g)] {
			out = append(out, g)
		}
	}
	return out
}

// endOtherSignInGroups removes the person's groups from sign-in in every active organisation but the one given, once
// they sign in another way than through its identity provider. While single sign-on is required that happens only when
// their address, or a domain, has left the organisation, whose provider then no longer says who they are. It reads
// across tenants (operator scope); the usual sign-in costs that one query.
func (s *Store) endOtherSignInGroups(ctx context.Context, userID, except uuid.UUID) error {
	var tenants []uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT g.tenant_id FROM sso_group_member g
			JOIN tenant t ON t.id = g.tenant_id AND t.status = 'active'
			WHERE g.user_id = $1 AND g.tenant_id <> $2 ORDER BY g.tenant_id`, userID, except)
		if err != nil {
			return err
		}
		tenants, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	if err != nil {
		return err
	}
	ctx = WithActor(ctx, Actor{Kind: "user", ID: userID})
	for _, tid := range tenants {
		if err := s.tx(ctx, Scope{TenantID: tid, UserID: userID}, func(tx pgx.Tx) error {
			if err := lockForCollections(ctx, tx, tid); err != nil {
				return err
			}
			return replaceSignInGroups(ctx, tx, tid, userID, nil, false)
		}); err != nil {
			return fmt.Errorf("ending the groups from sign-in: %w", err)
		}
	}
	return nil
}

// dropSignInGroups removes everyone's groups from sign-in in the tenant, and the roles they gave: its connection goes,
// or takes no groups any more. The caller holds the tenant's lock.
func dropSignInGroups(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	rows, err := tx.Query(ctx, `WITH gone AS (DELETE FROM sso_group_member WHERE tenant_id = $1 RETURNING user_id)
		SELECT DISTINCT user_id FROM gone ORDER BY user_id`, tenantID)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(users) == 0 {
		return err
	}
	return reconcileGroupGrants(ctx, tx, tenantID, users)
}

// SignInGroups is what an organisation's identity provider sent at people's last sign-ins.
type SignInGroups struct {
	People int           `json:"people"` // who have a group
	Groups []SignInGroup `json:"groups"` // the 50 with most people
	More   bool          `json:"more"`   // there are others
}

// SignInGroup is one group and how many people have it.
type SignInGroup struct {
	Name   string `json:"name"`
	People int    `json:"people"`
}

// SignInGroups summarises the tenant's groups from sign-in, for whoever maps them to roles.
func (s *Store) SignInGroups(ctx context.Context, sc Scope, tenantID uuid.UUID) (SignInGroups, error) {
	const shown = 50
	out := SignInGroups{Groups: []SignInGroup{}}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT user_id) FROM sso_group_member WHERE tenant_id = $1`,
			tenantID).Scan(&out.People); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT min(group_name), count(*) FROM sso_group_member WHERE tenant_id = $1
			GROUP BY lower(group_name) ORDER BY 2 DESC, lower(group_name) LIMIT $2`, tenantID, shown+1)
		if err != nil {
			return err
		}
		out.Groups, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SignInGroup, error) {
			var g SignInGroup
			return g, r.Scan(&g.Name, &g.People)
		})
		return err
	})
	if len(out.Groups) > shown {
		out.Groups, out.More = out.Groups[:shown], true
	}
	return out, err
}
