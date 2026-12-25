// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marunsct/Platform/internal/ids"
)

// Outside MCP clients (docs/guide/mcp-clients.md): programs nobody registered, such as an AI assistant a member points
// at an app's MCP server. Keycloak knows one by the https address of the document that describes it, and accepts only
// documents from the hosts the operator lists. What one may do is what a person allowed it: some of their own
// permissions, in one app of one organisation that lets outside programs in, for 90 days at most.

// OutsideClientPrefix starts the client id of every outside client.
const OutsideClientPrefix = "https://"

// OutsideConsentDays are how long a person may let an outside client in.
var OutsideConsentDays = []int{1, 7, 30, 90}

const (
	// outsideConsentKept is how long a consent that ended is kept.
	outsideConsentKept = 30 * 24 * time.Hour
	// maxOutsideName is how much, in characters, of the name a program gives itself is kept.
	maxOutsideName = 80
	// maxOutsideOrganisations is how many organisations the consent page offers.
	maxOutsideOrganisations = 100
)

// SetMCPClientHosts names the hosts outside clients' documents may come from ("*.example.com": the domain and every
// name under it); none, the default: no outside client gets anything. Call it before the store is used.
func (s *Store) SetMCPClientHosts(hosts []string) { s.mcpClientHosts = hosts }

// outsideHost is the host an outside client's document is at, refused unless the installation lets it in.
func (s *Store) outsideHost(clientID string) (string, error) {
	if len(s.mcpClientHosts) == 0 {
		return "", refuse("outside_clients_off", "this installation does not connect outside programs")
	}
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", refuse("unknown_client", "no program uses this client id")
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range s.mcpClientHosts {
		if domain, under := strings.CutPrefix(h, "*."); host == h || (under && (host == domain || strings.HasSuffix(host, "."+domain))) {
			return host, nil
		}
	}
	return "", refuse("host_not_allowed", "programs from "+host+" are not allowed here")
}

// OutsideActor is the id an outside client acts under: the sub of its tokens' act claim, and the actor a revocation of
// them names. The same address always gives the same id.
func OutsideActor(clientID string) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(clientID))
}

// OutsideConsent is what a person allowed an outside client.
type OutsideConsent struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	TenantName  string     `json:"tenant_name"`
	ClientID    string     `json:"client_id"`
	ClientName  string     `json:"client_name"`
	ClientHost  string     `json:"client_host"` // where its document is: the one thing about it that is checked
	UserID      uuid.UUID  `json:"user_id"`
	UserName    string     `json:"user_name"`
	App         string     `json:"app"`
	AppName     string     `json:"app_name"`
	Permissions []string   `json:"permissions"`
	GrantedAt   time.Time  `json:"granted_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
	WithdrawnAt *time.Time `json:"withdrawn_at"`
	appID       uuid.UUID
}

const outsideConsentCols = `c.id, c.tenant_id, t.name, c.client_id, c.client_name, c.user_id,
	coalesce(nullif(u.display_name, ''), u.email, ''), c.app_id, a.slug, a.name, c.permissions, c.granted_at, c.expires_at,
	c.last_used_at, c.withdrawn_at`

const outsideConsentFrom = ` FROM outside_consent c JOIN tenant t ON t.id = c.tenant_id
	JOIN app_user u ON u.id = c.user_id JOIN app a ON a.id = c.app_id`

const outsideConsentLive = ` AND c.withdrawn_at IS NULL AND c.expires_at > now()`

func scanOutsideConsent(row pgx.Row) (OutsideConsent, error) {
	var c OutsideConsent
	err := row.Scan(&c.ID, &c.TenantID, &c.TenantName, &c.ClientID, &c.ClientName, &c.UserID, &c.UserName, &c.appID, &c.App,
		&c.AppName, &c.Permissions, &c.GrantedAt, &c.ExpiresAt, &c.LastUsedAt, &c.WithdrawnAt)
	if u, perr := url.Parse(c.ClientID); perr == nil {
		c.ClientHost = u.Hostname()
	}
	return c, mapErr(err)
}

func collectOutsideConsents(rows pgx.Rows, err error) ([]OutsideConsent, error) {
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (OutsideConsent, error) { return scanOutsideConsent(r) })
	return nonNilSlice(out), err
}

func auditOutsideConsent(ctx context.Context, tx pgx.Tx, action string, c OutsideConsent) error {
	return audit(ctx, tx, c.TenantID, action, "tenants/"+c.TenantID.String()+"/client-consents/"+c.ID.String(),
		map[string]any{"client": c.ClientName, "client_id": c.ClientID, "client_host": c.ClientHost, "user_id": c.UserID,
			"app": c.App, "permissions": c.Permissions, "expires_at": c.ExpiresAt})
}

// OutsideRequest is an outside client's request, in a person's sign-in.
type OutsideRequest struct {
	UserID   uuid.UUID
	ClientID string
	Resource string // what the client said it wants a token for (RFC 8707): an address of the app's auth.resources
}

// OutsideQuestion is what the sign-in must ask the person; with Consent "present" there is a live consent already.
type OutsideQuestion struct {
	Consent       string                `json:"consent"` // needed or present
	ClientHost    string                `json:"client_host"`
	App           string                `json:"app"`
	AppName       string                `json:"app_name"`
	Organisations []OutsideOrganisation `json:"organisations"`
	Days          []int                 `json:"days"`
	app           App
	live          *OutsideConsent
}

// OutsideOrganisation is an organisation the person may use the app in through an outside client, and what they may do.
type OutsideOrganisation struct {
	ID          uuid.UUID       `json:"id"`
	Name        string          `json:"name"`
	Permissions []PermissionDef `json:"permissions"`
}

// OutsideClientRequest answers the sign-in of an outside client: refused (*TokenRefusal), or what to ask. It grants
// nothing.
func (s *Store) OutsideClientRequest(ctx context.Context, req OutsideRequest) (OutsideQuestion, error) {
	var out OutsideQuestion
	err := s.tx(ctx, Scope{Operator: true, UserID: req.UserID}, func(tx pgx.Tx) (err error) {
		out, err = s.outsideQuestion(ctx, tx, req)
		return err
	})
	return out, err
}

func (s *Store) outsideQuestion(ctx context.Context, tx pgx.Tx, req OutsideRequest) (OutsideQuestion, error) {
	out := OutsideQuestion{Consent: "needed", Organisations: []OutsideOrganisation{}, Days: OutsideConsentDays}
	var err error
	if out.ClientHost, err = s.outsideHost(req.ClientID); err != nil {
		return out, err
	}
	if out.app, err = appOfResource(ctx, tx, req.Resource); err != nil {
		return out, err
	}
	out.App, out.AppName = out.app.Slug, out.app.Name
	rows, err := tx.Query(ctx, `SELECT m.tenant_id, t.name FROM membership m JOIN tenant t ON t.id = m.tenant_id
		JOIN app_user u ON u.id = m.user_id JOIN security_policy p ON p.tenant_id = t.id
		JOIN tenant_app ta ON ta.tenant_id = t.id AND ta.app_id = $2
		WHERE m.user_id = $1 AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human' AND t.status = 'active'
		AND p.outside_clients = 'on' AND ta.status = 'enabled'
		ORDER BY t.id = u.last_tenant_id DESC NULLS LAST, lower(t.name), t.id LIMIT $3`,
		req.UserID, out.app.ID, maxOutsideOrganisations)
	if err != nil {
		return out, err
	}
	orgs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (o OutsideOrganisation, err error) {
		err = r.Scan(&o.ID, &o.Name)
		return o, err
	})
	if err != nil {
		return out, err
	}
	for _, o := range orgs {
		m, err := getMember(ctx, tx, o.ID, req.UserID, false)
		if err != nil {
			return out, err
		}
		held, _, err := holderPerms(ctx, tx, out.app, m)
		if err != nil {
			return out, err
		}
		if o.Permissions, err = permissionDefs(ctx, tx, out.app.ID, held); err != nil {
			return out, err
		}
		if len(o.Permissions) > 0 {
			out.Organisations = append(out.Organisations, o)
		}
	}
	if len(out.Organisations) == 0 {
		return out, refuse("no_organisation", "none of your organisations lets outside programs use "+out.AppName+
			"; an owner can allow it in the organisation's settings")
	}
	live, err := scanOutsideConsent(tx.QueryRow(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
		WHERE c.user_id = $1 AND c.client_id = $2 AND c.app_id = $3`+outsideConsentLive, req.UserID, req.ClientID, out.app.ID))
	if err == ErrNotFound {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if slices.ContainsFunc(out.Organisations, func(o OutsideOrganisation) bool { return o.ID == live.TenantID }) {
		out.Consent, out.live = "present", &live
	}
	return out, nil
}

// appOfResource finds the one active app whose manifest names the resource (auth.resources), never by its slug or client
// id. A slash at the end makes no difference: some clients add one to an address without a path.
func appOfResource(ctx context.Context, tx pgx.Tx, resource string) (App, error) {
	bare := strings.TrimSuffix(resource, "/")
	if bare == "" {
		return App{}, refuse("resource_required", "the program did not say which app it wants to use")
	}
	rows, err := tx.Query(ctx, `SELECT `+appCols+` FROM app WHERE status = 'active'
		AND manifest->'auth'->'resources' ?| $1 LIMIT 2`, []string{bare, bare + "/"})
	if err != nil {
		return App{}, err
	}
	apps, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (App, error) { return scanApp(r) })
	if err != nil {
		return App{}, err
	}
	if len(apps) != 1 {
		return App{}, refuse("unknown_resource", "the program named an app this installation does not know")
	}
	return apps[0], nil
}

// permissionDefs lists the app's permissions that held, a member's permissions there, includes, with their descriptions.
func permissionDefs(ctx context.Context, tx pgx.Tx, appID uuid.UUID, held []string) ([]PermissionDef, error) {
	if len(held) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT name, coalesce(description, '') FROM app_permission WHERE app_id = $1
		AND ('*' = ANY($2) OR name = ANY($2)) ORDER BY name`, appID, held)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PermissionDef, error) {
		var d PermissionDef
		err := r.Scan(&d.Name, &d.Description)
		return d, err
	})
}

// NewOutsideConsent is a person's answer to an OutsideQuestion.
type NewOutsideConsent struct {
	OutsideRequest
	ClientName  string
	TenantID    uuid.UUID
	Permissions []string
	Days        int
}

// GrantOutsideConsent records the answer, after asking the question again. It replaces what the person allowed the
// program in this app before, whose tokens stop.
func (s *Store) GrantOutsideConsent(ctx context.Context, in NewOutsideConsent) (OutsideConsent, error) {
	if !slices.Contains(OutsideConsentDays, in.Days) {
		return OutsideConsent{}, invalid("days must be one of 1, 7, 30 and 90")
	}
	wanted := sortedSet(in.Permissions)
	if len(wanted) == 0 {
		return OutsideConsent{}, invalid("allow at least one permission")
	}
	name := strings.Join(strings.Fields(strings.ToValidUTF8(strings.ReplaceAll(in.ClientName, "\x00", ""), "")), " ")
	if r := []rune(name); len(r) > maxOutsideName {
		name = string(r[:maxOutsideName])
	}
	ctx = WithActor(ctx, Actor{Kind: "user", ID: in.UserID})
	var out OutsideConsent
	err := s.tx(ctx, Scope{Operator: true, UserID: in.UserID}, func(tx pgx.Tx) error {
		q, err := s.outsideQuestion(ctx, tx, in.OutsideRequest)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(q.Organisations, func(o OutsideOrganisation) bool { return o.ID == in.TenantID })
		if i < 0 {
			return refuse("no_organisation", "this organisation does not let outside programs use "+q.AppName)
		}
		for _, p := range wanted {
			if !slices.ContainsFunc(q.Organisations[i].Permissions, func(d PermissionDef) bool { return d.Name == p }) {
				return invalid("you cannot do %q in %s, so it cannot be allowed", p, q.AppName)
			}
		}
		if name == "" {
			name = q.ClientHost
		}
		old, err := collectOutsideConsents(tx.Query(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
			WHERE c.user_id = $1 AND c.client_id = $2 AND c.app_id = $3 AND c.withdrawn_at IS NULL FOR UPDATE OF c`,
			in.UserID, in.ClientID, q.app.ID))
		if err != nil {
			return err
		}
		for _, c := range old {
			if err := endOutsideConsent(ctx, tx, c, &in.UserID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM outside_consent WHERE user_id = $1
			AND (withdrawn_at < now() - make_interval(secs => $2) OR expires_at < now() - make_interval(secs => $2))`,
			in.UserID, outsideConsentKept.Seconds()); err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO outside_consent (id, tenant_id, client_id, client_name, user_id, app_id,
			permissions, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, now() + make_interval(days => $8))`,
			id, in.TenantID, in.ClientID, name, in.UserID, q.app.ID, wanted, in.Days); err != nil {
			return mapErr(err)
		}
		if out, err = scanOutsideConsent(tx.QueryRow(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+` WHERE c.id = $1`,
			id)); err != nil {
			return err
		}
		return auditOutsideConsent(ctx, tx, "outside_client.consent_granted", out)
	})
	return out, err
}

// endOutsideConsent ends a consent that was not withdrawn, and the tokens got with it. by is nil when it ends with the
// person's membership.
func endOutsideConsent(ctx context.Context, tx pgx.Tx, c OutsideConsent, by *uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE outside_consent SET withdrawn_at = now(), withdrawn_by = $2 WHERE id = $1`, c.ID,
		by); err != nil {
		return err
	}
	if !c.ExpiresAt.After(time.Now()) {
		return nil // it had ended already
	}
	if _, err := revokeTokensOf(ctx, tx, c.TenantID, c.UserID, OutsideActor(c.ClientID), "", RevokeConsentWithdrawn); err != nil {
		return err
	}
	return auditOutsideConsent(ctx, tx, "outside_client.consent_withdrawn", c)
}

// endOutsideConsentsOf ends what someone leaving the organisation allowed outside clients there, so that nothing comes
// back with a later membership.
func endOutsideConsentsOf(ctx context.Context, tx pgx.Tx, tenantID, userID uuid.UUID) error {
	all, err := collectOutsideConsents(tx.Query(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
		WHERE c.tenant_id = $1 AND c.user_id = $2 AND c.withdrawn_at IS NULL ORDER BY c.id FOR UPDATE OF c`, tenantID, userID))
	if err != nil {
		return err
	}
	for _, c := range all {
		if err := endOutsideConsent(ctx, tx, c, nil); err != nil {
			return err
		}
	}
	return nil
}

// MyOutsideConsents lists what the person allows outside clients now, in every organisation, newest first.
func (s *Store) MyOutsideConsents(ctx context.Context, userID uuid.UUID) ([]OutsideConsent, error) {
	var out []OutsideConsent
	err := s.tx(ctx, Scope{Operator: true}, func(tx pgx.Tx) (err error) {
		out, err = collectOutsideConsents(tx.Query(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
			WHERE c.user_id = $1`+outsideConsentLive+` ORDER BY c.granted_at DESC, c.id DESC`, userID))
		return err
	})
	return out, err
}

// TenantOutsideConsents lists what members allow outside clients in the organisation now, newest first, a page at a time;
// next is "" on the last page.
func (s *Store) TenantOutsideConsents(ctx context.Context, sc Scope, tenantID uuid.UUID, p Page) (out []OutsideConsent, next string, err error) {
	after, err := p.after("client-consents", "tu")
	if err != nil {
		return nil, "", err
	}
	err = s.tx(ctx, sc.InTenant(tenantID), func(tx pgx.Tx) (err error) {
		out, err = collectOutsideConsents(tx.Query(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
			WHERE c.tenant_id = $1`+outsideConsentLive+` AND ($2 OR (c.granted_at, c.id) < ($3, $4::uuid))
			ORDER BY c.granted_at DESC, c.id DESC LIMIT $5`, tenantID, after == nil, timeOr(keyAt(after, 0)),
			uuidOr(keyAt(after, 1)), p.Size()+1))
		return err
	})
	if err != nil {
		return nil, "", err
	}
	out, next = cut(out, p, "client-consents", func(c OutsideConsent) []string {
		return []string{timeKey(c.GrantedAt), c.ID.String()}
	})
	return out, next, nil
}

// WithdrawMyOutsideConsent ends the person's own consent, also in an organisation that is suspended.
func (s *Store) WithdrawMyOutsideConsent(ctx context.Context, userID, id uuid.UUID) error {
	return s.withdrawOutsideConsent(ctx, Scope{Operator: true, UserID: userID}, `c.user_id`, userID, id, userID)
}

// WithdrawOutsideConsent ends a member's consent for an owner or admin of the organisation: by.
func (s *Store) WithdrawOutsideConsent(ctx context.Context, sc Scope, tenantID, id, by uuid.UUID) error {
	return s.withdrawOutsideConsent(ctx, sc.InTenant(tenantID), `c.tenant_id`, tenantID, id, by)
}

func (s *Store) withdrawOutsideConsent(ctx context.Context, sc Scope, column string, of, id, by uuid.UUID) error {
	return s.tx(ctx, sc, func(tx pgx.Tx) error {
		c, err := scanOutsideConsent(tx.QueryRow(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
			WHERE c.id = $1 AND `+column+` = $2`+outsideConsentLive+` FOR UPDATE OF c`, id, of))
		if err != nil {
			return err
		}
		return endOutsideConsent(ctx, tx, c, &by)
	})
}

// outsideTokenContext works out the claims of a token for an outside client: the person's permissions in the app it asked
// for, cut by what they allowed it. Everything the consent rested on is asked again, at every token. It never holds a
// role: an app could read more from one.
func (s *Store) outsideTokenContext(ctx context.Context, req TokenRequest) (TokenContext, error) {
	if _, err := s.outsideHost(req.ClientID); err != nil {
		return TokenContext{}, err
	}
	u, err := s.UpsertUser(ctx, req.User)
	if err != nil {
		return TokenContext{}, err
	}
	if u.Status != "active" {
		return TokenContext{}, refuseInactive()
	}
	if u.Kind != "human" {
		return TokenContext{}, refuse("not_delegable", "an outside program can act only for a person")
	}
	var out TokenContext
	err = s.tx(ctx, Scope{Operator: true, UserID: u.ID}, func(tx pgx.Tx) error {
		var wanted *uuid.UUID
		if req.App != "" {
			app, err := appOfResource(ctx, tx, req.App)
			if err != nil {
				return err
			}
			wanted = &app.ID
		}
		found, err := collectOutsideConsents(tx.Query(ctx, `SELECT `+outsideConsentCols+outsideConsentFrom+`
			WHERE c.user_id = $1 AND c.client_id = $2 AND ($3::uuid IS NULL OR c.app_id = $3)`+outsideConsentLive+` LIMIT 2`,
			u.ID, req.ClientID, wanted))
		switch {
		case err != nil:
			return err
		case len(found) == 0:
			return refuse("consent_required", "sign in again to allow this program")
		case len(found) > 1:
			return refuse("resource_required", "the program did not say which app it wants to use")
		}
		c := found[0]
		// the organisation is known: the rest is read as the person, in it
		if err := s.setScope(ctx, tx, Scope{UserID: u.ID, TenantID: c.TenantID}); err != nil {
			return err
		}
		out, err = outsideClaims(ctx, tx, u, c, req)
		return err
	})
	return out, err
}

func outsideClaims(ctx context.Context, tx pgx.Tx, u User, c OutsideConsent, req TokenRequest) (TokenContext, error) {
	out := TokenContext{TenantRoles: []string{}, Roles: []string{}, Perms: []string{}, Kind: u.Kind}
	t, err := scanTenant(tx.QueryRow(ctx, `SELECT `+tenantCols+` FROM tenant WHERE id = $1`, c.TenantID))
	if err != nil {
		return out, err
	}
	if err := tenantRefusal(t); err != nil {
		return out, err
	}
	m, err := getMember(ctx, tx, t.ID, u.ID, false)
	if err == ErrNotFound || (err == nil && m.Status != "active") {
		return out, refuse("not_a_member", "you are not a member of this organisation")
	}
	if err != nil {
		return out, err
	}
	p, err := getPolicy(ctx, tx, t.ID)
	if err != nil {
		return out, err
	}
	if p.OutsideClients != "on" {
		return out, refuse("outside_clients_off", "this organisation does not let outside programs in")
	}
	app, err := scanApp(tx.QueryRow(ctx, `SELECT `+appCols+` FROM app a WHERE id = $1 AND status = 'active' AND EXISTS
		(SELECT 1 FROM tenant_app WHERE tenant_id = $2 AND app_id = a.id AND status = 'enabled')`, c.appID, t.ID))
	if err == ErrNotFound {
		return out, refuse("app_not_enabled", "this organisation has not enabled "+c.AppName)
	}
	if err != nil {
		return out, err
	}
	if err := checkSessionLimits(ctx, tx, t.ID, req); err != nil {
		return out, err
	}
	if err := checkSecondFactor(ctx, tx, t.ID, req); err != nil {
		return out, err
	}
	held, wid, err := holderPerms(ctx, tx, app, m)
	if err != nil {
		return out, err
	}
	var mode *string
	if err := tx.QueryRow(ctx, `SELECT mode FROM binding WHERE tenant_id = $1 AND app_id = $2 AND service = 'main'`, t.ID,
		app.ID).Scan(&mode); err != nil && mapErr(err) != ErrNotFound {
		return out, err
	}
	if mode != nil {
		out.PlaceMode = *mode
	}
	if wid != uuid.Nil {
		out.WorkspaceID = &wid
	}
	out.TenantID, out.TenantSlug, out.Audience = &t.ID, t.Slug, app.ClientID
	out.Perms = IntersectPerms(held, c.Permissions)
	out.Act = &TokenActor{Sub: OutsideActor(c.ClientID), Kind: "client", ClientID: c.ClientID}
	out.Versions = map[string]int64{"u": u.Version, "m": m.Version, "t": t.Version}
	if c.LastUsedAt == nil || time.Since(*c.LastUsedAt) >= lastTokenEvery {
		_, err = tx.Exec(ctx, `UPDATE outside_consent SET last_used_at = now() WHERE id = $1`, c.ID)
	}
	return out, err
}
