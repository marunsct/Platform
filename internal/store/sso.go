// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Domain is an email domain a tenant claims (TS13). It counts once its DNS challenge is verified.
type Domain struct {
	TenantID      uuid.UUID  `json:"tenant_id"`
	Domain        string     `json:"domain"`
	Challenge     string     `json:"-"`
	VerifiedAt    *time.Time `json:"verified_at"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastError     *string    `json:"last_error"`
	Version       int64      `json:"version"`
	CreatedAt     time.Time  `json:"created_at"`
}

const domainCols = `tenant_id, domain, challenge, verified_at, last_checked_at, last_error, version, created_at`

func scanDomain(row pgx.Row) (Domain, error) {
	var d Domain
	err := row.Scan(&d.TenantID, &d.Domain, &d.Challenge, &d.VerifiedAt, &d.LastCheckedAt, &d.LastError, &d.Version,
		&d.CreatedAt)
	return d, mapErr(err)
}

func domainTarget(tenantID uuid.UUID, domain string) string {
	return "tenants/" + tenantID.String() + "/domains/" + domain
}

// NormalizeDomain lower-cases a domain name and checks its form.
func NormalizeDomain(d string) (string, error) {
	d = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
	if len(d) > 253 || !domainRE.MatchString(d) {
		return "", invalid("%q is not a domain name", d)
	}
	return d, nil
}

// EmailDomain is the lower-cased part after the last @, or "" when there is none.
func EmailDomain(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return ""
	}
	return strings.ToLower(email[at+1:])
}

// AddDomain claims a domain for the tenant with the given DNS challenge value.
func (s *Store) AddDomain(ctx context.Context, sc Scope, tenantID uuid.UUID, domain, challenge string) (Domain, error) {
	domain, err := NormalizeDomain(domain)
	if err != nil {
		return Domain{}, err
	}
	var out Domain
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if out, err = scanDomain(tx.QueryRow(ctx, `INSERT INTO tenant_domain (tenant_id, domain, challenge, version)
			VALUES ($1, $2, $3, $4) RETURNING `+domainCols, tenantID, domain, challenge, v)); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "domain.added", domainTarget(tenantID, domain), map[string]any{"domain": domain})
	})
	return out, err
}

func (s *Store) ListDomains(ctx context.Context, sc Scope, tenantID uuid.UUID) ([]Domain, error) {
	var out []Domain
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+domainCols+` FROM tenant_domain WHERE tenant_id = $1 ORDER BY domain`,
			tenantID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
		return err
	})
	return out, err
}

func (s *Store) GetDomain(ctx context.Context, sc Scope, tenantID uuid.UUID, domain string) (Domain, error) {
	var out Domain
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = scanDomain(tx.QueryRow(ctx, `SELECT `+domainCols+` FROM tenant_domain
			WHERE tenant_id = $1 AND domain = $2`, tenantID, strings.ToLower(domain)))
		return err
	})
	return out, err
}

// The DNS record that proves a tenant holds a domain: TXT DomainChallengePrefix+<domain> =
// DomainChallengeValue+<challenge>.
const (
	DomainChallengePrefix = "_matura-challenge."
	DomainChallengeValue  = "matura-verification="
)

// DomainRecheckEvery is how often a verified domain's record is looked up again.
const DomainRecheckEvery = 30 * 24 * time.Hour

// RecordDomainCheck stores the outcome of a DNS check: verified when checkErr is empty. A domain another tenant
// verified first answers ErrConflict. A verified domain stays verified whatever a later check finds: it records when
// it was checked and what went wrong (last_error), and a change between the two is audited
// (domain.check_failed, domain.check_passed).
func (s *Store) RecordDomainCheck(ctx context.Context, sc Scope, tenantID uuid.UUID, domain, checkErr string) (Domain, error) {
	var out Domain
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		cur, err := scanDomain(tx.QueryRow(ctx, `SELECT `+domainCols+` FROM tenant_domain
			WHERE tenant_id = $1 AND domain = $2 FOR UPDATE`, tenantID, domain))
		if err != nil {
			return err
		}
		if checkErr != "" || cur.VerifiedAt != nil {
			out, err = scanDomain(tx.QueryRow(ctx, `UPDATE tenant_domain SET last_checked_at = now(), last_error = $3
				WHERE tenant_id = $1 AND domain = $2 RETURNING `+domainCols, tenantID, domain, nullable(checkErr)))
			if err != nil || cur.VerifiedAt == nil {
				return err
			}
			switch {
			case checkErr != "" && cur.LastError == nil:
				return audit(ctx, tx, tenantID, "domain.check_failed", domainTarget(tenantID, domain),
					map[string]any{"domain": domain, "error": checkErr})
			case checkErr == "" && cur.LastError != nil:
				return audit(ctx, tx, tenantID, "domain.check_passed", domainTarget(tenantID, domain),
					map[string]any{"domain": domain})
			}
			return nil
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		out, err = scanDomain(tx.QueryRow(ctx, `UPDATE tenant_domain SET verified_at = now(), last_checked_at = now(),
			last_error = NULL, version = $3 WHERE tenant_id = $1 AND domain = $2 RETURNING `+domainCols,
			tenantID, domain, v))
		if errors.Is(err, ErrConflict) {
			return errDomainConflict()
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "domain.verified", domainTarget(tenantID, domain), map[string]any{"domain": domain})
	})
	return out, err
}

// DomainsToRecheck lists up to limit verified domains of tenants that are not deleted whose record was last looked
// up more than DomainRecheckEvery ago, the oldest check first (the lifecycle worker).
func (s *Store) DomainsToRecheck(ctx context.Context, limit int) ([]Domain, error) {
	var out []Domain
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+domainColsOf("d")+` FROM tenant_domain d
			JOIN tenant t ON t.id = d.tenant_id AND t.status IN ('active', 'suspended')
			WHERE d.verified_at IS NOT NULL AND d.last_checked_at < now() - make_interval(secs => $1)
			ORDER BY d.last_checked_at LIMIT $2`, DomainRecheckEvery.Seconds(), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scanDomain(r) })
		return err
	})
	return out, err
}

func domainColsOf(alias string) string {
	cols := strings.Split(domainCols, ", ")
	for i, c := range cols {
		cols[i] = alias + "." + c
	}
	return strings.Join(cols, ", ")
}

func errDomainConflict() error {
	return fmt.Errorf("%w: another organisation has already verified this domain", ErrConflict)
}

// DeleteDomain removes a domain. A verified one decides who signs in through the identity provider, and who must
// (SSO only), so only owners remove it, and the last one stays while the connection requires single sign-on.
func (s *Store) DeleteDomain(ctx context.Context, sc Scope, tenantID uuid.UUID, domain string) error {
	domain = strings.ToLower(domain)
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// SetSSOOnly takes the same lock, so the rule is not turned on while its last domain goes
		if err := lockTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		cur, err := scanDomain(tx.QueryRow(ctx, `SELECT `+domainCols+` FROM tenant_domain
			WHERE tenant_id = $1 AND domain = $2 FOR UPDATE`, tenantID, domain))
		if err != nil {
			return err
		}
		if cur.VerifiedAt != nil {
			if err := requireOwner(ctx, tx, sc, tenantID, "remove a verified domain"); err != nil {
				return err
			}
			var last bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_sso WHERE tenant_id = $1 AND sso_only)
				AND NOT EXISTS (SELECT 1 FROM tenant_domain WHERE tenant_id = $1 AND domain <> $2
					AND verified_at IS NOT NULL)`, tenantID, domain).Scan(&last); err != nil {
				return err
			}
			if last {
				return invalid("this is the last verified domain and the connection requires single sign-on only: " +
					"turn that off first, or verify another domain")
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tenant_domain WHERE tenant_id = $1 AND domain = $2`, tenantID,
			domain); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "domain.removed", domainTarget(tenantID, domain), map[string]any{"domain": domain})
	})
}

// SSOConnection is a tenant's identity provider (TS13). Config holds the non-secret settings; the OIDC client
// secret is kept sealed in SealedSecret and never returned.
type SSOConnection struct {
	TenantID          uuid.UUID         `json:"tenant_id"`
	Alias             string            `json:"alias"`
	Protocol          string            `json:"protocol"`
	DisplayName       string            `json:"display_name"`
	Config            map[string]string `json:"config"`
	SealedSecret      []byte            `json:"-"`
	DefaultTenantRole string            `json:"default_tenant_role"`
	SSOOnly           bool              `json:"sso_only"` // domain addresses must use the identity provider
	// JITProvisioning is on when signing in through the identity provider makes the person a member, off when only
	// active members get in.
	JITProvisioning string `json:"jit_provisioning"`
	// CertificateExpiresAt is, for SAML, when the last of the identity provider's signing certificates expires.
	CertificateExpiresAt *time.Time `json:"certificate_expires_at"`
	Version              int64      `json:"version"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

const ssoCols = `tenant_id, alias, protocol, display_name, config, client_secret, default_tenant_role, sso_only,
	jit, certificate_expires_at, version, created_at, updated_at`

func scanSSO(row pgx.Row) (SSOConnection, error) {
	var c SSOConnection
	var cfg []byte
	var jit bool
	err := row.Scan(&c.TenantID, &c.Alias, &c.Protocol, &c.DisplayName, &cfg, &c.SealedSecret, &c.DefaultTenantRole,
		&c.SSOOnly, &jit, &c.CertificateExpiresAt, &c.Version, &c.CreatedAt, &c.UpdatedAt)
	if err == nil {
		err = json.Unmarshal(cfg, &c.Config)
	}
	c.JITProvisioning = onOff(jit)
	return c, mapErr(err)
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// SSOAAD is the associated data the connection's client secret is sealed with.
func SSOAAD(tenantID uuid.UUID) string { return "tenant_sso:" + tenantID.String() }

func ssoTarget(tenantID uuid.UUID) string { return "tenants/" + tenantID.String() + "/sso" }

// CreateSSO records the tenant's SSO connection; ErrConflict when it already has one.
func (s *Store) CreateSSO(ctx context.Context, sc Scope, c SSOConnection) (SSOConnection, error) {
	if c.Protocol != "oidc" && c.Protocol != "saml" {
		return SSOConnection{}, invalid("protocol must be oidc or saml")
	}
	if c.DefaultTenantRole == "" {
		c.DefaultTenantRole = "member"
	}
	if err := checkDefaultTenantRole(c.DefaultTenantRole); err != nil {
		return SSOConnection{}, err
	}
	cfg, err := json.Marshal(c.Config)
	if err != nil {
		return SSOConnection{}, err
	}
	var out SSOConnection
	err = s.tx(ctx, sc.InTenant(c.TenantID), func(tx pgx.Tx) error {
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if out, err = scanSSO(tx.QueryRow(ctx, `INSERT INTO tenant_sso (tenant_id, alias, protocol, display_name, config,
			client_secret, default_tenant_role, certificate_expires_at, version, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			RETURNING `+ssoCols, c.TenantID, c.Alias, c.Protocol, c.DisplayName, cfg, c.SealedSecret,
			c.DefaultTenantRole, c.CertificateExpiresAt, v, uuidOrNil(sc.UserID))); err != nil {
			return err
		}
		return audit(ctx, tx, c.TenantID, "sso.created", ssoTarget(c.TenantID), out)
	})
	return out, err
}

func uuidOrNil(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

func (s *Store) GetSSO(ctx context.Context, sc Scope, tenantID uuid.UUID) (SSOConnection, error) {
	var out SSOConnection
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = scanSSO(tx.QueryRow(ctx, `SELECT `+ssoCols+` FROM tenant_sso WHERE tenant_id = $1`, tenantID))
		return err
	})
	return out, err
}

func (s *Store) DeleteSSO(ctx context.Context, sc Scope, tenantID uuid.UUID) error {
	return s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before any row
			return err
		}
		c, err := scanSSO(tx.QueryRow(ctx, `DELETE FROM tenant_sso WHERE tenant_id = $1 RETURNING `+ssoCols, tenantID))
		if err != nil {
			return err
		}
		if err := dropSignInGroups(ctx, tx, tenantID); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "sso.deleted", ssoTarget(tenantID), c)
	})
}

func checkDefaultTenantRole(role string) error {
	if role == "owner" || !tenantRoles[role] {
		return invalid("default_tenant_role must be admin, billing or member")
	}
	return nil
}

// SSOSwitches are the connection's settings that need no change at Keycloak; nil leaves one as it is.
type SSOSwitches struct {
	SSOOnly *bool // addresses in the verified domains must sign in through the identity provider
	JIT     *bool // signing in through it makes the person a member
}

// SetSSOSwitches changes SSO-only and joining at sign-in on the tenant's connection. Turning SSO-only on needs a
// verified domain: it applies to the addresses in those. ifVersion, when not 0, must be the connection's version; no
// change keeps the version.
func (s *Store) SetSSOSwitches(ctx context.Context, sc Scope, tenantID uuid.UUID, in SSOSwitches, ifVersion int64) (SSOConnection, error) {
	var out SSOConnection
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, tenantID); err != nil { // as DeleteDomain
			return err
		}
		cur, err := scanSSO(tx.QueryRow(ctx, `SELECT `+ssoCols+` FROM tenant_sso WHERE tenant_id = $1 FOR UPDATE`,
			tenantID))
		if err != nil {
			return err
		}
		if ifVersion != 0 && cur.Version != ifVersion {
			return ErrVersion
		}
		only, jit := cur.SSOOnly, cur.JITProvisioning == "on"
		if in.SSOOnly != nil {
			only = *in.SSOOnly
		}
		if in.JIT != nil {
			jit = *in.JIT
		}
		if only == cur.SSOOnly && onOff(jit) == cur.JITProvisioning {
			out = cur
			return nil
		}
		if !only && cur.SSOOnly && cur.Config[GroupsClaim] != "" {
			return ErrGroupsClaimSet
		}
		if only && !cur.SSOOnly {
			var verified bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_domain WHERE tenant_id = $1
				AND verified_at IS NOT NULL)`, tenantID).Scan(&verified); err != nil {
				return err
			}
			if !verified {
				return invalid("verify an email domain first: single sign-on is required for addresses in verified domains")
			}
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if out, err = scanSSO(tx.QueryRow(ctx, `UPDATE tenant_sso SET sso_only = $2, jit = $3, version = $4,
			updated_at = now() WHERE tenant_id = $1 RETURNING `+ssoCols, tenantID, only, jit, v)); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, "sso.updated", ssoTarget(tenantID), out)
	})
	return out, err
}

// SSOUpdate is a connection's identity-provider settings after a change (PUT) or a fresh import (:refresh). The
// protocol, alias, SSO-only and joining at sign-in stay as they are.
type SSOUpdate struct {
	DisplayName          string
	Config               map[string]string
	SealedSecret         []byte // nil keeps the stored secret
	DefaultTenantRole    string // empty keeps the current one
	CertificateExpiresAt *time.Time
}

// UpdateSSO stores new identity-provider settings for the tenant's connection, recorded as action (sso.updated or
// sso.refreshed). ifVersion, when not 0, must be the connection's version. A new certificate expiry lets the owners
// be told again before it. Settings with a groups claim need single sign-on to be required (ErrSSONotRequired); without
// one, the groups people signed in with go, and the roles those gave.
func (s *Store) UpdateSSO(ctx context.Context, sc Scope, tenantID uuid.UUID, in SSOUpdate, ifVersion int64,
	action string) (SSOConnection, error) {
	if in.DefaultTenantRole != "" {
		if err := checkDefaultTenantRole(in.DefaultTenantRole); err != nil {
			return SSOConnection{}, err
		}
	}
	cfg, err := json.Marshal(in.Config)
	if err != nil {
		return SSOConnection{}, err
	}
	var out SSOConnection
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		if err := lockForCollections(ctx, tx, tenantID); err != nil { // the reconciler's lock, before any row
			return err
		}
		cur, err := scanSSO(tx.QueryRow(ctx, `SELECT `+ssoCols+` FROM tenant_sso WHERE tenant_id = $1
			AND remove_idp_at IS NULL FOR UPDATE`, tenantID))
		if err != nil {
			return err
		}
		if ifVersion != 0 && cur.Version != ifVersion {
			return ErrVersion
		}
		if in.Config[GroupsClaim] != "" && !cur.SSOOnly {
			return ErrSSONotRequired
		}
		v, err := nextVersion(ctx, tx)
		if err != nil {
			return err
		}
		if in.Config[GroupsClaim] == "" {
			if err := dropSignInGroups(ctx, tx, tenantID); err != nil {
				return err
			}
		}
		if out, err = scanSSO(tx.QueryRow(ctx, `UPDATE tenant_sso SET display_name = $2, config = $3,
				client_secret = coalesce($4, client_secret), default_tenant_role = coalesce(nullif($5, ''), default_tenant_role),
				certificate_warned_at = CASE WHEN certificate_expires_at IS NOT DISTINCT FROM $6
					THEN certificate_warned_at END,
				certificate_expires_at = $6, version = $7, updated_at = now()
			WHERE tenant_id = $1 RETURNING `+ssoCols, tenantID, in.DisplayName, cfg, in.SealedSecret,
			in.DefaultTenantRole, in.CertificateExpiresAt, v)); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, action, ssoTarget(tenantID), out)
	})
	return out, err
}

// SSOCertificateWarning is a connection whose signing certificate expires soon, for the mail to its owners.
type SSOCertificateWarning struct {
	TenantID  uuid.UUID
	Slug      string
	ExpiresAt time.Time
	// FromFile: the metadata was uploaded, so it cannot be read again
	FromFile bool
}

// WarnExpiringSSOCertificates mails the owners of each active tenant whose identity provider's signing certificate
// expires within `within` (or has expired) and who were not told yet about that expiry, once per expiry, and
// records sso.certificate_expiring. Up to 100 a call; it returns those it warned.
func (s *Store) WarnExpiringSSOCertificates(ctx context.Context, within time.Duration) ([]SSOCertificateWarning, error) {
	var due []SSOCertificateWarning
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.tenant_id, t.slug, c.certificate_expires_at,
				coalesce(c.config->>'metadata_source' = 'file', false) FROM tenant_sso c
			JOIN tenant t ON t.id = c.tenant_id AND t.status = 'active'
			WHERE c.certificate_expires_at IS NOT NULL AND c.certificate_warned_at IS NULL AND c.remove_idp_at IS NULL
				AND c.certificate_expires_at < now() + make_interval(secs => $1)
			ORDER BY c.certificate_expires_at LIMIT 100`, within.Seconds())
		if err != nil {
			return err
		}
		due, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (SSOCertificateWarning, error) {
			var w SSOCertificateWarning
			return w, r.Scan(&w.TenantID, &w.Slug, &w.ExpiresAt, &w.FromFile)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []SSOCertificateWarning
	var errs []error
	for _, w := range due {
		ctx := WithActor(ctx, Actor{Kind: "system", Email: "sso-certificate-check"})
		sent := false
		err := s.tx(ctx, Scope{Operator: true, TenantID: w.TenantID}, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE tenant_sso SET certificate_warned_at = now() WHERE tenant_id = $1
				AND certificate_expires_at = $2 AND certificate_warned_at IS NULL`, w.TenantID, w.ExpiresAt)
			if err != nil || tag.RowsAffected() == 0 { // changed meanwhile
				return err
			}
			sent = true
			day := w.ExpiresAt.UTC().Format("2 January 2006")
			todo := "Ask your identity provider's administrator to publish the new certificate in its metadata, then " +
				"have an owner or admin read the metadata again in Matura: POST /v1/tenants/" +
				w.TenantID.String() + "/sso:refresh (the single sign-on guide, \"Change the connection\").\n"
			if w.FromFile {
				todo = "Ask your identity provider's administrator for its new metadata file, then have an owner " +
					"upload it in Matura under Single sign-on (the single sign-on guide, \"Change the connection\").\n"
			}
			if err := emailOwners(ctx, tx, w.TenantID, Email{
				Subject: "Single sign-on for " + w.Slug + " stops working on " + day,
				Body: "The signing certificate of your organisation's identity provider (" + w.Slug + ") expires on " +
					day + " (UTC). After that, nobody can sign in through single sign-on.\n\n" + todo,
			}); err != nil {
				return err
			}
			return audit(ctx, tx, w.TenantID, "sso.certificate_expiring", ssoTarget(w.TenantID),
				map[string]any{"certificate_expires_at": w.ExpiresAt})
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("certificate warning for tenant %s: %w", w.TenantID, err))
			continue
		}
		if sent {
			out = append(out, w)
		}
	}
	return out, errors.Join(errs...)
}

// The ways of signing in that Keycloak asks about (SignInPolicy). SSO through a tenant's identity provider is
// checked by SSOLogin instead.
const (
	SignInPassword     = "password" // a password or passkey in the browser
	SignInSocial       = "social"   // Google, GitHub
	SignInReset        = "reset"    // forgotten password
	SignInRegistration = "registration"
	SignInDirectGrant  = "direct_grant" // the password grant
)

// SignInPolicy is what a sign-in that does not go through a tenant's identity provider must meet.
type SignInPolicy struct {
	MFARequired bool `json:"mfa_required"`
	// BreakGlass: the address must use SSO, but the user is an owner of that tenant, who keeps this way in.
	BreakGlass bool `json:"break_glass"`
}

// SignInPolicy decides a sign-in with credentials Keycloak holds, or a social account (TS13). When an active tenant
// with SSO-only has verified the address's domain, it is refused (*TokenRefusal sso_required), except for that
// tenant's active owners: they are its break-glass accounts, in the browser (password, passkey or forgotten
// password) and with a second factor. A second factor is required of them, and of members of a tenant whose policy
// requires one. Each break-glass use is audited in the tenant's log. Groups another tenant's identity provider sent for
// the person count no longer (endOtherSignInGroups). It reads across tenants (operator scope); only
// the internal API calls it. userID is zero at registration.
func (s *Store) SignInPolicy(ctx context.Context, userID uuid.UUID, email, method string) (SignInPolicy, error) {
	var out SignInPolicy
	var tenantID uuid.UUID
	var slug string
	var owner bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		if email == "" && userID != uuid.Nil {
			if err := tx.QueryRow(ctx, `SELECT coalesce(email, '') FROM app_user WHERE id = $1`, userID).
				Scan(&email); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		domain := EmailDomain(email)
		if domain == "" {
			return nil
		}
		err := tx.QueryRow(ctx, `SELECT t.id, t.slug, EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id = t.id
				AND m.user_id = $2 AND m.tenant_role = 'owner' AND m.status = 'active')
			FROM tenant_domain d
			JOIN tenant t ON t.id = d.tenant_id AND t.status = 'active'
			JOIN tenant_sso c ON c.tenant_id = d.tenant_id AND c.sso_only
			WHERE d.domain = $1 AND d.verified_at IS NOT NULL`, domain, userID).Scan(&tenantID, &slug, &owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return out, err
	}
	if tenantID != uuid.Nil {
		if !owner || (method != SignInPassword && method != SignInReset) {
			return out, refuse("sso_required", "your organisation requires single sign-on: sign in through your "+
				"organisation's identity provider")
		}
		out.BreakGlass, out.MFARequired = true, true
	}
	if userID == uuid.Nil {
		return out, nil
	}
	if err := s.endOtherSignInGroups(ctx, userID, tenantID); err != nil {
		return out, err
	}
	if !out.MFARequired {
		tenants, err := s.TenantsRequiringMFA(ctx, userID)
		if err != nil {
			return out, err
		}
		out.MFARequired = len(tenants) > 0
	}
	if out.BreakGlass {
		actor := WithActor(ctx, Actor{Kind: "user", ID: userID, Email: email})
		err = s.RecordAudit(actor, Scope{Operator: true}, tenantID, "sso.break_glass", ssoTarget(tenantID),
			map[string]any{"user_id": userID, "method": method, "tenant": slug})
	}
	return out, err
}

// Discovery is where home-realm discovery sends an address.
type Discovery struct {
	TenantSlug string
	Alias      string
}

// DiscoverSSO finds the active tenant that verified the email's domain and has an SSO connection. It reads across
// tenants (operator scope) and returns ErrNotFound otherwise.
func (s *Store) DiscoverSSO(ctx context.Context, email string) (Discovery, error) {
	domain := EmailDomain(email)
	if domain == "" {
		return Discovery{}, ErrNotFound
	}
	var out Discovery
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return mapErr(tx.QueryRow(ctx, `SELECT t.slug, c.alias FROM tenant_domain d
			JOIN tenant t ON t.id = d.tenant_id AND t.status = 'active'
			JOIN tenant_sso c ON c.tenant_id = d.tenant_id
			WHERE d.domain = $1 AND d.verified_at IS NOT NULL`, domain).Scan(&out.TenantSlug, &out.Alias))
	})
	return out, err
}

// SSOLoginResult is what a sign-in through a tenant's identity provider led to.
type SSOLoginResult struct {
	TenantID   uuid.UUID `json:"tid"`
	TenantSlug string    `json:"tenant"`
	Joined     bool      `json:"joined"` // a membership was created just now (just-in-time)
	// Groups asks for the groups the identity provider sent (SetSignInGroups); only for a sign-in with a user id
	Groups bool `json:"groups,omitempty"`
}

// SSOLogin checks a sign-in through the identity provider with this alias: the asserted email must be in a domain
// the provider's tenant verified, so a tenant's IdP can never sign in someone else's address. With a user id it then
// records the user and makes them a member with the connection's default role and each enabled app's default role
// (just-in-time). Someone whose membership is deactivated is refused, and so is someone who was removed while the
// tenant has a live SCIM token: the directory decides who belongs then, so signing in must not undo a removal.
// Refusals are *TokenRefusal.
func (s *Store) SSOLogin(ctx context.Context, alias string, user UserProfile) (SSOLoginResult, error) {
	var out SSOLoginResult
	var conn SSOConnection
	var status string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var err error
		if conn, err = scanSSO(tx.QueryRow(ctx, `SELECT `+ssoCols+` FROM tenant_sso WHERE alias = $1`, alias)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT slug, status FROM tenant WHERE id = $1`, conn.TenantID).
			Scan(&out.TenantSlug, &status)
	})
	if errors.Is(err, ErrNotFound) {
		return out, refuse("unknown_identity_provider", "this identity provider is not connected to an organisation")
	}
	if err != nil {
		return out, err
	}
	out.TenantID = conn.TenantID
	if status != "active" {
		return out, refuse("tenant_inactive", "this organisation is not available")
	}
	domain := EmailDomain(user.Email)
	var verified bool
	err = s.tx(ctx, Scope{TenantID: conn.TenantID}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_domain WHERE tenant_id = $1 AND domain = $2
			AND verified_at IS NOT NULL)`, conn.TenantID, domain).Scan(&verified)
	})
	if err != nil {
		return out, err
	}
	if domain == "" || !verified {
		return out, refuse("domain_not_verified", "this organisation's identity provider may only sign in addresses "+
			"in its verified domains")
	}
	jit := conn.JITProvisioning == "on"
	if user.ID == uuid.Nil {
		if jit {
			return out, nil
		}
		// before Keycloak makes an account: someone who is not an active member is not let in anyway
		var member bool
		if err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id = $1 AND m.status = 'active'
				AND m.user_id IN (SELECT u.id FROM app_user u WHERE lower(u.email) = lower($2)))`, conn.TenantID,
				user.Email).Scan(&member)
		}); err != nil {
			return out, err
		}
		if !member {
			return out, errNotJoinedAtSignIn
		}
		return out, nil
	}
	user.EmailVerified = true
	u, err := s.UpsertUser(ctx, user)
	if err != nil {
		return out, err
	}
	if u.Status != "active" {
		return out, refuse("user_inactive", "this account is deactivated")
	}
	ctx = WithActor(ctx, Actor{Kind: "user", ID: u.ID, Email: user.Email})
	err = s.tx(ctx, Scope{TenantID: conn.TenantID, UserID: u.ID}, func(tx pgx.Tx) error {
		cur, err := getMember(ctx, tx, conn.TenantID, u.ID, false)
		if err == nil && cur.Status == "active" { // the usual sign-in: nothing to lock
			return nil
		}
		if err != nil && err != ErrNotFound {
			return err
		}
		// a join may follow: the tenant's lock (grantOnJoin's), before the membership's row
		if err := lockTenant(ctx, tx, conn.TenantID); err != nil {
			return err
		}
		cur, err = getMember(ctx, tx, conn.TenantID, u.ID, true)
		switch {
		case err == nil && cur.Status == "active":
			return nil
		case err == nil && cur.Status == "deactivated":
			return refuse("member_deactivated", "your membership in this organisation is deactivated")
		case err != nil && err != ErrNotFound:
			return err
		case !jit:
			return errNotJoinedAtSignIn
		case err == nil && cur.Status == "removed":
			var provisioned bool
			if err := tx.QueryRow(ctx, `SELECT `+liveSCIMToken, conn.TenantID).Scan(&provisioned); err != nil {
				return err
			}
			if provisioned {
				return refuse("not_provisioned", "your organisation's directory has not assigned you")
			}
		}
		if _, err := addMember(ctx, tx, conn.TenantID, u.ID, conn.DefaultTenantRole, true); err != nil {
			var limit *LimitError
			if errors.As(err, &limit) {
				return refuse("plan_limit", "this organisation has no room for more members; ask its admin")
			}
			return err
		}
		out.Joined = true
		// the collections given to everyone who joins and the directory groups' roles; nobody chose roles here
		return grantOnJoin(ctx, tx, conn.TenantID, u.ID, Join{Source: "directory"})
	})
	if err != nil {
		return out, err
	}
	out.Groups = conn.Config[GroupsClaim] != ""
	return out, s.endOtherSignInGroups(ctx, u.ID, conn.TenantID)
}

// errNotJoinedAtSignIn refuses someone who is not an active member when the connection does not make people
// members at sign-in.
var errNotJoinedAtSignIn = refuse("not_provisioned", "your organisation has not given you access: ask its admin to "+
	"add you")

// TenantsRequiringMFA lists the slugs of the active tenants the user is an active member of whose security policy
// requires a second factor. It reads across tenants (operator scope); only the internal API calls it.
func (s *Store) TenantsRequiringMFA(ctx context.Context, userID uuid.UUID) ([]string, error) {
	var out []string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.slug FROM membership m
			JOIN tenant t ON t.id = m.tenant_id AND t.status = 'active'
			JOIN security_policy p ON p.tenant_id = m.tenant_id AND p.require_mfa
			WHERE m.user_id = $1 AND m.status = 'active' ORDER BY t.slug`, userID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if out == nil {
		out = []string{}
	}
	return out, err
}

// controlsAccount is true when tenant $1 may act on the account u: the tenant verified the domain of the account's
// verified email, or the tenant created the account (SCIM provisioning, or a temporary-password invitation). Never
// merely because the person belongs to no other organisation.
const controlsAccount = `((u.email_verified AND EXISTS (SELECT 1 FROM tenant_domain d WHERE d.tenant_id = $1
		AND d.verified_at IS NOT NULL AND d.domain = lower(split_part(u.email, '@', 2))))
	OR EXISTS (SELECT 1 FROM scim_user su WHERE su.tenant_id = $1 AND su.user_id = u.id AND su.created_account)
	OR EXISTS (SELECT 1 FROM invitation i WHERE i.tenant_id = $1 AND i.account_id = u.id
		AND i.delivery = 'temp_password'))`

// GovernsUser decides whether a tenant may act on a member's account-wide state in Keycloak (sessions, second
// factors), which affects every tenant the person belongs to: a company tenant governs an active member whose
// account it controls (see ControlsAccount). Operators always may; this check is for tenant owners and admins.
func (s *Store) GovernsUser(ctx context.Context, tenantID, userID uuid.UUID) (bool, error) {
	var governs bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM membership m JOIN tenant t ON t.id = m.tenant_id
			JOIN app_user u ON u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.user_id = $2 AND t.kind = 'company' AND m.status = 'active'
			AND `+controlsAccount+`)`, tenantID, userID).Scan(&governs)
	})
	return governs, err
}

// ControlsAccount says whether the tenant verified the domain of the account's verified email or created the
// account, whatever the membership's state; SCIM changes only such accounts.
func (s *Store) ControlsAccount(ctx context.Context, tenantID, userID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_user u WHERE u.id = $2 AND `+controlsAccount+`)`,
			tenantID, userID).Scan(&ok)
	})
	return ok, err
}
