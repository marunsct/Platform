// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marunsct/Platform/internal/datamap"
	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/ids"
)

// Manifest is the part of an app manifest maturad stores and enforces (doc 06 §1, technical specification §7.2).
type Manifest struct {
	Slug        string          `json:"slug"`
	Name        string          `json:"name"`
	ClientID    string          `json:"client_id,omitempty"`
	Auth        ManifestAuth    `json:"auth"`
	Permissions []PermissionDef `json:"permissions,omitempty"` // the catalogue; derived from roles when empty
	Roles       []RoleDef       `json:"roles,omitempty"`       // starter roles, editable in Matura (ADR 0008)
	// DefaultRole is the role Matura suggests for a new member; it is not granted by itself (access only through
	// roles, docs/review/2026-11-30-portals-roles-linking.md §2.2)
	DefaultRole string `json:"default_role"`
	// OwnerRole is the role an organisation's owners hold without a grant (and its admins, until the organisation's
	// change to access only through roles: implicitRole)
	OwnerRole string  `json:"owner_role,omitempty"`
	Tenancy   Tenancy `json:"tenancy"`
	// Services are what the app needs, by name (ADR 0010, §7.9.2). The one named "main" is what tenancy describes.
	Services []Service `json:"services,omitempty"`
	// Conformance is read by matura-conformance (docs/guide/conformance.md); maturad keeps it but does not use it.
	Conformance json.RawMessage `json:"conformance,omitempty"`
	// Authorization is the app's resource permission model for OpenFGA (TS11, technical specification §18).
	Authorization *Authorization `json:"authorization,omitempty"`
	// Launch says how the portal's launcher opens the app (access features §3); an app without its url is not
	// launchable.
	Launch *Launch `json:"launch,omitempty"`
	// Data is the app data map (ADR 0012 §3): per Postgres service in the shared mode, the tables that hold an
	// organisation's rows and how each is tied to it, and who deletes them. Nil: the app has not declared it.
	Data *datamap.Data `json:"data,omitempty"`
	// Integration declares how the app joins Matura (ADR 0011). Nil: not declared; tenancy and services mean what they
	// always meant.
	Integration *Integration `json:"integration,omitempty"`
	// Events says where the app's events are delivered (webhook_url): applying makes the endpoint.
	Events *Events `json:"events,omitempty"`
}

// PublicManifest is the part of a manifest that people who are not operators read (GET /v1/apps): what the app is
// called, how it is opened, and its roles and permissions. What it says of the app's own set-up (its client, data,
// services, events, authorization model) is not in it; a new field of Manifest stays out until it is added here.
type PublicManifest struct {
	Slug        string             `json:"slug"`
	Name        string             `json:"name"`
	Permissions []PermissionDef    `json:"permissions,omitempty"`
	Roles       []RoleDef          `json:"roles,omitempty"`
	DefaultRole string             `json:"default_role"`
	OwnerRole   string             `json:"owner_role,omitempty"`
	Tenancy     PublicTenancy      `json:"tenancy"`
	Launch      *Launch            `json:"launch,omitempty"`
	Integration *PublicIntegration `json:"integration,omitempty"`
}

// PublicTenancy is the part of a manifest's tenancy in PublicManifest.
type PublicTenancy struct {
	WorkspaceScoped bool `json:"workspace_scoped"`
}

// PublicIntegration is the part of a manifest's integration in PublicManifest.
type PublicIntegration struct {
	Profile string `json:"profile"`
}

// Public is the part of the manifest for people who are not operators.
func (m Manifest) Public() PublicManifest {
	out := PublicManifest{Slug: m.Slug, Name: m.Name, Permissions: m.Permissions, Roles: m.Roles,
		DefaultRole: m.DefaultRole, OwnerRole: m.OwnerRole,
		Tenancy: PublicTenancy{WorkspaceScoped: m.Tenancy.WorkspaceScoped}, Launch: m.Launch}
	if m.Integration != nil {
		out.Integration = &PublicIntegration{Profile: m.Integration.Profile}
	}
	return out
}

// Launch is where the launcher sends a member to open the app in an organisation (contract §2.4). The tile opens
// maturad's launch address first, which records the organisation for the person's sign-in session and the app's
// client (launchchoice.go), then sends the browser to URL. What URL is decides what the app gets:
//
//   - with {tenant} or {tenant_id}: the app reads the organisation from the address and asks for it (matura_tenant);
//   - the app's "start sign-in" address (OpenID Connect's initiating login from a third party), recommended for the
//     oidc profile: every launch is a new authorisation request, and Keycloak's chooser uses the recorded
//     organisation, signed in or not;
//   - a plain page: works when the app is not signed in; an app signed in to another organisation stays there.
type Launch struct {
	// URL is absolute, on the origin of one of the app's redirect URIs, and may hold the placeholders {tenant} (the
	// organisation's address name), {tenant_id} and {workspace_id} (its default workspace; empty when none).
	URL string `json:"url,omitempty"`
	// Description is plain text, at most 140 characters.
	Description string `json:"description,omitempty"`
	// Icon is a data: URI of a PNG, SVG or WebP image in base64, at most 32 KB decoded. The portal shows it only in an
	// <img>, where an SVG runs no script.
	Icon string `json:"icon,omitempty"`
}

// Launch limits (access features §3.2).
const (
	maxLaunchURL         = 2000
	maxLaunchDescription = 140
	maxLaunchIcon        = 32 << 10
)

// launchPlaceholders are what a launch URL may hold in braces.
var launchPlaceholders = []string{"{tenant}", "{tenant_id}", "{workspace_id}"}

// iconTypes are the image types a launch icon may have.
var iconTypes = []string{"image/png", "image/svg+xml", "image/webp"}

// normalize checks the launch block against the app's redirect URIs.
func (l *Launch) normalize(redirectURIs []string) error {
	l.URL, l.Description, l.Icon = strings.TrimSpace(l.URL), strings.TrimSpace(l.Description), strings.TrimSpace(l.Icon)
	if l.URL != "" {
		if err := checkLaunchURL(l.URL, redirectURIs); err != nil {
			return err
		}
	}
	if utf8.RuneCountInString(l.Description) > maxLaunchDescription {
		return invalid("launch description must be at most %d characters", maxLaunchDescription)
	}
	if strings.ContainsFunc(l.Description, unicode.IsControl) {
		return invalid("launch description must be plain text on one line")
	}
	if l.Icon != "" {
		if err := checkLaunchIcon(l.Icon); err != nil {
			return err
		}
	}
	return nil
}

func checkLaunchURL(raw string, redirectURIs []string) error {
	if len(raw) > maxLaunchURL {
		return invalid("launch url must be at most %d characters", maxLaunchURL)
	}
	rest := raw
	for _, p := range launchPlaceholders {
		rest = strings.ReplaceAll(rest, p, "x")
	}
	if strings.ContainsAny(rest, "{}") {
		return invalid("launch url may hold only the placeholders {tenant}, {tenant_id} and {workspace_id}")
	}
	u, err := url.Parse(rest)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" {
		return invalid("launch url %q must be an absolute https URL", raw)
	}
	if u.User != nil {
		return invalid("launch url must not hold a user name or password")
	}
	if u.Fragment != "" || strings.Contains(rest, "#") {
		return invalid("launch url must not have a fragment (#…)")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopbackHost(u.Hostname()):
	default:
		return invalid("launch url %q must use https (http only for localhost)", raw)
	}
	if authority := raw[strings.Index(raw, "://")+3:]; strings.Contains(authority[:strings.IndexAny(authority+"/",
		"/?")], "{") {
		return invalid("launch url must not have a placeholder in its host: the origin is checked as it is")
	}
	origin := u.Scheme + "://" + strings.ToLower(u.Host)
	for _, r := range redirectURIs {
		ru, err := url.Parse(strings.TrimSuffix(r, "*"))
		if err == nil && ru.Host != "" && ru.Scheme+"://"+strings.ToLower(ru.Host) == origin {
			return nil
		}
	}
	return invalid("launch url must be on the origin of one of the app's redirect URIs (%s is not)", origin)
}

// loopbackHost says whether a host is this machine: the only hosts a launch url may reach over plain http.
func loopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

func checkLaunchIcon(icon string) error {
	rest, ok := strings.CutPrefix(icon, "data:")
	meta, data, found := strings.Cut(rest, ",")
	typ, isBase64 := strings.CutSuffix(meta, ";base64")
	if !ok || !found || !isBase64 || !slices.Contains(iconTypes, strings.ToLower(typ)) {
		return invalid("launch icon must be a data: URI of type image/png, image/svg+xml or image/webp, in base64")
	}
	if base64.StdEncoding.DecodedLen(len(data)) > maxLaunchIcon+3 {
		return invalid("launch icon must be at most %d KB", maxLaunchIcon>>10)
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return invalid("launch icon is not valid base64")
	}
	if len(raw) == 0 || len(raw) > maxLaunchIcon {
		return invalid("launch icon must be at most %d KB", maxLaunchIcon>>10)
	}
	return nil
}

// Warnings are what the manifest's author should know and applying does not refuse. An oidc-profile app whose launch
// url names no organisation and has no path is most likely its home page, which an app already signed in to another
// organisation shows without a new sign-in: the launch then does not change its organisation (contract §2.4).
func (m Manifest) Warnings() []string {
	var out []string
	if m.Integration != nil && m.Integration.Profile == ProfileOIDC && m.Launch != nil && m.Launch.URL != "" &&
		!m.Launch.names() {
		if u, err := url.Parse(m.Launch.URL); err == nil && strings.Trim(u.Path, "/") == "" {
			out = append(out, "launch.url "+m.Launch.URL+" looks like the app's home page: an app already signed in "+
				"to another organisation stays there when opened from the portal. For the oidc profile, use the app's "+
				"start sign-in address (such as /oauth2/authorization/matura), which signs in again at every launch")
		}
	}
	return out
}

// names says whether the launch URL names the organisation, so that the app asks for it itself.
func (l *Launch) names() bool {
	return strings.Contains(l.URL, "{tenant}") || strings.Contains(l.URL, "{tenant_id}")
}

// Expand is the launch URL for an organisation, its placeholders replaced, each value percent-encoded; empty when the
// app has no launch URL.
func (l *Launch) Expand(tenantSlug, tenantID, workspaceID string) string {
	if l == nil || l.URL == "" {
		return ""
	}
	return strings.NewReplacer("{tenant_id}", escapeLaunchValue(tenantID), "{workspace_id}",
		escapeLaunchValue(workspaceID), "{tenant}", escapeLaunchValue(tenantSlug)).Replace(l.URL)
}

// escapeLaunchValue percent-encodes everything but the characters unreserved in URIs (RFC 3986 §2.3), so that a value
// is the same in a path and in a query.
func escapeLaunchValue(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' ||
			c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Authorization holds the app's OpenFGA model: the DSL as a string or the JSON form. Normalize stores the JSON form
// of the app's own types.
type Authorization struct {
	Model json.RawMessage `json:"model"`
}

// FGAModel returns the app's own model, or false when the manifest declares none.
func (m Manifest) FGAModel() (fga.Model, bool) {
	if m.Authorization == nil {
		return fga.Model{}, false
	}
	var out fga.Model
	if err := json.Unmarshal(m.Authorization.Model, &out); err != nil || len(out.TypeDefinitions) == 0 {
		return out, false
	}
	return out, true
}

type ManifestAuth struct {
	RedirectURIs           []string `json:"redirect_uris"`
	PostLogoutRedirectURIs []string `json:"post_logout_redirect_uris,omitempty"`
	PublicClient           bool     `json:"public_client"`
	// WebOrigins are the origins whose pages may call Keycloak for this app (CORS). Unset: the origins of the redirect
	// URIs for a public client, none for a confidential one.
	WebOrigins []string `json:"web_origins,omitempty"`
	// Resources are the app's protected-resource identifiers (RFC 9728), e.g. its MCP server's URL: an agent that
	// asks Keycloak for a token with resource=<one of them> gets a token for this app (TS15).
	Resources []string `json:"resources,omitempty"`
	// Claims names the claims under which the app reads roles and permissions (P5; manifestclaims.go).
	Claims *AuthClaims `json:"claims,omitempty"`
	// BackchannelLogoutURI is where Keycloak POSTs a logout token when a person's session ends (OIDC Back-Channel
	// Logout 1.0); it is set on the app's client (P5).
	BackchannelLogoutURI string `json:"backchannel_logout_uri,omitempty"`
	// Delegation, when DelegationOrganisationAgents, lets the organisation's agents exchange a person's token for this
	// app for one in that person's name, with no audience mapper made in Keycloak (delegation.go).
	Delegation string `json:"delegation,omitempty"`
}

type PermissionDef struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type RoleDef struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Permissions []string `json:"permissions"`
}

type Tenancy struct {
	WorkspaceScoped bool             `json:"workspace_scoped"`
	Modes           []string         `json:"modes,omitempty"` // empty only for an app without the service "main"
	Managers        []string         `json:"managers,omitempty"`
	Default         PlacementDefault `json:"default,omitzero"`
	// Extensions are Postgres extensions Matura creates in the storage it provisions; each must be on the operator's
	// allow-list.
	Extensions []string `json:"extensions,omitempty"`
	// Ready says who confirms that an organisation's storage is ready: auto (Matura, when it makes the binding) or
	// app (the app, with its :ready call). Applying a manifest writes auto where that is allowed and nothing is said;
	// empty in a stored manifest (one applied before the setting existed) means app (AutoReady).
	Ready string `json:"ready,omitempty"`
}

// MainService is the name of the Postgres service that tenancy describes, whose binding is the tenant's placement.
const MainService = "main"

// Service is one thing an app needs: for each tenant that enables the app Matura makes a binding of it.
type Service struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Modes   []string `json:"modes,omitempty"`
	Default string   `json:"default,omitempty"` // a mode
	Manager string   `json:"manager,omitempty"` // platform or app
	// Extensions are the Postgres extensions of the service, as tenancy.extensions are of "main".
	Extensions []string `json:"extensions,omitempty"`
	// Ready is as tenancy.ready (postgres services only).
	Ready string `json:"ready,omitempty"`
	// Broker, Results and Database name the services a celery recipe uses (§7.9.8). A celery service is no storage of
	// its own: it has no modes or manager, and no bindings.
	Broker   string `json:"broker,omitempty"`
	Results  string `json:"results,omitempty"`
	Database string `json:"database,omitempty"`
}

// celeryKind is the kind of a service that names other services for Celery to use.
const celeryKind = "celery"

// StorageServices are the services a tenant gets a binding of: "main" first, when the app has it (tenancy), and then
// the others the manifest lists.
func (m Manifest) StorageServices() []Service {
	var out []Service
	if t := m.Tenancy; len(t.Modes) > 0 {
		out = append(out, t.mainService())
	}
	for _, s := range m.Services {
		if s.Name != MainService && s.Kind != celeryKind {
			out = append(out, s)
		}
	}
	return out
}

// mainService is the service "main" that tenancy describes. With more than one manager the app does not alone keep
// the storage, so unless the manifest says otherwise the app confirms.
func (t Tenancy) mainService() Service {
	svc := Service{Name: MainService, Kind: "postgres", Modes: t.Modes, Default: t.Default.Mode,
		Manager: t.Default.Manager, Extensions: t.Extensions, Ready: t.Ready}
	if len(t.Managers) > 1 && svc.Ready == "" {
		svc.Ready = readyApp
	}
	return svc
}

// checkReady validates the ready setting of a normalised service.
func checkReady(s Service) error {
	switch s.Ready {
	case "", readyApp:
		return nil
	case readyAuto:
		if s.Kind != "postgres" {
			return fmt.Errorf("ready: auto is for postgres services; the app confirms %s storage", s.Kind)
		}
		if !s.autoReadyAllowed() {
			return fmt.Errorf("ready: auto needs the only mode to be shared and the only manager to be app; " +
				"Matura prepares other storage and the app confirms it")
		}
		return nil
	}
	return fmt.Errorf("ready %q must be auto or app", s.Ready)
}

// Ready values of a service: who confirms that an organisation's storage is ready.
const (
	readyAuto = "auto"
	readyApp  = "app"
)

// autoReadyAllowed is whether Matura may mark the binding of the service ready itself: Postgres kept by the app in
// shared tables, where there is nothing to prepare for one organisation. Modes and manager are the normalised ones.
func (s Service) autoReadyAllowed() bool {
	return s.Kind == "postgres" && s.Manager == "app" && len(s.Modes) == 1 && s.Modes[0] == "shared"
}

// fillReady writes out the default of tenancy.ready for a manifest being applied: auto where Matura may mark the
// storage ready itself (one manager, app, and the only mode shared).
func (t *Tenancy) fillReady() {
	if t.Ready == "" && len(t.Managers) == 1 && t.mainService().autoReadyAllowed() {
		t.Ready = readyAuto
	}
}

// AutoReady is whether Matura marks the service's bindings ready when it makes them, and does not wait for the app.
// Only a manifest that says auto: applying a manifest writes auto out where that is the default (Normalize), so that
// a manifest stored before the setting existed, which says nothing, keeps the app-confirmed flow it was registered
// with until it is applied again, and the preview of that apply shows the change (review M4).
func (s Service) AutoReady() bool {
	return s.autoReadyAllowed() && s.Ready == readyAuto
}

// service returns the storage service of a name, or a zero Service.
func (m Manifest) service(name string) Service {
	for _, s := range m.StorageServices() {
		if s.Name == name {
			return s
		}
	}
	return Service{}
}

type PlacementDefault struct {
	Mode    string `json:"mode"`
	Manager string `json:"manager"`
}

var (
	serviceRE    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	roleNameRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	permissionRE = regexp.MustCompile(`^(\*|[a-z][a-z0-9_-]*(\.[a-z0-9_*-]+)*)$`)
	allModes     = []string{"shared", "schema", "database"}
	allManagers  = []string{"app", "platform"}
)

// validateRole checks a role name and that its permissions are well formed and, when catalogue is given, in it.
func validateRole(name string, perms []string, catalogue map[string]bool) error {
	if !roleNameRE.MatchString(name) {
		return invalid("role name %q must be lower-case letters, digits, '_' or '-'", name)
	}
	for _, p := range perms {
		if !permissionRE.MatchString(p) {
			return invalid("permission %q of role %q must look like resource.action", p, name)
		}
		if catalogue != nil && p != "*" && !catalogue[p] {
			return invalid("permission %q is not in the app's permissions", p)
		}
	}
	return nil
}

// Normalize fills defaults and validates. Errors are InvalidError with a message for the app developer.
func (m *Manifest) Normalize() error {
	if !ids.ValidSlug(m.Slug) {
		return invalid("slug %q must be 3-40 lower-case letters, digits or inner hyphens, and not reserved", m.Slug)
	}
	if m.Name == "" {
		m.Name = m.Slug
	}
	if m.ClientID == "" {
		m.ClientID = m.Slug
	}
	catalogue := map[string]bool{}
	for _, p := range m.Permissions {
		if p.Name == "*" || !permissionRE.MatchString(p.Name) {
			return invalid("permission %q must look like resource.action", p.Name)
		}
		if catalogue[p.Name] {
			return invalid("permission %q is listed twice", p.Name)
		}
		catalogue[p.Name] = true
	}
	derive := len(m.Permissions) == 0
	seen := map[string]bool{}
	for _, r := range m.Roles {
		if err := validateRole(r.Name, r.Permissions, nil); err != nil {
			return err
		}
		if seen[r.Name] {
			return invalid("role %q is listed twice", r.Name)
		}
		seen[r.Name] = true
		for _, p := range r.Permissions {
			switch {
			case p == "*":
			case derive && !catalogue[p]:
				catalogue[p] = true
				m.Permissions = append(m.Permissions, PermissionDef{Name: p})
			case !catalogue[p]:
				return invalid("role %q uses permission %q, which is not in the app's permissions", r.Name, p)
			}
		}
	}
	if len(m.Permissions) == 0 {
		return invalid("an app needs at least one permission its code checks")
	}
	// default and owner roles may also be roles created in Matura; ApplyApp checks those against the database
	if len(m.Roles) > 0 && m.DefaultRole != "" && !seen[m.DefaultRole] {
		return invalid("default_role %q is not one of the app's roles", m.DefaultRole)
	}
	if len(m.Roles) > 0 && m.OwnerRole != "" && !seen[m.OwnerRole] {
		return invalid("owner_role %q is not one of the app's roles", m.OwnerRole)
	}
	for _, o := range m.Auth.WebOrigins {
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Contains(o, "*") ||
			o != u.Scheme+"://"+u.Host {
			return invalid("auth web origin %q must be an origin such as https://app.example.com, without a path", o)
		}
	}
	for _, r := range m.Auth.Resources {
		u, err := url.Parse(r)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Fragment != "" {
			return invalid("auth resource %q must be an absolute http(s) URL without a fragment", r)
		}
	}
	if m.Launch != nil {
		if err := m.Launch.normalize(m.Auth.RedirectURIs); err != nil {
			return err
		}
		if *m.Launch == (Launch{}) {
			m.Launch = nil
		}
	}
	if a := m.Authorization; a != nil {
		if len(a.Model) == 0 || string(a.Model) == "null" {
			return invalid("authorization needs a model (OpenFGA DSL or JSON)")
		}
		own, err := fga.ParseModel(a.Model)
		if err != nil {
			return invalid("%s", err.Error())
		}
		a.Model, _ = json.Marshal(own)
	}
	if err := m.normalizeStorage(); err != nil {
		return err
	}
	if err := m.normalizeIntegration(); err != nil {
		return err
	}
	if err := m.normalizeAuthExtras(); err != nil {
		return err
	}
	if err := m.normalizeDelegation(); err != nil {
		return err
	}
	return m.normalizeData()
}

// normalizeData checks the data map against the services, once they are complete.
func (m *Manifest) normalizeData() error {
	if m.Data == nil {
		return nil
	}
	var services []datamap.Service
	for _, s := range m.StorageServices() {
		services = append(services, datamap.Service{Name: s.Name, Kind: s.Kind, Modes: s.Modes})
	}
	if err := m.Data.Normalize(services); err != nil {
		return invalid("%s", err.Error())
	}
	return nil
}

// normalizeStorage fills defaults and validates tenancy and services. A manifest that lists no services has "main",
// from tenancy. One that lists services has "main" when it lists it, from which tenancy is then filled (older replicas
// and the contract tables read tenancy), or when tenancy says how data is placed; it may not say both, except for
// tenancy saying again exactly what the service says, as in a stored manifest applied again.
func (m *Manifest) normalizeStorage() error {
	t := &m.Tenancy
	declared := len(t.Modes) > 0 || len(t.Managers) > 0 || t.Default != (PlacementDefault{}) || len(t.Extensions) > 0
	if len(m.Services) == 0 {
		m.Services = nil
		if err := t.normalize(); err != nil {
			return err
		}
		if err := checkReady(t.mainService()); err != nil {
			return invalid("tenancy %s", err)
		}
		if t.Ready == readyAuto && len(t.Managers) > 1 {
			return invalid("tenancy ready: auto needs the only manager to be app")
		}
		t.fillReady()
		return nil
	}
	var main *Service
	for i := range m.Services {
		s := &m.Services[i]
		if !serviceRE.MatchString(s.Name) {
			return invalid("service name %q must be a lower-case letter followed by at most 30 letters, digits or "+
				"hyphens", s.Name)
		}
		if slices.ContainsFunc(m.Services[:i], func(o Service) bool { return o.Name == s.Name }) {
			return invalid("service %q is listed twice", s.Name)
		}
		modes := allModes
		switch s.Kind {
		case "postgres":
		case "valkey":
			modes = ValkeyModes
			if s.Name == MainService {
				return invalid("service %q is the app's Postgres storage (what tenancy describes): give a %s service "+
					"another name", s.Name, s.Kind)
			}
			if len(s.Extensions) > 0 {
				return invalid("service %q: extensions belong to a postgres service", s.Name)
			}
		case celeryKind:
			if s.Name == MainService {
				return invalid("service %q is the app's Postgres storage (what tenancy describes): give a %s service "+
					"another name", s.Name, s.Kind)
			}
			if len(s.Modes) > 0 || s.Default != "" || s.Manager != "" || len(s.Extensions) > 0 {
				return invalid("service %q: a celery service has a broker, results and a database; modes, default, "+
					"manager and extensions belong to the services it names", s.Name)
			}
			continue
		default:
			return invalid("service %q: kind %q is not a kind of service (postgres, valkey, celery)", s.Name, s.Kind)
		}
		if s.Broker != "" || s.Results != "" || s.Database != "" {
			return invalid("service %q: broker, results and database belong to a celery service", s.Name)
		}
		as := Tenancy{Modes: s.Modes, Default: PlacementDefault{Mode: s.Default, Manager: s.Manager},
			Extensions: s.Extensions}
		if s.Manager != "" {
			as.Managers = []string{s.Manager}
		}
		if err := as.normalizeModes(modes); err != nil {
			return invalid("service %q: %s", s.Name, strings.TrimPrefix(err.Error(), "tenancy "))
		}
		s.Modes, s.Default, s.Manager = as.Modes, as.Default.Mode, as.Default.Manager
		if err := checkReady(*s); err != nil {
			return invalid("service %q: %s", s.Name, err)
		}
		if s.Ready == "" && s.autoReadyAllowed() {
			s.Ready = readyAuto // written out: see AutoReady
		}
		if s.Name == MainService {
			main = s
		}
	}
	switch {
	case main != nil:
		want := Tenancy{WorkspaceScoped: t.WorkspaceScoped, Modes: main.Modes, Managers: []string{main.Manager},
			Default: PlacementDefault{Mode: main.Default, Manager: main.Manager}, Extensions: main.Extensions,
			Ready: main.Ready}
		if declared {
			if !slices.Equal(t.Modes, want.Modes) || !slices.Equal(t.Managers, want.Managers) ||
				t.Default != want.Default || !slices.Equal(t.Extensions, want.Extensions) {
				return invalid("tenancy and the service \"main\" describe the same storage: give one of them")
			}
		}
		if t.Ready != "" && t.Ready != want.Ready {
			return invalid("tenancy and the service \"main\" describe the same storage: give one of them")
		}
		*t = want
	case declared:
		if err := t.normalize(); err != nil {
			return err
		}
		t.fillReady()
	}
	return m.checkRecipes()
}

// checkRecipes checks what each celery service names, once every other service is complete. The SDK takes the
// broker's and the results' login from their app binding, which exists only for a platform-managed service in the
// shared mode.
func (m Manifest) checkRecipes() error {
	for _, s := range m.Services {
		if s.Kind != celeryKind {
			continue
		}
		if s.Broker == "" {
			return invalid("service %q: a celery service names its broker, a valkey service", s.Name)
		}
		for _, use := range []struct{ field, name string }{{"broker", s.Broker}, {"results", s.Results}} {
			if use.name == "" {
				continue
			}
			named := m.service(use.name)
			switch {
			case named.Kind != "valkey":
				return invalid("service %q: %s %q is not a valkey service of the app", s.Name, use.field, use.name)
			case !slices.Contains(named.Modes, "shared"):
				return invalid("service %q: the %s %q needs the mode shared: Celery logs in with the app binding, "+
					"which only shared storage has", s.Name, use.field, use.name)
			case named.Manager != "platform":
				return invalid("service %q: the %s %q needs the manager platform: Matura holds no login of storage the "+
					"app manages", s.Name, use.field, use.name)
			}
		}
		if s.Database != "" && m.service(s.Database).Kind != "postgres" {
			return invalid("service %q: database %q is not a postgres service of the app", s.Name, s.Database)
		}
	}
	return nil
}

func (t *Tenancy) normalize() error { return t.normalizeModes(allModes) }

// normalizeModes is normalize for a service whose kind has the modes allowed.
func (t *Tenancy) normalizeModes(allowed []string) error {
	if len(t.Modes) == 0 {
		t.Modes = []string{"shared"}
	}
	if len(t.Managers) == 0 {
		t.Managers = []string{"app"}
	}
	for _, mode := range t.Modes {
		if !slices.Contains(allowed, mode) {
			return invalid("tenancy mode %q must be one of %s", mode, strings.Join(allowed, ", "))
		}
	}
	for _, mg := range t.Managers {
		if !slices.Contains(allManagers, mg) {
			return invalid("tenancy manager %q must be app or platform", mg)
		}
	}
	for i, name := range t.Extensions {
		if !ValidExtensionName(name) {
			return invalid("tenancy extension %q is not a Postgres extension name", name)
		}
		if slices.Contains(t.Extensions[:i], name) {
			return invalid("tenancy extension %q is listed twice", name)
		}
	}
	if t.Default.Mode == "" {
		t.Default.Mode = t.Modes[0]
	}
	if t.Default.Manager == "" {
		t.Default.Manager = t.Managers[0]
	}
	if !slices.Contains(t.Modes, t.Default.Mode) || !slices.Contains(t.Managers, t.Default.Manager) {
		return invalid("tenancy default must use one of the listed modes and managers")
	}
	return nil
}
