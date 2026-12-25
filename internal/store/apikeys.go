// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// API keys for scripts (docs/guide/api-keys.md). A key belongs to one holder in one organisation, a person or a
// service account, and names one app and some of its permissions. What it may do is worked out at each use: its
// permissions cut by what the holder may do in the app at that moment. It carries no role and no second factor.

const (
	// APIKeyPrefix starts every API key, so that it is told from an access token and found by secret scanners.
	APIKeyPrefix = "mk_"
	// MaxAPIKeyDays is the longest a key lives; an organisation may set less (security_policy.api_key_max_days).
	MaxAPIKeyDays = 365
	// DefaultAPIKeyDays is how long a key lives when not told, or the organisation's maximum when that is less.
	DefaultAPIKeyDays = 90
	// MaxAPIKeysPerHolder and MaxAPIKeysPerTenant are how many live keys (not revoked, not expired) there may be.
	MaxAPIKeysPerHolder = 20
	MaxAPIKeysPerTenant = 500
	// MaxAPIKeyPermissions is how many permissions a key may name.
	MaxAPIKeyPermissions = 50
	// APIKeyTTL is how long an app may keep the answer to a verification.
	APIKeyTTL = 60 * time.Second

	apiKeyShown = 11 // how much of a key lists show
	// apiKeyKept is how long an expired key stays in lists, and a dead one in the table
	apiKeyKept = "30 days"
)

// APIKey describes a key without revealing it.
type APIKey struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	TenantName  string     `json:"tenant_name"`
	HolderID    uuid.UUID  `json:"holder_id"`
	HolderKind  string     `json:"holder_kind"` // human or service
	HolderName  *string    `json:"holder_name"`
	HolderEmail *string    `json:"holder_email"`
	App         string     `json:"app"`
	AppName     string     `json:"app_name"`
	Name        string     `json:"name"`
	Prefix      string     `json:"prefix"`
	Permissions []string   `json:"permissions"`
	CreatedBy   uuid.UUID  `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
}

// MadeAPIKey is a key just made, with the key itself: this is the only time it is shown.
type MadeAPIKey struct {
	APIKey
	Key string `json:"key"`
}

const apiKeyCols = `k.id, k.tenant_id, t.name, k.holder_id, u.kind, u.display_name, u.email, a.slug, a.name, k.name,
	k.prefix, k.permissions, k.created_by, k.created_at, k.expires_at, k.last_used_at`

const apiKeyFrom = ` FROM api_key k JOIN tenant t ON t.id = k.tenant_id JOIN app_user u ON u.id = k.holder_id
	JOIN app a ON a.id = k.app_id`

// apiKeyListed keeps revoked keys out of lists, and expired ones after a while.
const apiKeyListed = ` AND k.revoked_at IS NULL AND k.expires_at > now() - interval '` + apiKeyKept + `'`

func scanAPIKey(row pgx.Row) (APIKey, error) {
	var k APIKey
	err := row.Scan(&k.ID, &k.TenantID, &k.TenantName, &k.HolderID, &k.HolderKind, &k.HolderName, &k.HolderEmail,
		&k.App, &k.AppName, &k.Name, &k.Prefix, &k.Permissions, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt)
	return k, mapErr(err)
}

func collectAPIKeys(rows pgx.Rows, err error) ([]APIKey, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (APIKey, error) { return scanAPIKey(r) })
}

// auditAPIKey records what happened to a key. A service account is named as agent, which its events are read by.
func auditAPIKey(ctx context.Context, tx pgx.Tx, action string, k APIKey) error {
	data := map[string]any{"id": k.ID, "holder_id": k.HolderID, "app": k.App, "name": k.Name,
		"permissions": k.Permissions, "expires_at": k.ExpiresAt}
	if k.HolderKind != "human" {
		data["agent_id"] = k.HolderID
		if k.HolderName != nil {
			data["agent_name"] = *k.HolderName
		}
	}
	return audit(ctx, tx, k.TenantID, action, "tenants/"+k.TenantID.String()+"/api-keys/"+k.ID.String(), data)
}

// APIKeyError refuses a new key for a reason with a problem type of its own.
type APIKeyError struct{ Code, Msg string }

func (e *APIKeyError) Error() string { return e.Msg }

// The codes of an APIKeyError.
const (
	APIKeysOff         = "api-keys-off"
	APIKeyWider        = "api-key-wider"
	APIKeyLimit        = "api-key-limit"
	APIKeySecondFactor = "second-factor" // the person's sign-in has none and the organisation requires one
)

// ErrNotServiceAccount: keys are for people and service accounts.
var ErrNotServiceAccount = fmt.Errorf("%w: not a service account of this organisation", ErrNotFound)

// NewAPIKey is what is asked for. Holder is the person asking, or a service account an owner or admin names.
type NewAPIKey struct {
	Holder        uuid.UUID
	Service       bool // Holder is to be a service account; otherwise a person
	App           string
	Name          string
	Permissions   []string
	ExpiresInDays *int // nil: DefaultAPIKeyDays, or the organisation's maximum
	SecondFactor  bool // the person's sign-in had a second factor; not asked for a service account
}

// apiKeyDays is the longest a new key may live under the policy.
func (p SecurityPolicy) apiKeyDays() int {
	if p.APIKeyMaxDays != nil {
		return *p.APIKeyMaxDays
	}
	return MaxAPIKeyDays
}

// apiKeyHolder reads who a key is for and their membership: ErrNotFound (ErrNotServiceAccount) when they may not have
// one here now. tx is in the tenant's scope.
func apiKeyHolder(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, service bool) (Membership, error) {
	missing := ErrNotFound
	if service {
		missing = ErrNotServiceAccount
	}
	m, err := getMember(ctx, tx, tenantID, id, false)
	if err == ErrNotFound || (err == nil && (m.Status != "active" || (m.Kind == "service") != service || m.Kind == "agent")) {
		return m, missing
	}
	if err != nil {
		return m, err
	}
	ok, err := holderActive(ctx, tx, tenantID, id, m.Kind)
	if err == nil && !ok {
		err = missing
	}
	return m, err
}

// holderActive says whether a member's account is active and, for a service account, so is its record, unexpired.
func holderActive(ctx context.Context, tx pgx.Tx, tenantID, id uuid.UUID, kind string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user WHERE id = $2 AND kind = $3 AND status = 'active')
		AND ($3 = 'human' OR EXISTS (SELECT 1 FROM agent WHERE tenant_id = $1 AND id = $2 AND kind = 'service'
			AND status = 'active' AND (expires_at IS NULL OR expires_at > now())))`, tenantID, id, kind).Scan(&ok)
	return ok, err
}

// holderPerms is what a member may do in the app now, in the organisation's default workspace, which is also returned:
// what a token without a chosen workspace carries.
func holderPerms(ctx context.Context, tx pgx.Tx, app App, m Membership) ([]string, uuid.UUID, error) {
	wid, err := chooseWorkspace(ctx, tx, m.TenantID, "")
	if err != nil {
		return nil, wid, err
	}
	roles, err := rolesFor(ctx, tx, app, m.TenantID, m.UserID, m.TenantRole, wid)
	if err != nil {
		return nil, wid, err
	}
	perms, err := permsOf(ctx, tx, app.ID, roles)
	return perms, wid, err
}

// CreateAPIKey makes a key; the key itself is in the result only. sc is the caller's scope: the caller has
// checked that they are the holder, or an owner or admin when in.Service.
func (s *Store) CreateAPIKey(ctx context.Context, sc Scope, tenantID uuid.UUID, in NewAPIKey) (MadeAPIKey, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return MadeAPIKey{}, invalid("name is required: at most 100 characters, on one line")
	}
	if len(in.Permissions) == 0 || len(in.Permissions) > MaxAPIKeyPermissions {
		return MadeAPIKey{}, invalid("permissions must name 1 to %d of the app's permissions", MaxAPIKeyPermissions)
	}
	perms := sortedSet(in.Permissions)
	if slices.Contains(perms, "*") {
		return MadeAPIKey{}, invalid("a key names each permission: * is not one")
	}
	secret, err := randomSecret(APIKeyPrefix)
	if err != nil {
		return MadeAPIKey{}, err
	}
	var out APIKey
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// one at a time in the organisation: the counts below hold, and the holder is not removed meanwhile
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		m, err := apiKeyHolder(ctx, tx, tenantID, in.Holder, in.Service)
		if err != nil {
			return err
		}
		p, err := getPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		if p.APIKeys == "off" {
			return &APIKeyError{APIKeysOff, "This organisation does not allow API keys."}
		}
		if !in.Service && p.RequireMFA && !in.SecondFactor {
			// a key works without a second factor from then on, so making one takes it. A session of the
			// organisation's own identity provider is that provider's to secure (checkSecondFactor); which provider a
			// session came through is not known here, so with a connection nobody is asked.
			var sso bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_sso WHERE tenant_id = $1)`,
				tenantID).Scan(&sso); err != nil {
				return err
			}
			if !sso {
				return &APIKeyError{APIKeySecondFactor, "this organisation requires a second factor"}
			}
		}
		most := p.apiKeyDays()
		days := min(DefaultAPIKeyDays, most)
		if in.ExpiresInDays != nil {
			if days = *in.ExpiresInDays; days < 1 || days > most {
				return invalid("expires_in_days must be from 1 to %d: a key lives at most %d days here", most, most)
			}
		}
		app, err := getAppBySlug(ctx, tx, in.App)
		if err != nil {
			return err
		}
		if err := tenantUsesApp(ctx, tx, tenantID, app.ID); err != nil {
			return err
		}
		known, err := catalogueOf(ctx, tx, app.ID)
		if err != nil {
			return err
		}
		held, _, err := holderPerms(ctx, tx, app, m)
		if err != nil {
			return err
		}
		for _, perm := range perms {
			if !known[perm] {
				return invalid("%s has no permission %q", app.Name, perm)
			}
			if slices.Contains(held, "*") || slices.Contains(held, perm) {
				continue
			}
			msg := "You do not hold " + perm + " in " + app.Name + ", so a key of yours cannot carry it."
			if in.Service {
				msg = deref(m.DisplayName) + " does not hold " + perm + " in " + app.Name + ", so its key cannot carry it."
			}
			return &APIKeyError{APIKeyWider, msg}
		}
		// what ended long ago is of no use any more; the audit log says what it was
		if _, err := tx.Exec(ctx, `DELETE FROM api_key WHERE tenant_id = $1
			AND least(revoked_at, expires_at) < now() - interval '`+apiKeyKept+`'`, tenantID); err != nil {
			return err
		}
		var own, all int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE holder_id = $2), count(*) FROM api_key
			WHERE tenant_id = $1 AND revoked_at IS NULL AND expires_at > now()`, tenantID, in.Holder).Scan(&own, &all); err != nil {
			return err
		}
		switch {
		case own >= MaxAPIKeysPerHolder && in.Service:
			return &APIKeyError{APIKeyLimit, fmt.Sprintf("%s has %d keys. Revoke one first.", deref(m.DisplayName), own)}
		case own >= MaxAPIKeysPerHolder:
			return &APIKeyError{APIKeyLimit, fmt.Sprintf("You have %d keys in this organisation. Revoke one first.", own)}
		case all >= MaxAPIKeysPerTenant:
			return &APIKeyError{APIKeyLimit, fmt.Sprintf("This organisation has %d keys. Someone must revoke one first.", all)}
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO api_key (id, tenant_id, holder_id, app_id, name, prefix, key_hash,
			permissions, created_by, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9,
			now() + make_interval(days => $10))`, id, tenantID, in.Holder, app.ID, name, secret[:apiKeyShown],
			hashSecret(secret), perms, sc.UserID, days); err != nil {
			return mapErr(err)
		}
		if out, err = scanAPIKey(tx.QueryRow(ctx, `SELECT `+apiKeyCols+apiKeyFrom+` WHERE k.id = $1`, id)); err != nil {
			return err
		}
		return auditAPIKey(ctx, tx, "api_key.created", out)
	})
	if err != nil {
		return MadeAPIKey{}, err
	}
	return MadeAPIKey{APIKey: out, Key: secret}, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// MyAPIKeys lists a person's keys in every organisation, newest first: those that work and those lately expired.
func (s *Store) MyAPIKeys(ctx context.Context, userID uuid.UUID) ([]APIKey, error) {
	var out []APIKey
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = collectAPIKeys(tx.Query(ctx, `SELECT `+apiKeyCols+apiKeyFrom+` WHERE k.holder_id = $1`+apiKeyListed+`
			ORDER BY k.created_at DESC, k.id DESC`, userID))
		return err
	})
	return out, err
}

// TenantAPIKeys lists the organisation's keys, newest first, a page at a time, of one holder when given.
func (s *Store) TenantAPIKeys(ctx context.Context, sc Scope, tenantID uuid.UUID, holder *uuid.UUID, p Page) (out []APIKey, next string, err error) {
	after, err := p.after("api-keys", "tu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = collectAPIKeys(tx.Query(ctx, `SELECT `+apiKeyCols+apiKeyFrom+` WHERE k.tenant_id = $1`+apiKeyListed+`
			AND ($2::uuid IS NULL OR k.holder_id = $2) AND ($3 OR (k.created_at, k.id) < ($4, $5::uuid))
			ORDER BY k.created_at DESC, k.id DESC LIMIT $6`, tenantID, holder, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1))
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "api-keys", func(k APIKey) []string { return []string{timeKey(k.CreatedAt), k.ID.String()} })
	return out, next, nil
}

// RevokeMyAPIKey stops a person's own key, in whatever organisation and state it is.
func (s *Store) RevokeMyAPIKey(ctx context.Context, userID, id uuid.UUID) error {
	var tenantID uuid.UUID
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT tenant_id FROM api_key WHERE id = $1 AND holder_id = $2`, id, userID).
			Scan(&tenantID))
	})
	if err != nil {
		return err
	}
	return s.revokeAPIKey(ctx, Scope{UserID: userID}, tenantID, id, &userID)
}

// RevokeAPIKey stops any key of the organisation.
func (s *Store) RevokeAPIKey(ctx context.Context, sc Scope, tenantID, id uuid.UUID) error {
	return s.revokeAPIKey(ctx, sc, tenantID, id, nil)
}

func (s *Store) revokeAPIKey(ctx context.Context, sc Scope, tenantID, id uuid.UUID, holder *uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE api_key SET revoked_at = now(), revoked_by = $3 WHERE tenant_id = $1 AND id = $2
			AND revoked_at IS NULL AND ($4::uuid IS NULL OR holder_id = $4)`, tenantID, id, uuidOrNil(sc.UserID), holder)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrNotFound
		}
		if err != nil {
			return err
		}
		k, err := scanAPIKey(tx.QueryRow(ctx, `SELECT `+apiKeyCols+apiKeyFrom+` WHERE k.id = $1`, id))
		if err != nil {
			return err
		}
		return auditAPIKey(ctx, tx, "api_key.revoked", k)
	})
}

// revokeAPIKeysOf ends a holder's keys in the organisation, in the transaction that ends their membership, so that
// joining again does not bring them back.
func revokeAPIKeysOf(ctx context.Context, tx pgx.Tx, tenantID, holder uuid.UUID) error {
	keys, err := collectAPIKeys(tx.Query(ctx, `SELECT `+apiKeyCols+apiKeyFrom+` WHERE k.tenant_id = $1
		AND k.holder_id = $2 AND k.revoked_at IS NULL ORDER BY k.id FOR UPDATE OF k`, tenantID, holder))
	if err != nil || len(keys) == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE api_key SET revoked_at = now() WHERE tenant_id = $1 AND holder_id = $2
		AND revoked_at IS NULL`, tenantID, holder); err != nil {
		return err
	}
	for _, k := range keys {
		if k.ExpiresAt.Before(time.Now()) {
			continue // it had ended already
		}
		if err := auditAPIKey(ctx, tx, "api_key.revoked", k); err != nil {
			return err
		}
	}
	return nil
}

// APIKeyOptions says what a key of a holder could carry.
type APIKeyOptions struct {
	Allowed bool        `json:"allowed"`  // the organisation allows keys
	MaxDays int         `json:"max_days"` // the longest one may live there
	Apps    []APIKeyApp `json:"apps"`
}

// APIKeyApp is an app the holder may do something in, and what.
type APIKeyApp struct {
	App         string          `json:"app"`
	Name        string          `json:"name"`
	Permissions []PermissionDef `json:"permissions"`
}

// APIKeyOptions lists the enabled apps the holder has a permission in, with those permissions. service as in
// NewAPIKey.
func (s *Store) APIKeyOptions(ctx context.Context, sc Scope, tenantID, holder uuid.UUID, service bool) (APIKeyOptions, error) {
	out := APIKeyOptions{Apps: []APIKeyApp{}}
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		m, err := apiKeyHolder(ctx, tx, tenantID, holder, service)
		if err != nil {
			return err
		}
		p, err := getPolicy(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		out.Allowed, out.MaxDays = p.APIKeys != "off", p.apiKeyDays()
		rows, err := tx.Query(ctx, `SELECT `+appCols+` FROM app WHERE status = 'active' AND id IN
			(SELECT app_id FROM tenant_app WHERE tenant_id = $1 AND status = 'enabled') ORDER BY lower(name), slug`, tenantID)
		if err != nil {
			return err
		}
		apps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (App, error) { return scanApp(r) })
		if err != nil {
			return err
		}
		for _, app := range apps {
			held, _, err := holderPerms(ctx, tx, app, m)
			if err != nil {
				return err
			}
			if len(held) == 0 {
				continue
			}
			rows, err := tx.Query(ctx, `SELECT name, coalesce(description, '') FROM app_permission WHERE app_id = $1
				AND ('*' = ANY($2) OR name = ANY($2)) ORDER BY name`, app.ID, held)
			if err != nil {
				return err
			}
			perms, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PermissionDef, error) {
				var d PermissionDef
				err := r.Scan(&d.Name, &d.Description)
				return d, err
			})
			if err != nil {
				return err
			}
			if len(perms) > 0 {
				out.Apps = append(out.Apps, APIKeyApp{App: app.Slug, Name: app.Name, Permissions: perms})
			}
		}
		return nil
	})
	return out, err
}

// APIKeyPrincipal is whom a verified key acts as, in the claims of an access token (contract §2) that say who and
// where, with what the key may do now. It never holds a role, an organisation role or a second factor.
type APIKeyPrincipal struct {
	Sub           uuid.UUID  `json:"sub"`
	Kind          string     `json:"kind"`
	Email         string     `json:"email,omitempty"`
	EmailVerified bool       `json:"email_verified,omitempty"`
	Name          string     `json:"name,omitempty"`
	TenantID      uuid.UUID  `json:"tid"`
	TenantSlug    string     `json:"tenant"`
	WorkspaceID   *uuid.UUID `json:"wid,omitempty"`
	TenantRoles   []string   `json:"troles"`
	Roles         []string   `json:"roles"`
	Perms         []string   `json:"perms"`
	APIKey        struct {
		ID        uuid.UUID `json:"id"`
		Name      string    `json:"name"`
		ExpiresAt time.Time `json:"expires_at"`
	} `json:"api_key"`
}

// VerifyAPIKey says whom a key acts as at the app and what it may do there now: ErrNotFound when it is no key, was
// revoked, has expired, is another app's, or its holder, organisation or app is not active there any more, or the
// organisation forbids keys. It records the key's use at most once a minute, and its first (api_key.used_first).
func (s *Store) VerifyAPIKey(ctx context.Context, app App, key string) (APIKeyPrincipal, error) {
	var out APIKeyPrincipal
	if !strings.HasPrefix(key, APIKeyPrefix) || len(key) > 100 {
		return out, ErrNotFound
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		k, err := scanAPIKey(tx.QueryRow(ctx, `SELECT `+apiKeyCols+apiKeyFrom+` WHERE k.key_hash = $1 AND k.app_id = $2
			AND k.revoked_at IS NULL AND k.expires_at > now() AND t.status = 'active'`, hashSecret(key), app.ID))
		if err != nil {
			return err
		}
		// operator scope was to find the organisation: everything else is read in its own
		if err := s.setScope(ctx, tx, Scope{UserID: k.HolderID, TenantID: k.TenantID}); err != nil {
			return err
		}
		m, err := apiKeyHolder(ctx, tx, k.TenantID, k.HolderID, k.HolderKind == "service")
		if err != nil {
			return err
		}
		if err := tenantUsesApp(ctx, tx, k.TenantID, app.ID); err != nil {
			return err
		}
		if p, err := getPolicy(ctx, tx, k.TenantID); err != nil {
			return err
		} else if p.APIKeys == "off" {
			return ErrNotFound
		}
		held, wid, err := holderPerms(ctx, tx, app, m)
		if err != nil {
			return err
		}
		u, err := scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM app_user WHERE id = $1`, k.HolderID))
		if err != nil {
			return err
		}
		out = APIKeyPrincipal{Sub: k.HolderID, Kind: k.HolderKind, Email: deref(u.Email), EmailVerified: u.EmailVerified,
			Name: deref(u.DisplayName), TenantID: k.TenantID, TenantRoles: []string{}, Roles: []string{},
			Perms: IntersectPerms(k.Permissions, held)}
		out.APIKey.ID, out.APIKey.Name, out.APIKey.ExpiresAt = k.ID, k.Name, k.ExpiresAt
		if wid != uuid.Nil {
			out.WorkspaceID = &wid
		}
		if err := tx.QueryRow(ctx, `SELECT slug FROM tenant WHERE id = $1`, k.TenantID).Scan(&out.TenantSlug); err != nil {
			return mapErr(err)
		}
		return usedAPIKey(ctx, tx, k)
	})
	if err != nil {
		return APIKeyPrincipal{}, err
	}
	return out, nil
}

// usedAPIKey records a use, at most once a minute, and the first in the organisation's log.
func usedAPIKey(ctx context.Context, tx pgx.Tx, k APIKey) error {
	if k.LastUsedAt != nil {
		if time.Since(*k.LastUsedAt) < time.Minute {
			return nil
		}
		// a row someone else is writing is being used or revoked: nothing to wait for
		_, err := tx.Exec(ctx, `UPDATE api_key SET last_used_at = now() WHERE id =
			(SELECT id FROM api_key WHERE id = $1 FOR UPDATE SKIP LOCKED)`, k.ID)
		return err
	}
	// only one request records the first use: the others wait for its row lock and then find last_used_at set
	tag, err := tx.Exec(ctx, `UPDATE api_key SET last_used_at = now() WHERE id = $1 AND last_used_at IS NULL`, k.ID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return auditAPIKey(ctx, tx, "api_key.used_first", k)
}
