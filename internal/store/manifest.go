// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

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
	DefaultRole string          `json:"default_role"`
	OwnerRole   string          `json:"owner_role,omitempty"` // role tenant owners and admins get implicitly
	Tenancy     Tenancy         `json:"tenancy"`
	// Services are what the app needs, by name (ADR 0010, §7.9.2). The one named "main" is what tenancy describes.
	Services []Service `json:"services,omitempty"`
	// Conformance is read by matura-conformance (docs/guide/conformance.md); maturad keeps it but does not use it.
	Conformance json.RawMessage `json:"conformance,omitempty"`
	// Authorization is the app's resource permission model for OpenFGA (TS11, technical specification §18).
	Authorization *Authorization `json:"authorization,omitempty"`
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
		out = append(out, Service{Name: MainService, Kind: "postgres", Modes: t.Modes, Default: t.Default.Mode,
			Manager: t.Default.Manager, Extensions: t.Extensions})
	}
	for _, s := range m.Services {
		if s.Name != MainService && s.Kind != celeryKind {
			out = append(out, s)
		}
	}
	return out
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
	return m.normalizeStorage()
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
		return t.normalize()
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
		if s.Name == MainService {
			main = s
		}
	}
	switch {
	case main != nil:
		want := Tenancy{WorkspaceScoped: t.WorkspaceScoped, Modes: main.Modes, Managers: []string{main.Manager},
			Default: PlacementDefault{Mode: main.Default, Manager: main.Manager}, Extensions: main.Extensions}
		if declared {
			if !slices.Equal(t.Modes, want.Modes) || !slices.Equal(t.Managers, want.Managers) ||
				t.Default != want.Default || !slices.Equal(t.Extensions, want.Extensions) {
				return invalid("tenancy and the service \"main\" describe the same storage: give one of them")
			}
		}
		*t = want
	case declared:
		if err := t.normalize(); err != nil {
			return err
		}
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
