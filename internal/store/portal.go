// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// An organisation's portal: the built-in portal's branding and the organisation's own portal, registered as a
// Keycloak client bound to it (docs/review/2026-11-30-portals-roles-linking.md §1.2, §1.3, §1.5; migration 0072).

// TenantPortal is a tenant_portal row as owners and admins see it. ClientUUID, Keycloak's internal id of the client,
// never leaves maturad. Mode is external while the organisation's own portal is connected (its client enabled);
// SendMembers says whether members are sent there.
type TenantPortal struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Mode     string    `json:"mode"` // builtin, external
	// Address is the built-in portal's address: absolute in the API's answers, the path /portal/o/<slug> in the
	// tenant's export, which is made without knowing where maturad is reached
	Address        string     `json:"address"`
	Logo           *string    `json:"logo"`
	Accent         *string    `json:"accent"`
	Welcome        *string    `json:"welcome"`
	SupportURL     *string    `json:"support_url"`
	ExternalURL    *string    `json:"external_url"`
	RedirectURIs   []string   `json:"redirect_uris"`
	PostLogoutURIs []string   `json:"post_logout_redirect_uris"`
	Origins        []string   `json:"origins"`
	ClientID       *string    `json:"client_id"`
	ClientUUID     *string    `json:"-"`
	ClientKind     *string    `json:"client"` // public, confidential
	Connected      bool       `json:"connected"`
	SendMembers    bool       `json:"send_members"`
	Allowed        *bool      `json:"allowed,omitempty"` // set by the API: the installation and the plan allow it
	Version        int64      `json:"version"`
	UpdatedAt      *time.Time `json:"updated_at"`

	// Slug is the organisation's address name; PlanAllows says whether its plan lets it connect a portal of its own
	// (features.external_portal). Neither is part of the row.
	Slug       string `json:"-"`
	PlanAllows bool   `json:"-"`
}

// Portal modes.
const (
	PortalBuiltin  = "builtin"
	PortalExternal = "external"
)

// Kinds of an organisation's own portal client.
const (
	PortalPublic       = "public"       // signs in from the browser: authorisation code with PKCE, no secret
	PortalConfidential = "confidential" // signs in on its server, with a secret
)

// PortalClientPrefix starts the client id of every organisation's own portal: matura-portal-<tenant id>.
const PortalClientPrefix = "matura-portal-"

// PortalClientID is the Keycloak client id of the organisation's own portal.
func PortalClientID(tenantID uuid.UUID) string { return PortalClientPrefix + tenantID.String() }

// portalFeature is the plan's switch for an organisation's own portal (Limits.Features); absent means allowed.
const portalFeature = "external_portal"

// Limits of the branding and the addresses (the migration checks them too).
const (
	MaxPortalLogo      = 64 << 10 // decoded bytes
	MaxPortalWelcome   = 140      // characters
	MaxPortalURL       = 500      // characters, each address
	MaxPortalRedirects = 5
)

var portalLogoTypes = []string{"image/png", "image/svg+xml", "image/webp"}

// PortalPath is the built-in portal's path for an organisation, relative to maturad's public address.
func PortalPath(slug string) string { return "/portal/o/" + url.PathEscape(slug) }

// Connected says whether the organisation's own portal is connected: its client exists and is enabled.
func (p TenantPortal) connected() bool { return p.Mode == PortalExternal && p.ClientID != nil }

// --- checks -------------------------------------------------------------------------------------------------------

// CheckPortalLogo checks a logo: a data: URI of a PNG, SVG or WebP in base64, at most MaxPortalLogo decoded. It is
// shown only in an <img>, where an SVG runs no script.
func CheckPortalLogo(logo string) error {
	rest, ok := strings.CutPrefix(logo, "data:")
	meta, data, found := strings.Cut(rest, ",")
	typ, isBase64 := strings.CutSuffix(meta, ";base64")
	if !ok || !found || !isBase64 || !slices.Contains(portalLogoTypes, typ) {
		return invalid("logo must be a data: URI of type image/png, image/svg+xml or image/webp, in base64")
	}
	if base64.StdEncoding.DecodedLen(len(data)) > MaxPortalLogo+3 {
		return invalid("logo must be at most %d KB", MaxPortalLogo>>10)
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return invalid("logo is not valid base64")
	}
	if len(raw) == 0 || len(raw) > MaxPortalLogo {
		return invalid("logo must be at most %d KB", MaxPortalLogo>>10)
	}
	return nil
}

// The surfaces the portal draws the accent colour on, as relative luminance (WCAG 2): the light theme's white and the
// lightest surface of the dark theme (oklch(0.25 0.01 210), web/portal/src/styles.css).
const (
	portalLightSurface = 1.0
	portalDarkSurface  = 0.0156
	// minimum contrasts: the accent against both surfaces, and text on the accent
	portalAccentContrast = 3.0
	portalTextContrast   = 4.5
)

// CheckPortalAccent checks an accent colour: #rrggbb in lower case, with a contrast of at least 3:1 against the
// portal's light and dark surfaces, and black or white text on it at 4.5:1.
func CheckPortalAccent(accent string) error {
	if len(accent) != 7 || accent[0] != '#' || strings.Trim(accent[1:], "0123456789abcdef") != "" {
		return invalid("accent must be a colour written #rrggbb, in lower case")
	}
	l := luminance(accent)
	if contrast(l, portalLightSurface) < portalAccentContrast || contrast(l, portalDarkSurface) < portalAccentContrast {
		return invalid("accent %s has too little contrast against the portal's light or dark background (at least "+
			"3:1 against both); choose a colour of middle lightness", accent)
	}
	if contrast(l, 1) < portalTextContrast && contrast(l, 0) < portalTextContrast {
		return invalid("accent %s leaves neither black nor white text readable on it", accent)
	}
	return nil
}

// luminance is the relative luminance of #rrggbb (WCAG 2).
func luminance(hex string) float64 {
	channel := func(s string) float64 {
		var v int
		for _, c := range s {
			v = v*16 + strings.IndexRune("0123456789abcdef", c)
		}
		c := float64(v) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(hex[1:3]) + 0.7152*channel(hex[3:5]) + 0.0722*channel(hex[5:7])
}

func contrast(a, b float64) float64 { return (max(a, b) + 0.05) / (min(a, b) + 0.05) }

// CheckPortalWelcome checks the welcome line: plain text on one line, at most MaxPortalWelcome characters.
func CheckPortalWelcome(s string) error {
	if !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return invalid("welcome must be plain text on one line")
	}
	if utf8.RuneCountInString(s) > MaxPortalWelcome {
		return invalid("welcome must be at most %d characters", MaxPortalWelcome)
	}
	if strings.TrimSpace(s) == "" {
		return invalid("welcome is empty; send null to remove it")
	}
	return nil
}

// CheckPortalSupportURL checks the support link: an https: address or a mailto: one, at most MaxPortalURL characters.
func CheckPortalSupportURL(raw string) error {
	if len(raw) > MaxPortalURL || !utf8.ValidString(raw) || strings.IndexFunc(raw, unicode.IsControl) >= 0 ||
		strings.ContainsAny(raw, " <>\"'`\\") {
		return invalid("support_url must be an https: or mailto: address of at most %d characters", MaxPortalURL)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return invalid("support_url is not an address")
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" || u.User != nil || u.Opaque != "" {
			return invalid("support_url must be an https address with a host and no user name")
		}
	case "mailto":
		if u.Opaque == "" || !strings.Contains(u.Opaque, "@") {
			return invalid("support_url mailto: needs an email address")
		}
	default:
		return invalid("support_url must start with https: or mailto:")
	}
	return nil
}

// checkPortalAddress checks an address of an organisation's own portal (what: its name, for the message): absolute,
// https (http only for this machine's names), with a host, without user name, fragment or wildcard, at most
// MaxPortalURL characters. It returns the address's origin as a browser sends it.
func checkPortalAddress(what, raw string) (origin string, err error) {
	if raw == "" || len(raw) > MaxPortalURL || !utf8.ValidString(raw) || strings.IndexFunc(raw, unicode.IsControl) >= 0 ||
		strings.ContainsAny(raw, " *#\\<>\"'`") || strings.Contains(raw, "##") {
		return "", invalid("%s %q must be an absolute https address of at most %d characters, without a wildcard or "+
			"fragment", what, raw, MaxPortalURL)
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", invalid("%s %q must be an absolute https address", what, raw)
	}
	if u.User != nil {
		return "", invalid("%s %q must not hold a user name or password", what, raw)
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return "", invalid("%s %q must not have a fragment", what, raw)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopbackHost(u.Hostname()):
	default:
		return "", invalid("%s %q must use https (http only for localhost, 127.0.0.1, [::1] and names ending in "+
			".localhost)", what, raw)
	}
	host := strings.ToLower(u.Host)
	if port := u.Port(); (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		host = strings.ToLower(u.Hostname())
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	}
	return u.Scheme + "://" + host, nil
}

// PortalAddresses is the organisation's own portal as an owner registers it.
type PortalAddresses struct {
	ExternalURL    string
	RedirectURIs   []string
	PostLogoutURIs []string
	ClientKind     string
}

// Check checks the addresses and returns the origins they make, sorted: the Portal API's CORS origins and the
// client's web origins. Nothing else is accepted as an origin.
func (a PortalAddresses) Check() ([]string, error) {
	if a.ClientKind != PortalPublic && a.ClientKind != PortalConfidential {
		return nil, invalid("client must be public (the portal signs in from the browser) or confidential (from its " +
			"server)")
	}
	if len(a.RedirectURIs) < 1 || len(a.RedirectURIs) > MaxPortalRedirects {
		return nil, invalid("redirect_uris must hold 1 to %d addresses", MaxPortalRedirects)
	}
	if len(a.PostLogoutURIs) > MaxPortalRedirects {
		return nil, invalid("post_logout_redirect_uris may hold at most %d addresses", MaxPortalRedirects)
	}
	var origins []string
	o, err := checkPortalAddress("external_url", a.ExternalURL)
	if err != nil {
		return nil, err
	}
	origins = append(origins, o)
	for name, list := range map[string][]string{"redirect URI": a.RedirectURIs,
		"post-logout redirect URI": a.PostLogoutURIs} {
		seen := map[string]bool{}
		for _, raw := range list {
			if seen[raw] {
				return nil, invalid("%s %q is listed twice", name, raw)
			}
			seen[raw] = true
			o, err := checkPortalAddress(name, raw)
			if err != nil {
				return nil, err
			}
			origins = append(origins, o)
		}
	}
	slices.Sort(origins)
	return slices.Compact(origins), nil
}

// --- reading ------------------------------------------------------------------------------------------------------

const tenantPortalCols = `p.tenant_id, p.mode, p.logo, p.accent, p.welcome, p.support_url, p.external_url,
	p.redirect_uris, p.post_logout_uris, p.origins, p.client_id, p.client_uuid, p.client_kind, p.send_members,
	p.version, p.updated_at`

func scanTenantPortal(row pgx.Row) (TenantPortal, error) {
	var p TenantPortal
	var updated time.Time
	err := row.Scan(&p.TenantID, &p.Mode, &p.Logo, &p.Accent, &p.Welcome, &p.SupportURL, &p.ExternalURL,
		&p.RedirectURIs, &p.PostLogoutURIs, &p.Origins, &p.ClientID, &p.ClientUUID, &p.ClientKind, &p.SendMembers,
		&p.Version, &updated)
	if err != nil {
		return p, mapErr(err)
	}
	p.UpdatedAt = &updated
	p.Connected = p.connected()
	return p, nil
}

// getTenantPortal reads the tenant's portal, the built-in one without branding when it never changed anything, with
// its slug and whether its plan allows a portal of its own. lock holds the row (when there is one) until commit.
func getTenantPortal(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, lock bool) (TenantPortal, error) {
	var slug string
	if err := tx.QueryRow(ctx, `SELECT slug FROM tenant WHERE id = $1`, tenantID).Scan(&slug); err != nil {
		return TenantPortal{}, mapErr(err)
	}
	q := `SELECT ` + tenantPortalCols + ` FROM tenant_portal p WHERE p.tenant_id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	p, err := scanTenantPortal(tx.QueryRow(ctx, q, tenantID))
	switch {
	case errors.Is(err, ErrNotFound):
		p = TenantPortal{TenantID: tenantID, Mode: PortalBuiltin}
	case err != nil:
		return p, err
	}
	p.RedirectURIs, p.PostLogoutURIs, p.Origins = nonNilSlice(p.RedirectURIs), nonNilSlice(p.PostLogoutURIs),
		nonNilSlice(p.Origins)
	p.Slug, p.Address = slug, PortalPath(slug)
	if p.PlanAllows, err = portalPlanAllows(ctx, tx, tenantID); err != nil {
		return p, err
	}
	return p, nil
}

// portalPlanAllows says whether the tenant's plan lets it connect a portal of its own: unless its features turn
// external_portal off.
func portalPlanAllows(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (bool, error) {
	l, err := effectiveLimits(ctx, tx, tenantID)
	if err != nil {
		return false, err
	}
	on, listed := l.Features[portalFeature]
	return !listed || on, nil
}

// GetTenantPortal returns the tenant's portal settings; Address is the built-in portal's path.
func (s *Store) GetTenantPortal(ctx context.Context, sc Scope, tenantID uuid.UUID) (TenantPortal, error) {
	var out TenantPortal
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		var err error
		out, err = getTenantPortal(ctx, tx, tenantID, false)
		return err
	})
	return out, err
}

// exportTenantPortal is the tenant's portal settings for its export, nil when it never changed them, without the
// client's internal id.
func exportTenantPortal(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (*TenantPortal, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_portal WHERE tenant_id = $1)`, tenantID).
		Scan(&exists); err != nil || !exists {
		return nil, err
	}
	p, err := getTenantPortal(ctx, tx, tenantID, false)
	if err != nil {
		return nil, err
	}
	p.ClientUUID = nil
	return &p, nil
}

// PortalOrganisation finds an organisation by its address name or id for the Portal API, in operator scope: the
// caller decides who may see it. Deleted organisations are not found.
func (s *Store) PortalOrganisation(ctx context.Context, org string) (Tenant, error) {
	var out Tenant
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		q := `SELECT ` + tenantCols + ` FROM tenant WHERE status <> 'deleted' AND `
		var arg any = org
		if id, err := uuid.Parse(org); err == nil && len(org) == 36 {
			q, arg = q+`id = $1`, id
		} else {
			q += `slug = $1`
		}
		var err error
		out, err = scanTenant(tx.QueryRow(ctx, q, arg))
		return err
	})
	return out, err
}

// PortalClient is what the Portal API needs to know of a token issued to an organisation's own portal client.
type PortalClient struct {
	TenantID     uuid.UUID
	Slug         string
	TenantStatus string
	ClientID     string
	Origins      []string
	Connected    bool // the portal is connected (mode external)
	PlanAllows   bool
}

// PortalOfClient finds the organisation's own portal a Keycloak client id belongs to, in operator scope (the client
// id comes from a verified token). ErrNotFound when no portal has it.
func (s *Store) PortalOfClient(ctx context.Context, clientID string) (PortalClient, error) {
	var out PortalClient
	if !strings.HasPrefix(clientID, PortalClientPrefix) {
		return out, ErrNotFound
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		var mode string
		err := tx.QueryRow(ctx, `SELECT p.tenant_id, t.slug, t.status, p.client_id, p.origins, p.mode
			FROM tenant_portal p JOIN tenant t ON t.id = p.tenant_id WHERE p.client_id = $1`, clientID).
			Scan(&out.TenantID, &out.Slug, &out.TenantStatus, &out.ClientID, &out.Origins, &mode)
		if err != nil {
			return mapErr(err)
		}
		out.Connected = mode == PortalExternal
		out.PlanAllows, err = portalPlanAllows(ctx, tx, out.TenantID)
		return err
	})
	return out, err
}

// PortalOrigins lists the origins of every connected portal of an active organisation whose plan allows it: the
// origins the Portal API answers a CORS preflight for. It reads across tenants (operator scope).
func (s *Store) PortalOrigins(ctx context.Context) ([]string, error) {
	var out []string
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT p.tenant_id, p.origins FROM tenant_portal p JOIN tenant t ON t.id = p.tenant_id
			WHERE p.mode = 'external' AND t.status = 'active' AND cardinality(p.origins) > 0`)
		if err != nil {
			return err
		}
		type row struct {
			tenant  uuid.UUID
			origins []string
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			return x, r.Scan(&x.tenant, &x.origins)
		})
		if err != nil {
			return err
		}
		for _, x := range list {
			ok, err := portalPlanAllows(ctx, tx, x.tenant)
			if err != nil {
				return err
			}
			if ok {
				out = append(out, x.origins...)
			}
		}
		return nil
	})
	slices.Sort(out)
	return slices.Compact(out), err
}

// PortalPlace is where an organisation's members land: its own portal (mode external, url its address) once it is
// connected and its owner sent members there, else Matura's portal for it.
type PortalPlace struct {
	Mode string `json:"mode"`
	URL  string `json:"url"`
}

// ExternalPortalPlaces returns, of the given tenants, the address of each whose members are sent to its own portal:
// connected, send_members on, active and allowed by its plan. It reads across tenants (operator scope); the caller
// passes only tenants the person may see.
func (s *Store) ExternalPortalPlaces(ctx context.Context, tenantIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(tenantIDs) == 0 {
		return out, nil
	}
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT p.tenant_id, p.external_url FROM tenant_portal p
			WHERE p.tenant_id = ANY($1) AND p.mode = 'external' AND p.send_members AND p.external_url IS NOT NULL`,
			tenantIDs)
		if err != nil {
			return err
		}
		found := map[uuid.UUID]string{}
		for rows.Next() {
			var id uuid.UUID
			var u string
			if err := rows.Scan(&id, &u); err != nil {
				rows.Close()
				return err
			}
			found[id] = u
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for id, u := range found {
			ok, err := portalPlanAllows(ctx, tx, id)
			if err != nil {
				return err
			}
			if ok {
				out[id] = u
			}
		}
		return nil
	})
	return out, err
}

// --- changing -----------------------------------------------------------------------------------------------------

// PortalAudit is an audit record a change of the portal makes, in the organisation's log (and, for an operator, the
// installation's). The client's secret is never in one.
type PortalAudit struct {
	Action string // e.g. tenant.portal.updated
	Data   map[string]any
}

// PortalChange is what WithTenantPortal's keep decides: the portal as it should be stored (nil: unchanged) and what to
// record.
type PortalChange struct {
	Next  *TenantPortal
	Audit []PortalAudit
}

// externalPortalsOff holds, per Store, whether the installation turned organisations' own portals off
// (MATURA_EXTERNAL_PORTALS=off): their tokens are then refused when issued.
var externalPortalsOff sync.Map // *Store -> bool

// SetExternalPortals says whether organisations may use a portal of their own (default on). Off, Keycloak issues no
// token to an organisation's portal client.
func (s *Store) SetExternalPortals(on bool) { externalPortalsOff.Store(s, !on) }

func (s *Store) externalPortalsAllowed() bool {
	off, _ := externalPortalsOff.Load(s)
	return off != true
}

// WithTenantPortal changes the tenant's portal while no one else, on any replica, changes it, so that what maturad
// does in Keycloak and what it stores follow one another. keep gets the portal as stored now (ErrVersion first when
// ifVersion is no longer its version: VersionChanged) and whether the caller is an owner (or an operator); it may call Keycloak,
// and returns what to store and record, or an error that leaves everything as it was. sc acts in the tenant (or as
// an operator).
func (s *Store) WithTenantPortal(ctx context.Context, sc Scope, tenantID uuid.UUID, ifVersion int64,
	keep func(cur TenantPortal, owner bool) (PortalChange, error)) (TenantPortal, error) {
	// what was done in Keycloak is recorded even when the caller has gone away meanwhile
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	ctx = LongWork(ctx)
	var out TenantPortal
	err := s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) error {
		// whoever holds the lock keeps it while Keycloak answers, longer than the lock timeout allows: the wait ends
		// with ctx instead
		if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', '0', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7351041, hashtext($1))`, tenantID.String()); err != nil {
			return err
		}
		if err := s.setLimits(ctx, tx); err != nil {
			return err
		}
		cur, err := getTenantPortal(ctx, tx, tenantID, true)
		if err != nil {
			return err
		}
		if VersionChanged(ifVersion, cur.Version) {
			return ErrVersion
		}
		owner := requireOwner(ctx, tx, sc, tenantID, "") == nil
		change, err := keep(cur, owner)
		if err != nil {
			return err
		}
		out = cur
		if change.Next != nil {
			if out, err = putTenantPortal(ctx, tx, *change.Next); err != nil {
				return err
			}
		}
		for _, a := range change.Audit {
			if err := audit(ctx, tx, tenantID, a.Action, "tenants/"+tenantID.String()+"/portal", a.Data); err != nil {
				return err
			}
			if err := auditOperator(ctx, tx, sc, tenantID, a.Action, a.Data); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// putTenantPortal stores p with a new version.
func putTenantPortal(ctx context.Context, tx pgx.Tx, p TenantPortal) (TenantPortal, error) {
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return p, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO tenant_portal AS p (tenant_id, mode, logo, accent, welcome, support_url,
			external_url, redirect_uris, post_logout_uris, origins, client_id, client_uuid, client_kind, send_members,
			version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (tenant_id) DO UPDATE SET mode = EXCLUDED.mode, logo = EXCLUDED.logo, accent = EXCLUDED.accent,
			welcome = EXCLUDED.welcome, support_url = EXCLUDED.support_url, external_url = EXCLUDED.external_url,
			redirect_uris = EXCLUDED.redirect_uris, post_logout_uris = EXCLUDED.post_logout_uris,
			origins = EXCLUDED.origins, client_id = EXCLUDED.client_id, client_uuid = EXCLUDED.client_uuid,
			client_kind = EXCLUDED.client_kind, send_members = EXCLUDED.send_members, version = EXCLUDED.version,
			updated_at = now()`,
		p.TenantID, p.Mode, p.Logo, p.Accent, p.Welcome, p.SupportURL, p.ExternalURL, nonNilSlice(p.RedirectURIs),
		nonNilSlice(p.PostLogoutURIs), nonNilSlice(p.Origins), p.ClientID, p.ClientUUID, p.ClientKind, p.SendMembers,
		v); err != nil {
		return p, mapErr(err)
	}
	return getTenantPortal(ctx, tx, p.TenantID, false)
}

// --- deleted organisations ----------------------------------------------------------------------------------------

// PortalRemoval is the portal of a deleted organisation, whose client is to be removed from Keycloak.
type PortalRemoval struct {
	TenantID   uuid.UUID
	ClientUUID string // empty: it never had a client
}

// PortalsToRemove lists the portals of deleted organisations, up to 100.
func (s *Store) PortalsToRemove(ctx context.Context) ([]PortalRemoval, error) {
	var out []PortalRemoval
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT p.tenant_id, coalesce(p.client_uuid, '') FROM tenant_portal p
			JOIN tenant t ON t.id = p.tenant_id WHERE t.status = 'deleted' ORDER BY p.updated_at LIMIT 100`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PortalRemoval, error) {
			var x PortalRemoval
			return x, r.Scan(&x.TenantID, &x.ClientUUID)
		})
		return err
	})
	return out, err
}

// PortalRemoved deletes a deleted organisation's portal once its client is gone from Keycloak, recording it.
func (s *Store) PortalRemoved(ctx context.Context, tenantID uuid.UUID) error {
	return s.tx(ctx, Scope{Operator: true, TenantID: tenantID}, func(tx pgx.Tx) error {
		var clientID *string
		err := tx.QueryRow(ctx, `DELETE FROM tenant_portal p USING tenant t WHERE p.tenant_id = $1
			AND t.id = p.tenant_id AND t.status = 'deleted' RETURNING p.client_id`, tenantID).Scan(&clientID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || clientID == nil {
			return err
		}
		return audit(ctx, tx, tenantID, "tenant.portal.external.removed", "tenants/"+tenantID.String()+"/portal",
			map[string]any{"client_id": *clientID})
	})
}
