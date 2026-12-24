// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Sign-up links (access features §4): an organisation's owners and admins make secret links that let whoever holds one
// join as a member, within the link's limits. The role is always member: it is fixed here, and the table has no
// column for it. The code is looked up by its SHA-256 (HashToken) and kept besides only sealed (SealedCode), so that
// owners and admins can copy a working link again; it is never written to the audit log.

// Limits of a sign-up link (access features §4.2).
const (
	SignupLinkMinTTL       = time.Hour
	SignupLinkMaxTTL       = 90 * 24 * time.Hour
	SignupLinkDefaultTTL   = 7 * 24 * time.Hour
	SignupLinkDefaultUses  = 25
	MaxActiveSignupLinks   = 10 // usable links per organisation
	MaxSignupLinkDomains   = 20
	maxSignupLinkLabel     = 100
	SignupVerifyRequired   = "required"
	SignupVerifyNone       = "none"
	signupFeature          = "self_signup" // the plan's switch (Limits.Features)
	signupLinkTargetPrefix = "/signup-links/"
)

var (
	// ErrSignupClosed is a code that never existed, expired, was ended, is used up, belongs to an organisation that is
	// not active, or whose organisation may not have sign-up links: one answer for all, so that holding a dead code
	// tells nothing.
	ErrSignupClosed = errors.New("this sign-up link is no longer open; ask the person who gave it to you")
	// ErrSignupRemoved is a person whose membership an admin ended or deactivated: they do not walk back in by link.
	ErrSignupRemoved = errors.New("an admin removed you from this organisation; ask them for an invitation")
	// ErrSignupDomain is an address outside the link's domains or the organisation's.
	ErrSignupDomain = errors.New("this sign-up link is for other email addresses; sign in with an address it takes")
	// ErrSignupEmailNotVerified is an account that has not confirmed its address.
	ErrSignupEmailNotVerified = errors.New("confirm your email address first, then open the sign-up link again")
	// ErrSelfSignupOff is an organisation whose plan does not include sign-up links.
	ErrSelfSignupOff = errors.New("this organisation's plan does not include sign-up links")
)

// SignupLink is a sign-up link as owners and admins see it. The code is not in it.
type SignupLink struct {
	ID                  uuid.UUID     `json:"id"`
	TenantID            uuid.UUID     `json:"tenant_id"`
	Label               string        `json:"label"`
	AppRoles            []InvitedRole `json:"app_roles"`
	Collections         []uuid.UUID   `json:"collections"` // role collections it gives; one deleted since is skipped
	GrantDefaults       bool          `json:"grant_defaults"`
	AllowedEmailDomains []string      `json:"allowed_email_domains"`
	EmailVerification   string        `json:"email_verification"`
	MaxUses             int           `json:"max_uses"`
	Used                int           `json:"used"`
	ExpiresAt           time.Time     `json:"expires_at"`
	// State is active (usable), expired, used-up or revoked.
	State          string     `json:"state"`
	CreatedBy      *uuid.UUID `json:"created_by"`
	CreatedByEmail *string    `json:"created_by_email"`
	RevokedAt      *time.Time `json:"revoked_at"`
	// Members is how many people who joined with it are still plain members by it: what ending it with
	// remove_members would remove.
	Members    int       `json:"members"`
	Version    int64     `json:"version"`
	CreatedAt  time.Time `json:"created_at"`
	SealedCode []byte    `json:"-"`
}

// Usable says whether the link still lets people join.
func (l SignupLink) Usable() bool { return l.State == "active" }

// a link past its expiry, or used up, reads as such without a background job
const signupLinkCols = `l.id, l.tenant_id, l.label, l.app_roles, l.grant_defaults, l.allowed_email_domains,
	l.email_verification, l.max_uses, l.used, l.expires_at,
	CASE WHEN l.state = 'revoked' THEN 'revoked' WHEN l.expires_at <= now() THEN 'expired'
	     WHEN l.used >= l.max_uses THEN 'used-up' ELSE 'active' END,
	l.created_by, u.email, l.revoked_at,
	(SELECT count(*) FROM membership m WHERE m.tenant_id = l.tenant_id AND m.signup_link_id = l.id
		AND m.source = 'signup' AND m.tenant_role = 'member' AND m.status <> 'removed'),
	l.version, l.created_at, l.sealed_code, l.collections`

const signupLinkFrom = ` FROM signup_link l LEFT JOIN app_user u ON u.id = l.created_by`

func scanSignupLink(row pgx.Row) (SignupLink, error) {
	var l SignupLink
	var roles, collections []byte
	err := row.Scan(&l.ID, &l.TenantID, &l.Label, &roles, &l.GrantDefaults, &l.AllowedEmailDomains,
		&l.EmailVerification, &l.MaxUses, &l.Used, &l.ExpiresAt, &l.State, &l.CreatedBy, &l.CreatedByEmail,
		&l.RevokedAt, &l.Members, &l.Version, &l.CreatedAt, &l.SealedCode, &collections)
	if err != nil {
		return l, mapErr(err)
	}
	if err := json.Unmarshal(roles, &l.AppRoles); err != nil {
		return l, err
	}
	if l.AppRoles == nil {
		l.AppRoles = []InvitedRole{}
	}
	if err := json.Unmarshal(collections, &l.Collections); err != nil {
		return l, err
	}
	if l.Collections == nil {
		l.Collections = []uuid.UUID{}
	}
	if l.AllowedEmailDomains == nil {
		l.AllowedEmailDomains = []string{}
	}
	return l, nil
}

// NewSignupLink is what an owner or admin asks for. The caller makes the id and the code, and seals the code under the
// id (SignupLinkAAD) before the link is stored.
type NewSignupLink struct {
	ID                  uuid.UUID
	Label               string
	TTL                 time.Duration
	MaxUses             int
	AppRoles            []InvitedRole
	Collections         []uuid.UUID // role collections, none holding an app's owner role or a "*" role
	GrantDefaults       bool
	AllowedEmailDomains []string
	EmailVerification   string
	CreatedBy           uuid.UUID
	Code                string // only its hash is stored
	SealedCode          []byte
	// MaxUsesLimit is the installation's cap on MaxUses (MATURA_SIGNUP_LINK_MAX_USES).
	MaxUsesLimit int
}

// SignupLinkAAD is the associated data a link's code is sealed with.
func SignupLinkAAD(id uuid.UUID) string { return "signup_link:" + id.String() }

func signupLinkTarget(tenantID, id uuid.UUID) string {
	return "tenants/" + tenantID.String() + signupLinkTargetPrefix + id.String()
}

// check validates a new link and fills in its defaults.
func (in *NewSignupLink) check() error {
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || len([]rune(in.Label)) > maxSignupLinkLabel {
		return invalid("label must be 1 to %d characters", maxSignupLinkLabel)
	}
	if in.TTL == 0 {
		in.TTL = SignupLinkDefaultTTL
	}
	if in.TTL < SignupLinkMinTTL || in.TTL > SignupLinkMaxTTL {
		return invalid("a sign-up link expires after 1 hour to 90 days")
	}
	limit := in.MaxUsesLimit
	if limit <= 0 {
		limit = 1000
	}
	if in.MaxUses == 0 {
		in.MaxUses = min(SignupLinkDefaultUses, limit)
	}
	if in.MaxUses < 1 || in.MaxUses > limit {
		return invalid("max_uses must be from 1 to %d (MATURA_SIGNUP_LINK_MAX_USES)", limit)
	}
	if in.EmailVerification == "" {
		in.EmailVerification = SignupVerifyRequired
	}
	if in.EmailVerification != SignupVerifyRequired && in.EmailVerification != SignupVerifyNone {
		return invalid("email_verification must be required or none")
	}
	domains := []string{}
	for _, d := range in.AllowedEmailDomains {
		d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), "@")
		if !domainRE.MatchString(d) {
			return invalid("%q is not a domain name", d)
		}
		if !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	if len(domains) > MaxSignupLinkDomains {
		return invalid("a sign-up link takes at most %d domains", MaxSignupLinkDomains)
	}
	in.AllowedEmailDomains = domains
	if in.AppRoles == nil {
		in.AppRoles = []InvitedRole{}
	}
	if in.Collections == nil {
		in.Collections = []uuid.UUID{}
	}
	for i, r := range in.AppRoles {
		if slices.ContainsFunc(in.AppRoles[:i], func(o InvitedRole) bool { return o.App == r.App }) {
			return invalid("app %q is named twice; a sign-up link gives one role per app", r.App)
		}
	}
	if in.ID == uuid.Nil || in.Code == "" || len(in.SealedCode) == 0 {
		return errors.New("store: a sign-up link needs its id, code and sealed code")
	}
	return nil
}

// signupAllowed refuses (ErrSelfSignupOff) an organisation whose plan turns sign-up links off.
func signupAllowed(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) error {
	l, err := effectiveLimits(ctx, tx, tenantID)
	if err != nil {
		return err
	}
	if on, listed := l.Features[signupFeature]; listed && !on {
		return ErrSelfSignupOff
	}
	return nil
}

// SignupAllowed says whether the organisation's plan lets it have sign-up links.
func (s *Store) SignupAllowed(ctx context.Context, sc Scope, tenantID uuid.UUID) (bool, error) {
	var allowed bool
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		err := signupAllowed(ctx, tx, tenantID)
		allowed = err == nil
		if errors.Is(err, ErrSelfSignupOff) {
			err = nil
		}
		return err
	})
	return allowed, err
}

// checkSignupRoles refuses app roles a sign-up link may not give: what checkInvitedRoles refuses, an app's owner role,
// and a role that holds every permission ("*").
func checkSignupRoles(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, roles []InvitedRole) error {
	if err := checkInvitedRoles(ctx, tx, tenantID, roles); err != nil {
		return err
	}
	for _, r := range roles {
		var owner string
		var perms []string
		if err := tx.QueryRow(ctx, `SELECT coalesce(a.manifest->>'owner_role', ''), r.permissions FROM app a
			JOIN app_role r ON r.app_id = a.id AND r.name = $2 WHERE a.slug = $1`, r.App, r.Role).
			Scan(&owner, &perms); err != nil {
			return mapErr(err)
		}
		if r.Role == owner || slices.Contains(perms, "*") {
			return invalid("a sign-up link cannot give %s's role %q: it is the app's owner role or holds every "+
				"permission; give it to people one by one", r.App, r.Role)
		}
	}
	return nil
}

// checkSignupJoinRules refuses a sign-up link while what everyone who joins by it would get, besides what it names,
// holds full access: a collection given to everyone who joins, or with grant_defaults an app's default role.
func checkSignupJoinRules(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, in NewSignupLink) error {
	var name string
	err := tx.QueryRow(ctx, `SELECT c.name FROM role_collection c WHERE c.tenant_id = $1 AND c.on_join
		AND `+collectionFullAccess+` ORDER BY lower(c.name) LIMIT 1`, tenantID).Scan(&name)
	if err == nil {
		return invalid("the role collection %q is given to everyone who joins and holds an app's owner role or a role "+
			"that holds every permission, which a sign-up link cannot give; stop giving it to everyone who joins, or "+
			"take the role out of it, then make the link", name)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !in.GrantDefaults {
		return nil
	}
	named := []string{}
	for _, r := range in.AppRoles {
		named = append(named, r.App)
	}
	var app, role string
	err = tx.QueryRow(ctx, `SELECT a.slug, r.name FROM tenant_app ta
		JOIN app a ON a.id = ta.app_id AND a.status = 'active'
		JOIN app_role r ON r.app_id = a.id AND r.is_default
		WHERE ta.tenant_id = $1 AND ta.status = 'enabled' AND NOT a.slug = ANY($2) AND `+roleFullAccess+`
		ORDER BY a.slug LIMIT 1`, tenantID, named).Scan(&app, &role)
	if err == nil {
		return invalid("a sign-up link cannot give %s's default role %q: it is the app's owner role or holds every "+
			"permission; make the link without grant_defaults, or name another role of %s", app, role, app)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return nil
}

// CreateSignupLink makes a sign-up link (owners and admins; the API checks who). At most MaxActiveSignupLinks usable
// links per organisation.
func (s *Store) CreateSignupLink(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewSignupLink) (SignupLink, error) {
	if err := in.check(); err != nil {
		return SignupLink{}, err
	}
	var out SignupLink
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := signupAllowed(ctx, tx, tenantID); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM signup_link WHERE tenant_id = $1 AND state = 'active'
			AND expires_at > now() AND used < max_uses`, tenantID).Scan(&active); err != nil {
			return err
		}
		if active >= MaxActiveSignupLinks {
			return invalid("this organisation has %d sign-up links that work; end one first", active)
		}
		if err := checkSignupRoles(ctx, tx, tenantID, in.AppRoles); err != nil {
			return err
		}
		if err := checkJoinCollections(ctx, tx, tenantID, in.Collections, true); err != nil {
			return err
		}
		if err := checkSignupJoinRules(ctx, tx, tenantID, in); err != nil {
			return err
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		roles, _ := json.Marshal(in.AppRoles)
		collections, _ := json.Marshal(in.Collections)
		var by any
		if in.CreatedBy != uuid.Nil {
			by = in.CreatedBy
		}
		if _, err := tx.Exec(ctx, `INSERT INTO signup_link (id, tenant_id, label, token_hash, sealed_code, app_roles,
				grant_defaults, allowed_email_domains, email_verification, max_uses, expires_at, created_by, version,
				collections)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now() + $11 * interval '1 second', $12, $13, $14)`,
			in.ID, tenantID, in.Label, HashToken(in.Code), in.SealedCode, roles, in.GrantDefaults,
			in.AllowedEmailDomains, in.EmailVerification, in.MaxUses, int64(in.TTL.Seconds()), by, v,
			collections); err != nil {
			return mapErr(err)
		}
		if out, err = getSignupLink(ctx, tx, tenantID, in.ID, false); err != nil {
			return err
		}
		return auditSignupLink(ctx, tx, "signup_link.created", out)
	})
	return out, err
}

func auditSignupLink(ctx context.Context, tx pgx.Tx, action string, l SignupLink) error {
	return audit(ctx, tx, l.TenantID, action, signupLinkTarget(l.TenantID, l.ID), map[string]any{
		"id": l.ID, "label": l.Label, "app_roles": l.AppRoles, "collections": l.Collections,
		"grant_defaults":        l.GrantDefaults,
		"allowed_email_domains": l.AllowedEmailDomains, "email_verification": l.EmailVerification,
		"max_uses": l.MaxUses, "used": l.Used, "expires_at": l.ExpiresAt, "state": l.State})
}

func getSignupLink(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, lock bool) (SignupLink, error) {
	q := `SELECT ` + signupLinkCols + signupLinkFrom + ` WHERE l.tenant_id = $1 AND l.id = $2`
	if lock {
		q += ` FOR UPDATE OF l`
	}
	return scanSignupLink(tx.QueryRow(ctx, q, tenantID, id))
}

// ListSignupLinks lists the organisation's sign-up links, the newest first, with their sealed codes (the API opens
// those of usable links only), a page at a time; next is "" on the last page.
func (s *Store) ListSignupLinks(ctx context.Context, sc Scope, tenantID uuid.UUID, p Page) (out []SignupLink, next string, err error) {
	after, err := p.after("signup-links", "tu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+signupLinkCols+signupLinkFrom+` WHERE l.tenant_id = $1
				AND ($2 OR (l.created_at, l.id) < ($3, $4::uuid))
			ORDER BY l.created_at DESC, l.id DESC LIMIT $5`, tenantID, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SignupLink, error) { return scanSignupLink(r) })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "signup-links", func(l SignupLink) []string { return []string{timeKey(l.CreatedAt), l.ID.String()} })
	return out, next, nil
}

// RevokeSignupLink ends a link: it stops working at once, for everyone. With removeMembers, the people who joined with
// it and are still plain members by it are removed too, each as RemoveMember would (grants revoked, events sent); a
// person whose role was raised since stays. Ending a link that has already ended changes nothing but may still remove
// its members. It returns how many people were removed.
func (s *Store) RevokeSignupLink(ctx context.Context, sc Scope, tenantID, id uuid.UUID, removeMembers bool) (int, error) {
	removed := 0
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		removed = 0
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		l, err := getSignupLink(ctx, tx, tenantID, id, true)
		if err != nil {
			return err
		}
		if l.State != "revoked" {
			v, err := nextVersion(ctx, tx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE signup_link SET state = 'revoked', revoked_at = now(), version = $3
				WHERE tenant_id = $1 AND id = $2`, tenantID, id, v); err != nil {
				return err
			}
			l.State = "revoked"
			if err := auditSignupLink(ctx, tx, "signup_link.revoked", l); err != nil {
				return err
			}
		}
		if !removeMembers {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT user_id FROM membership WHERE tenant_id = $1 AND signup_link_id = $2
			AND source = 'signup' AND tenant_role = 'member' AND status <> 'removed' ORDER BY user_id`, tenantID, id)
		if err != nil {
			return err
		}
		users, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, uid := range users {
			if err := removeMember(ctx, tx, sc, tenantID, uid); err != nil {
				return err
			}
			removed++
		}
		if removed > 0 {
			return audit(ctx, tx, tenantID, "signup_link.members_removed", signupLinkTarget(tenantID, id),
				map[string]any{"id": id, "label": l.Label, "removed": removed, "user_ids": users})
		}
		return nil
	})
	return removed, err
}

// signupLinkByCode finds the organisation of a code, before any scope of it is known (operator scope, as for
// invitations). ErrSignupClosed when no link has the code.
func (s *Store) signupLinkByCode(ctx context.Context, code string) (uuid.UUID, error) {
	var tenantID uuid.UUID
	if code == "" {
		return tenantID, ErrSignupClosed
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tenant_id FROM signup_link WHERE token_hash = $1`, HashToken(code)).
			Scan(&tenantID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return tenantID, ErrSignupClosed
	}
	return tenantID, err
}

// usableLinkByCode reads the link of a code in tx (in its tenant's scope), locked when asked, and refuses
// (ErrSignupClosed) unless it is usable and its organisation is active and allowed sign-up links.
func usableLinkByCode(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, code string, lock bool) (SignupLink, string, error) {
	q := `SELECT ` + signupLinkCols + signupLinkFrom + ` WHERE l.tenant_id = $1 AND l.token_hash = $2`
	if lock {
		q += ` FOR UPDATE OF l`
	}
	l, err := scanSignupLink(tx.QueryRow(ctx, q, tenantID, HashToken(code)))
	if errors.Is(err, ErrNotFound) {
		return l, "", ErrSignupClosed
	}
	if err != nil {
		return l, "", err
	}
	var status, name string
	if err := tx.QueryRow(ctx, `SELECT status, name FROM tenant WHERE id = $1`, tenantID).Scan(&status, &name); err != nil {
		return l, "", mapErr(err)
	}
	if !l.Usable() || status != "active" {
		return l, "", ErrSignupClosed
	}
	if err := signupAllowed(ctx, tx, tenantID); errors.Is(err, ErrSelfSignupOff) {
		return l, "", ErrSignupClosed
	} else if err != nil {
		return l, "", err
	}
	return l, name, nil
}

// SignupPreview is what the join page shows to whoever holds a usable code, before they sign in.
type SignupPreview struct {
	TenantName          string   `json:"tenant_name"`
	EmailVerification   string   `json:"email_verification"`
	AllowedEmailDomains []string `json:"allowed_email_domains"`
}

// PreviewSignup looks a usable link up by its code; ErrSignupClosed for every other code.
func (s *Store) PreviewSignup(ctx context.Context, code string) (SignupPreview, error) {
	var out SignupPreview
	tenantID, err := s.signupLinkByCode(ctx, code)
	if err != nil {
		return out, err
	}
	err = s.tx(ctx, Scope{TenantID: tenantID}, func(tx pgx.Tx) error {
		l, name, err := usableLinkByCode(ctx, tx, tenantID, code, false)
		if err != nil {
			return err
		}
		out = SignupPreview{TenantName: name, EmailVerification: l.EmailVerification,
			AllowedEmailDomains: l.AllowedEmailDomains}
		return nil
	})
	return out, err
}

// SignupCodeUsable says whether a code belongs to a link that lets people join now (for the first social sign-in's
// rules, which let a usable code make an account where registration is closed).
func (s *Store) SignupCodeUsable(ctx context.Context, code string) (bool, error) {
	_, err := s.PreviewSignup(ctx, code)
	if errors.Is(err, ErrSignupClosed) {
		return false, nil
	}
	return err == nil, err
}

// Joiner is the signed-in person who uses a sign-up link.
type Joiner struct {
	ID            uuid.UUID
	Email         string
	EmailVerified bool
}

// JoinedTenant names the organisation a person joined.
type JoinedTenant struct {
	ID   uuid.UUID `json:"id"`
	Slug string    `json:"slug"`
	Name string    `json:"name"`
}

// SignupJoin is the outcome of a join.
type SignupJoin struct {
	Membership Membership   `json:"membership"`
	Tenant     JoinedTenant `json:"tenant"`
	// Joined is false when the person was already an active member: nothing was counted.
	Joined bool `json:"joined"`
}

// JoinBySignupLink makes the person a member of the link's organisation, in one transaction in its scope: the link is
// locked and must be usable; an active member is told so and nothing is counted; someone an admin removed or
// deactivated is refused (ErrSignupRemoved), as is an unconfirmed address (unless the link takes them and
// allowUnverified) and one outside the link's or the organisation's domains (ErrSignupDomain). Each refusal is audited
// as signup.refused. Otherwise the person joins as member, counted against the plan's seats (a full organisation
// refuses with *LimitError and nothing is counted), gets the link's app roles (an app role that can no longer be
// granted is skipped, as for invitations) and, with grant_defaults, each other enabled app's default role; the link
// counts one use and the organisation is the one the person's next sign-in opens.
func (s *Store) JoinBySignupLink(ctx context.Context, who Joiner, code string, allowUnverified bool) (SignupJoin, error) {
	var out SignupJoin
	tenantID, err := s.signupLinkByCode(ctx, code)
	if err != nil {
		return out, err
	}
	var refused error
	err = s.tx(ctx, Scope{TenantID: tenantID, UserID: who.ID}, func(tx pgx.Tx) error {
		refused = nil
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		l, _, err := usableLinkByCode(ctx, tx, tenantID, code, true)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id, slug, name FROM tenant WHERE id = $1`, tenantID).
			Scan(&out.Tenant.ID, &out.Tenant.Slug, &out.Tenant.Name); err != nil {
			return mapErr(err)
		}
		refuse := func(reason string, e error) error {
			refused = e
			return audit(ctx, tx, tenantID, "signup.refused", signupLinkTarget(tenantID, l.ID),
				map[string]any{"link_id": l.ID, "label": l.Label, "user_id": who.ID, "reason": reason})
		}
		cur, err := getMember(ctx, tx, tenantID, who.ID, true)
		switch {
		case err == nil && cur.Status == "active":
			out.Membership = cur
			return nil
		case err == nil && cur.Kind != "human":
			return errAgentMember
		case err == nil: // removed or deactivated
			return refuse("removed", ErrSignupRemoved)
		case !errors.Is(err, ErrNotFound):
			return err
		}
		if !who.EmailVerified && !(allowUnverified && l.EmailVerification == SignupVerifyNone) {
			return refuse("email-not-verified", ErrSignupEmailNotVerified)
		}
		policy, err := getPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		domain := EmailDomain(who.Email)
		if domain == "" || !policy.AllowsEmail(who.Email) ||
			(len(l.AllowedEmailDomains) > 0 && !slices.Contains(l.AllowedEmailDomains, domain)) {
			return refuse("domain", ErrSignupDomain)
		}
		if out.Membership, err = addMemberFrom(ctx, tx, tenantID, who.ID, "member", true, SourceSignup, &l.ID); err != nil {
			return err
		}
		named := map[string]bool{}
		for _, r := range l.AppRoles {
			named[r.App] = true
			// a savepoint, so that a role deleted since does not stop the join
			err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
				if err := checkSignupRoles(ctx, sp, tenantID, []InvitedRole{r}); err != nil {
					return err
				}
				_, err := createGrant(ctx, sp, tenantID, NewGrant{App: r.App, UserID: who.ID, Role: r.Role,
					WorkspaceID: r.WorkspaceID})
				return err
			})
			var bad *InvalidError
			if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) && !errors.As(err, &bad) {
				return err
			}
		}
		// the link's collections (none of which may hold a role a link cannot give: checked again, as the roles are,
		// since a collection may have changed while an older maturad ran), those given to everyone who joins, the
		// directory's; the default roles only for a link made with grant_defaults
		given, err := signupCollections(ctx, tx, tenantID, l.Collections)
		if err != nil {
			return err
		}
		if err := grantOnJoin(ctx, tx, tenantID, who.ID, Join{Source: "signup_link", Collections: given,
			By: l.CreatedBy, Named: named, Defaults: l.GrantDefaults, NoDefaults: !l.GrantDefaults}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE signup_link SET used = used + 1 WHERE tenant_id = $1 AND id = $2`,
			tenantID, l.ID); err != nil {
			return err
		}
		// the organisation just joined is the one the person's next sign-in opens, as after an invitation
		if _, err := tx.Exec(ctx, `UPDATE app_user SET last_tenant_id = $2 WHERE id = $1`, who.ID, tenantID); err != nil {
			return err
		}
		out.Joined = true
		return audit(ctx, tx, tenantID, "signup.joined", memberSubject(tenantID, who.ID),
			map[string]any{"link_id": l.ID, "label": l.Label, "user_id": who.ID})
	})
	if err != nil {
		return SignupJoin{}, err
	}
	if refused != nil {
		return SignupJoin{}, refused
	}
	return out, nil
}

// signupCollections is the link's collections that it may still give: those that exist and hold no app's owner role
// and no role holding "*" (UpdateRoleCollection refuses to add one to a collection a usable link names, but the
// owner role of an app may change with its manifest). One it may not give is skipped and audited.
func signupCollections(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, ids []uuid.UUID) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		err := checkJoinCollections(ctx, tx, tenantID, []uuid.UUID{id}, true)
		var bad *InvalidError
		switch {
		case err == nil:
			out = append(out, id)
		case errors.As(err, &bad):
			if err := audit(ctx, tx, tenantID, "authz.denied", collectionTarget(tenantID, id),
				map[string]any{"reason": "signup-collection-refused", "detail": bad.Msg}); err != nil {
				return nil, err
			}
		default:
			return nil, err
		}
	}
	return out, nil
}

// SignupOnly says whether every membership the person has, of any status, came from a sign-up link (and they have at
// least one): such a person creates no organisation unless the operator allows it (access features §4.2).
func (s *Store) SignupOnly(ctx context.Context, userID uuid.UUID) (bool, error) {
	var signup, all int
	err := s.tx(ctx, Scope{UserID: userID}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE source = 'signup'), count(*) FROM membership
			WHERE user_id = $1`, userID).Scan(&signup, &all)
	})
	return all > 0 && signup == all, err
}

// SignupCounts are an organisation's sign-up links as the operator's tenant page shows them.
type SignupCounts struct {
	ActiveLinks int `json:"active_links"`
	Members     int `json:"members"` // members (not removed) who joined by a link
}

// SignupCountsOf counts a tenant's usable links and the members who joined by one (operator scope).
func (s *Store) SignupCountsOf(ctx context.Context, sc Scope, tenantID uuid.UUID) (SignupCounts, error) {
	var out SignupCounts
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM signup_link WHERE tenant_id = $1 AND state = 'active' AND expires_at > now()
					AND used < max_uses),
				(SELECT count(*) FROM membership WHERE tenant_id = $1 AND source = 'signup' AND status <> 'removed')`,
			tenantID).Scan(&out.ActiveLinks, &out.Members)
	})
	return out, err
}
