// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MaxPermsInToken is where the token switches from `perms` to `perms_ref` (contract §2).
const MaxPermsInToken = 40

// TokenRequest is what Keycloak's mapper sends when it issues a token for a user and an app's client.
type TokenRequest struct {
	User      UserProfile
	ClientID  string
	Tenant    string // slug or id; empty, TenantLast or TenantChoose: the tenant used last, else the first one
	Workspace string // id; empty means the tenant's default workspace
	// The Keycloak session the token is issued from: when it started and when the mapper last issued a token in
	// it. Zero values skip the tenant's session limits.
	SessionStarted time.Time
	SessionLastUse time.Time
	Now            time.Time // default time.Now()
	// ACRLevel is the Keycloak session's level of authentication (2: a second factor was given in it); nil when the
	// realm cannot say, having no step-up flows, and then a tenant's second-factor rule is not asked of the token.
	ACRLevel *int
	// IDPAlias is the identity provider the session was signed in through, if any: a tenant's own provider is
	// responsible for the second factor of the sessions it opens (technical specification §16.2).
	IDPAlias string
	// App is the audience an agent's client asked for (audience, resource or matura_app parameter): an app's client
	// id or one of its manifest's auth resources. Empty: the one app the agent has grants for.
	App string
	// APIAudience is maturad's own API audience (MATURA_AUDIENCE): an agent may ask for a token for it.
	APIAudience string
}

// The values of matura_tenant that name no organisation. "@" cannot occur in a slug. TenantChoose asks Keycloak's
// chooser to show its page and TenantLast not to; to a token they both mean none named.
const (
	TenantLast   = "@last"
	TenantChoose = "@choose"
)

// TokenContext is the Matura part of an access token (contract §2).
type TokenContext struct {
	TenantID    *uuid.UUID       `json:"tid,omitempty"`
	TenantSlug  string           `json:"tenant,omitempty"`
	WorkspaceID *uuid.UUID       `json:"wid,omitempty"`
	TenantRoles []string         `json:"troles"`
	Roles       []string         `json:"roles"`
	Perms       []string         `json:"perms,omitempty"`
	PermsRef    string           `json:"perms_ref,omitempty"`
	Versions    map[string]int64 `json:"ver"`
	PlaceMode   string           `json:"pmode,omitempty"`
	Kind        string           `json:"kind"`          // of the subject: human, service or agent (TS15)
	Act         *TokenActor      `json:"act,omitempty"` // delegated tokens: the agent or outside client acting for sub (RFC 8693)
	// Audience is the app a token is for, to be added to its aud: of an agent's token, and of a token for a client
	// maturad made.
	Audience string `json:"aud,omitempty"`
	// AudAlso are the client ids of the agents that may exchange a person's token (auth.delegation; delegation.go),
	// added to its aud; AudLeftOut says that more agents hold a role in the app than a token names.
	AudAlso    []string `json:"aud_also,omitempty"`
	AudLeftOut bool     `json:"aud_left_out,omitempty"`
	// Extra are the claims the app's manifest asks for under names of its own (auth.claims, P5). Keycloak's mapper
	// adds only names that are valid and not reserved.
	Extra map[string]any `json:"x,omitempty"`
}

// TokenActor is the act claim of a delegated token (RFC 8693 §4.1).
type TokenActor struct {
	Sub      uuid.UUID `json:"sub"`
	Kind     string    `json:"kind"`
	ClientID string    `json:"client_id"`
}

// TokenRefusal says why no token may be issued; Code becomes the OAuth error description.
type TokenRefusal struct{ Code, Msg string }

func (e *TokenRefusal) Error() string { return e.Msg }

func refuse(code, msg string) error { return &TokenRefusal{Code: code, Msg: msg} }

// TokenContextFor works out the claims for a token, recording the user on first sight and remembering the tenant
// they chose. It refuses inactive users, tenants the user does not belong to, inactive tenants and tenants that
// have not enabled the app (RL-2). Suspended tenants and tenants pending deletion refuse everyone, owners too (TN-3).
//
// It is called for every token and refresh, so a person's token for an app takes one transaction when there is
// nothing to write first: the account is recorded as the token describes it and no invitation waits for it
// (signedInUser). Only then are the account written and invitations accepted, in transactions of their own.
func (s *Store) TokenContextFor(ctx context.Context, req TokenRequest) (TokenContext, error) {
	var out TokenContext
	var agent *Agent
	issued, outside := false, false
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		ag, err := agentByClient(ctx, tx, req.ClientID)
		switch {
		case err == nil:
			agent = &ag
			return nil
		case err != ErrNotFound:
			return err
		case strings.HasPrefix(req.ClientID, PortalClientPrefix):
			return nil // portalTokenContext reads what it needs
		case strings.HasPrefix(req.ClientID, OutsideClientPrefix):
			// an outside client, unless an operator gave an app such a client id
			var app bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app WHERE client_id = $1)`, req.ClientID).
				Scan(&app); err != nil {
				return err
			}
			if outside = !app; outside {
				return nil
			}
		}
		u, ready, err := signedInUser(ctx, tx, req.User)
		if err != nil || !ready {
			return err
		}
		issued = true
		// operator scope was for the agent and the invitations: the claims are read as the user
		if err := s.setScope(ctx, tx, Scope{UserID: u.ID}); err != nil {
			return err
		}
		out, err = appTokenContext(ctx, tx, u, req)
		return err
	})
	switch {
	case err != nil || issued:
		return out, err
	case agent != nil:
		return s.agentTokenContext(ctx, *agent, req)
	case outside:
		return s.outsideTokenContext(ctx, req)
	}
	// an organisation's own portal (portaltokens.go): the organisation is the client's
	if out, ok, err := s.portalTokenContext(ctx, req); ok || err != nil {
		return out, err
	}
	u, err := s.UpsertUser(ctx, req.User)
	if err != nil {
		return TokenContext{}, err
	}
	if u.Status != "active" {
		return TokenContext{}, refuseInactive()
	}
	// an account made for a temporary-password invitation joins its tenant at its first sign-in (TS6)
	if err := s.AcceptTempPasswordInvitations(ctx, u.ID); err != nil {
		return TokenContext{}, err
	}
	err = s.tx(ctx, Scope{UserID: u.ID}, func(tx pgx.Tx) (err error) {
		out, err = appTokenContext(ctx, tx, u, req)
		return err
	})
	return out, err
}

func refuseInactive() error { return refuse("user_inactive", "this account is deactivated") }

// appTokenContext works out the claims of a person's token for an app's client. tx is in the user's scope; it sets
// the tenant once one is chosen.
func appTokenContext(ctx context.Context, tx pgx.Tx, u User, req TokenRequest) (TokenContext, error) {
	if u.Status != "active" {
		return TokenContext{}, refuseInactive()
	}
	out := TokenContext{TenantRoles: []string{}, Roles: []string{}, Versions: map[string]int64{"u": u.Version},
		Kind: u.Kind}
	app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app WHERE client_id = $1`, req.ClientID))
	if err == ErrNotFound || (err == nil && app.Status != "active") {
		return out, refuse("unknown_client", "no active app uses this client id")
	}
	if err != nil {
		return out, err
	}
	// a client maturad made has no audience mapper (its service account may add only Matura's): the app is named
	// as audience here (§6.2). Never maturad's own audience, whatever an app calls its client.
	own, err := ownsClient(ctx, tx, app.ID, req.ClientID)
	if err != nil {
		return out, err
	}
	if own && !strings.EqualFold(req.ClientID, req.APIAudience) {
		out.Audience = app.ClientID
	}
	t, m, err := chooseTenant(ctx, tx, u.ID, req.Tenant)
	if err != nil || t == nil {
		return out, err // no tenant yet: a token without tid, for onboarding
	}
	if err := setTenant(ctx, tx, t.ID); err != nil {
		return out, err
	}
	if err := tenantRefusal(*t); err != nil {
		return out, err
	}
	if err := checkSessionLimits(ctx, tx, t.ID, req); err != nil {
		return out, err
	}
	var enabled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_app WHERE tenant_id = $1 AND app_id = $2
		AND status = 'enabled')`, t.ID, app.ID).Scan(&enabled); err != nil {
		return out, err
	}
	if !enabled {
		return out, refuse("app_not_enabled", "this organisation has not enabled "+app.Name)
	}
	// after the checks a second factor would not change, so nobody is sent to give one for nothing
	if err := checkSecondFactor(ctx, tx, t.ID, req); err != nil {
		return out, err
	}
	wid, err := chooseWorkspace(ctx, tx, t.ID, req.Workspace)
	if err != nil {
		return out, err
	}
	roles, err := rolesFor(ctx, tx, app, t.ID, u.ID, m.TenantRole, wid)
	if err != nil {
		return out, err
	}
	perms, err := permsOf(ctx, tx, app.ID, roles)
	if err != nil {
		return out, err
	}
	var mode *string
	if err := tx.QueryRow(ctx, `SELECT mode FROM binding WHERE tenant_id = $1 AND app_id = $2
		AND service = 'main'`, t.ID, app.ID).
		Scan(&mode); err != nil && mapErr(err) != ErrNotFound {
		return out, err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_user SET last_tenant_id = $2 WHERE id = $1
		AND last_tenant_id IS DISTINCT FROM $2`, u.ID, t.ID); err != nil {
		return out, err
	}
	out.TenantID, out.TenantSlug, out.TenantRoles, out.Roles = &t.ID, t.Slug, []string{m.TenantRole}, roles
	if wid != uuid.Nil {
		out.WorkspaceID = &wid
	}
	if len(perms) > MaxPermsInToken && !app.Manifest.AsksPermsInline() {
		out.PermsRef = "matura_app_role"
	} else {
		out.Perms = perms
	}
	out.Extra = app.Manifest.ExtraClaims(roles, perms)
	if app.Manifest.Auth.Delegation == DelegationOrganisationAgents {
		if out.AudAlso, out.AudLeftOut, err = delegates(ctx, tx, t.ID, app.ID); err != nil {
			return out, err
		}
	}
	out.Versions["m"], out.Versions["t"] = m.Version, t.Version
	if mode != nil {
		out.PlaceMode = *mode
	}
	return out, nil
}

// checkSessionLimits refuses a token from a Keycloak session older than the tenant's session_max_age, or idle (no
// token issued in it) for longer than its idle_timeout (security policy, TS12).
func checkSessionLimits(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, req TokenRequest) error {
	if req.SessionStarted.IsZero() {
		return nil
	}
	p, err := getPolicy(ctx, tx, tenantID)
	if err != nil {
		return err
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	if p.SessionMaxAge != nil && now.Sub(req.SessionStarted) > time.Duration(*p.SessionMaxAge)*time.Second {
		return refuse("session_expired", "this organisation limits how long a sign-in lasts; sign in again")
	}
	if p.IdleTimeout != nil && !req.SessionLastUse.IsZero() &&
		now.Sub(req.SessionLastUse) > time.Duration(*p.IdleTimeout)*time.Second {
		return refuse("session_expired", "you were inactive for longer than this organisation allows; sign in again")
	}
	return nil
}

// SecondFactorLevel is the level of authentication at which a second factor was given (contract §2, `acr`).
const SecondFactorLevel = 2

// checkSecondFactor refuses a token for a tenant that requires a second factor from a session that had none, however
// the person came to the tenant: signing in, switching, joining during the session, or the rule being turned on
// (security policy, TS12). A session signed in through the tenant's own identity provider is that provider's to
// secure.
func checkSecondFactor(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, req TokenRequest) error {
	if req.ACRLevel == nil || *req.ACRLevel >= SecondFactorLevel {
		return nil
	}
	p, err := getPolicy(ctx, tx, tenantID)
	if err != nil || !p.RequireMFA {
		return err
	}
	if req.IDPAlias != "" {
		var own bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_sso WHERE tenant_id = $1 AND alias = $2)`,
			tenantID, req.IDPAlias).Scan(&own); err != nil || own {
			return err
		}
	}
	return refuse("mfa_required", "this organisation requires a second factor; sign in again with acr_values=2")
}

// chooseTenant picks the tenant named in the request, else an active one (the last used first, then by name), so a
// suspended tenant is only chosen, and refused, when the user has no active one or names it. A tenant the user is
// not an active member of is refused when named, and skipped otherwise.
func chooseTenant(ctx context.Context, tx pgx.Tx, userID uuid.UUID, want string) (*Tenant, Membership, error) {
	q := `SELECT ` + tenantColsOf("t") + `, m.tenant_role, m.version
		FROM membership m JOIN tenant t ON t.id = m.tenant_id
		WHERE m.user_id = $1 AND m.status = 'active' AND t.status <> 'deleted'`
	var args = []any{userID}
	if want == TenantLast || want == TenantChoose {
		want = ""
	}
	switch {
	case want != "":
		if id, err := uuid.Parse(want); err == nil {
			q += ` AND t.id = $2`
			args = append(args, id)
		} else {
			q += ` AND t.slug = $2`
			args = append(args, want)
		}
	default:
		q += ` ORDER BY (t.status = 'active') DESC,
			(t.id = (SELECT last_tenant_id FROM app_user WHERE id = $1)) DESC NULLS LAST, t.name`
	}
	q += ` LIMIT 1`
	var t Tenant
	var m Membership
	err := tx.QueryRow(ctx, q, args...).Scan(append(tenantDest(&t), &m.TenantRole, &m.Version)...)
	if err == pgx.ErrNoRows {
		if want != "" {
			return nil, m, refuse("not_a_member", "you are not a member of this organisation")
		}
		return nil, m, nil
	}
	if err != nil {
		return nil, m, err
	}
	return &t, m, nil
}

func chooseWorkspace(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, want string) (uuid.UUID, error) {
	var id uuid.UUID
	if want != "" {
		wid, err := uuid.Parse(want)
		if err != nil {
			return uuid.Nil, refuse("unknown_workspace", "no such workspace in this organisation")
		}
		err = tx.QueryRow(ctx, `SELECT id FROM workspace WHERE tenant_id = $1 AND id = $2 AND status = 'active'`,
			tenantID, wid).Scan(&id)
		if err == pgx.ErrNoRows {
			return uuid.Nil, refuse("unknown_workspace", "no such workspace in this organisation")
		}
		return id, err
	}
	err := tx.QueryRow(ctx, `SELECT id FROM workspace WHERE tenant_id = $1 AND is_default`, tenantID).Scan(&id)
	if err == pgx.ErrNoRows {
		return uuid.Nil, nil
	}
	return id, err
}

// rolesFor returns the user's roles for the app in the tenant: active grants for the whole tenant or the chosen
// workspace, plus the manifest's owner role for those who hold it without a grant (implicitRole).
func rolesFor(ctx context.Context, tx pgx.Tx, app App, tenantID, userID uuid.UUID, tenantRole string, wid uuid.UUID) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT role FROM role_grant WHERE tenant_id = $1 AND app_id = $2
		AND subject_type = 'user' AND subject_id = $3 AND status = 'active'
		AND (workspace_id IS NULL OR workspace_id = $4)`, tenantID, app.ID, userID, wid)
	if err != nil {
		return nil, err
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if app.Manifest.OwnerRole != "" && !slices.Contains(roles, app.Manifest.OwnerRole) {
		implicit, err := implicitRole(ctx, tx, tenantID, tenantRole)
		if err != nil {
			return nil, err
		}
		if implicit {
			roles = append(roles, app.Manifest.OwnerRole)
		}
	}
	sort.Strings(roles)
	return roles, nil
}

// implicitRole says whether a member whose tenant role is tenantRole holds each app's owner role without a grant
// (RL-5, docs/review/2026-11-30-portals-roles-linking.md §2.2): owners always; admins only until the organisation's
// one-time change to access only through roles has run (tenant.access_v2_at, accessupgrade.go), which first gives them
// those roles as grants, so that there is no moment in which they have lost access; nobody else.
func implicitRole(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, tenantRole string) (bool, error) {
	switch tenantRole {
	case "owner":
		return true, nil
	case "admin":
		var before bool
		err := tx.QueryRow(ctx, `SELECT access_v2_at IS NULL FROM tenant WHERE id = $1`, tenantID).Scan(&before)
		return before, mapErr(err)
	}
	return false, nil
}

// permsOf expands roles into the sorted union of their permissions; any "*" makes it ["*"] (technical spec §6).
func permsOf(ctx context.Context, tx pgx.Tx, appID uuid.UUID, roles []string) ([]string, error) {
	if len(roles) == 0 {
		return []string{}, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT unnest(permissions) FROM app_role WHERE app_id = $1 AND name = ANY($2)`,
		appID, roles)
	if err != nil {
		return nil, err
	}
	perms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if slices.Contains(perms, "*") {
		return []string{"*"}, nil
	}
	sort.Strings(perms)
	return perms, nil
}
