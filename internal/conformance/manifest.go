// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Manifest is the part of an app manifest the checker uses.
type Manifest struct {
	Slug        string `json:"slug"`
	ClientID    string `json:"client_id,omitempty"`
	Permissions []struct {
		Name string `json:"name"`
	} `json:"permissions,omitempty"`
	Roles []struct {
		Name        string   `json:"name"`
		Permissions []string `json:"permissions"`
	} `json:"roles,omitempty"`
	DefaultRole string       `json:"default_role,omitempty"`
	OwnerRole   string       `json:"owner_role,omitempty"`
	Conformance *Conformance `json:"conformance,omitempty"`
	Services    []struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"services,omitempty"`
	// Integration is the profile the app declares (ADR 0011). The kit reports it and tests nothing differently for it.
	Integration *struct {
		Profile string `json:"profile"`
	} `json:"integration,omitempty"`

	// Hash identifies the manifest the kit was given: sha256: and the hex digest of its JSON with sorted keys and no
	// white space (YAML is read as JSON first). Set by ParseManifest.
	Hash string `json:"-"`
	// RegisteredHash is the hash, in the same form, of the file after maturad's own reading of it (the store's
	// Manifest, normalised): what Matura compares with its own hash of the stored manifest. Empty when the file is not
	// a whole manifest maturad would accept; the kit still runs.
	RegisteredHash string `json:"-"`
}

// Profile is the integration profile the manifest declares; "" when it declares none.
func (m *Manifest) Profile() string {
	if m == nil || m.Integration == nil {
		return ""
	}
	return m.Integration.Profile
}

// Conformance is the manifest's conformance section.
type Conformance struct {
	WebhookPath string     `json:"webhook_path,omitempty"`
	Resources   []Resource `json:"resources"`
	Cache       *Cache     `json:"cache,omitempty"`
	Tasks       *Tasks     `json:"tasks,omitempty"`
	// EnforcesMembership says that a person who is removed from a tenant is refused at once, although their token has not
	// expired (the app reads matura_membership, say). The checker then tests it.
	EnforcesMembership bool `json:"enforces_membership,omitempty"`
	// EnforcesSuspension says that the app refuses a suspended organisation's members although their tokens have not
	// expired, once it has answered the signed matura.tenant.suspended event. The checker then tests it.
	EnforcesSuspension bool `json:"enforces_suspension,omitempty"`
	// EnforcesRevocation says that the app refuses a token a signed matura.revocation.created event covers within
	// RevocationBoundSeconds of answering the event.
	EnforcesRevocation bool `json:"enforces_revocation,omitempty"`
	// RevocationBoundSeconds is how long after the event a revoked token may still be accepted (a poll interval, say).
	// Default DefaultRevocationBound, at most MaxRevocationBound.
	RevocationBoundSeconds int `json:"revocation_bound_seconds,omitempty"`
}

// The bound of a revocation (conformance.revocation_bound_seconds) when the manifest gives none, and its ceiling: the
// longest a token lives (contract §2.2).
const (
	DefaultRevocationBound = 10
	MaxRevocationBound     = 300
)

// Cache is how the checker has the app write to and read from a cache (level 3).
type Cache struct {
	Service string   `json:"service"` // a valkey service of the manifest
	Write   Endpoint `json:"write"`   // stores something carrying {{marker}} under the same name for every tenant
	Read    Endpoint `json:"read"`    // answers what is stored under that name
}

// Tasks is how the checker has the app queue work (level 3).
type Tasks struct {
	Service  string   `json:"service"`            // the broker: a valkey service of the manifest
	Keyspace string   `json:"keyspace,omitempty"` // what Celery's keys are called in it; default celery
	Start    Endpoint `json:"start"`              // queues a task that makes a record carrying {{marker}}
	List     Endpoint `json:"list"`               // lists the records tasks made
}

// Resource is one kind of tenant-owned record the app exposes through its API.
type Resource struct {
	Name   string    `json:"name"`
	Create Endpoint  `json:"create"`
	List   Endpoint  `json:"list"`
	Read   *Endpoint `json:"read,omitempty"`
	Update *Endpoint `json:"update,omitempty"` // changes the record {id}; must carry {{marker}}
	Delete *Endpoint `json:"delete,omitempty"` // deletes the record {id}
	// Parent names another resource this one lives in (workflows inside projects). The checker makes a parent record for
	// each organisation first and puts its id where {parent_id} (and {<parent name>_id}) stands in this resource's
	// endpoints, path or body. A parent's own parent is reached the same way, by its name.
	Parent string `json:"parent,omitempty"`
	// Search finds records by {{marker}} (in its path or body, a query string say); the answer must show matching records.
	Search *Endpoint `json:"search,omitempty"`
	// Export answers with the organisation's records in its response (not as a later download); {id} is optional.
	Export *Endpoint `json:"export,omitempty"`
}

// Endpoint is one call of the app's API. Body is sent as JSON with {{marker}} replaced.
type Endpoint struct {
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	Body       json.RawMessage `json:"body,omitempty"`
	Permission string          `json:"permission,omitempty"`
}

// LoadManifest reads a manifest file (JSON, or YAML by extension) and validates its conformance section.
func LoadManifest(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".yaml" || ext == ".yml" {
		var v any
		if err := yaml.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", path, err)
		}
		if raw, err = json.Marshal(v); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", path, err)
		}
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return nil, fmt.Errorf("manifest %s: %w", path, err)
	}
	return m, nil
}

// ParseManifest decodes a JSON manifest, fills defaults and validates its conformance section.
func ParseManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	var canon any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&canon); err != nil {
		return nil, err
	}
	compact, err := json.Marshal(canon)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(compact)
	m.Hash = "sha256:" + hex.EncodeToString(sum[:])
	m.RegisteredHash = registeredHash(raw)
	if m.Slug == "" {
		return nil, errors.New("slug is missing")
	}
	if m.Conformance == nil || len(m.Conformance.Resources) == 0 {
		return nil, errors.New(`conformance.resources is missing: list at least one resource with create and list endpoints`)
	}
	if p := m.Conformance.WebhookPath; p != "" && !strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("conformance.webhook_path %q must start with /", p)
	}
	for i := range m.Conformance.Resources {
		r := &m.Conformance.Resources[i]
		if r.Name == "" {
			r.Name = fmt.Sprintf("resource%d", i+1)
		}
		if err := r.Create.fill("POST"); err != nil {
			return nil, fmt.Errorf("conformance resource %q create: %w", r.Name, err)
		}
		if err := r.List.fill("GET"); err != nil {
			return nil, fmt.Errorf("conformance resource %q list: %w", r.Name, err)
		}
		for _, byID := range []struct {
			key, method string
			ep          *Endpoint
		}{{"read", "GET", r.Read}, {"update", "PATCH", r.Update}, {"delete", "DELETE", r.Delete}} {
			if byID.ep == nil {
				continue
			}
			if err := byID.ep.fill(byID.method); err != nil {
				return nil, fmt.Errorf("conformance resource %q %s: %w", r.Name, byID.key, err)
			}
			if !strings.Contains(byID.ep.Path, "{id}") {
				return nil, fmt.Errorf("conformance resource %q %s: path %q has no {id}", r.Name, byID.key, byID.ep.Path)
			}
		}
		for _, extra := range []struct {
			key string
			ep  *Endpoint
		}{{"search", r.Search}, {"export", r.Export}} {
			if extra.ep == nil {
				continue
			}
			if err := extra.ep.fill("GET"); err != nil {
				return nil, fmt.Errorf("conformance resource %q %s: %w", r.Name, extra.key, err)
			}
		}
		if sr := r.Search; sr != nil && !strings.Contains(sr.Path+string(sr.Body), "{{marker}}") {
			return nil, fmt.Errorf("conformance resource %q search: put {{marker}} in its path or body, the text it looks for",
				r.Name)
		}
		// without a marker of its own, what another tenant's update changed could not be seen
		if u := r.Update; u != nil && !strings.Contains(u.Path+string(u.Body), "{{marker}}") {
			return nil, fmt.Errorf("conformance resource %q update: put {{marker}} in its body or path, in the field the "+
				"record is created with", r.Name)
		}
	}
	if err := m.Conformance.validateParents(); err != nil {
		return nil, err
	}
	conf := m.Conformance
	for flag, on := range map[string]bool{"enforces_membership": conf.EnforcesMembership,
		"enforces_suspension": conf.EnforcesSuspension, "enforces_revocation": conf.EnforcesRevocation} {
		if on && conf.WebhookPath == "" {
			return nil, fmt.Errorf("conformance.%s needs a webhook_path: it is sent as an event", flag)
		}
	}
	if b := conf.RevocationBoundSeconds; b < 0 || b > MaxRevocationBound {
		return nil, fmt.Errorf("conformance.revocation_bound_seconds must be between 1 and %d", MaxRevocationBound)
	}
	if conf.RevocationBoundSeconds == 0 {
		conf.RevocationBoundSeconds = DefaultRevocationBound
	}
	valkey := func(section, name string) error {
		for _, s := range m.Services {
			if s.Name == name && s.Kind == "valkey" {
				return nil
			}
		}
		return fmt.Errorf("conformance %s: service %q is not a valkey service of the manifest", section, name)
	}
	if c := m.Conformance.Cache; c != nil {
		if err := valkey("cache", c.Service); err != nil {
			return nil, err
		}
		if err := errors.Join(c.Write.fill("POST"), c.Read.fill("GET")); err != nil {
			return nil, fmt.Errorf("conformance cache: %w", err)
		}
	}
	if t := m.Conformance.Tasks; t != nil {
		if err := valkey("tasks", t.Service); err != nil {
			return nil, err
		}
		if err := errors.Join(t.Start.fill("POST"), t.List.fill("GET")); err != nil {
			return nil, fmt.Errorf("conformance tasks: %w", err)
		}
		if t.Keyspace == "" {
			t.Keyspace = "celery"
		}
	}
	return &m, nil
}

// placeholder is {name} with a name of letters, digits and underscores ({{marker}} is taken out first).
var placeholder = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// Resource returns the resource called name.
func (c *Conformance) Resource(name string) (Resource, bool) {
	for _, r := range c.Resources {
		if r.Name == name {
			return r, true
		}
	}
	return Resource{}, false
}

// Ancestors are the names of r's parent, its parent's parent and so on, nearest first.
func (c *Conformance) Ancestors(r Resource) []string {
	var out []string
	for p, ok := c.Resource(r.Parent); ok && !slices.Contains(out, p.Name); p, ok = c.Resource(p.Parent) {
		out = append(out, p.Name)
	}
	return out
}

// validateParents checks that names are unique, parents exist and do not loop, and that an endpoint names only
// placeholders it can fill: {id} (read, update, delete, search, export), {parent_id} and {<ancestor>_id}.
func (c *Conformance) validateParents() error {
	seen := map[string]bool{}
	for _, r := range c.Resources {
		if seen[r.Name] {
			return fmt.Errorf("conformance resource %q is listed twice", r.Name)
		}
		seen[r.Name] = true
	}
	for _, r := range c.Resources {
		allowed := map[string]bool{"id": true}
		if r.Parent != "" {
			if r.Parent == r.Name {
				return fmt.Errorf("conformance resource %q is its own parent", r.Name)
			}
			if _, ok := c.Resource(r.Parent); !ok {
				return fmt.Errorf("conformance resource %q: parent %q is not a resource of this section", r.Name, r.Parent)
			}
			anc := c.Ancestors(r)
			if slices.Contains(anc, r.Name) {
				return fmt.Errorf("conformance resource %q: its parents loop", r.Name)
			}
			allowed["parent_id"] = true
			for _, a := range anc {
				allowed[a+"_id"] = true
			}
		}
		for key, e := range map[string]*Endpoint{"create": &r.Create, "list": &r.List, "read": r.Read, "update": r.Update,
			"delete": r.Delete, "search": r.Search, "export": r.Export} {
			if e == nil {
				continue
			}
			text := strings.ReplaceAll(e.Path+" "+string(e.Body), "{{marker}}", "")
			for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
				if !allowed[m[1]] {
					return fmt.Errorf("conformance resource %q %s: {%s} cannot be filled: use {parent_id} or {<parent name>_id} "+
						"after naming a parent", r.Name, key, m[1])
				}
			}
			if (key == "create" || key == "list") && strings.Contains(text, "{id}") {
				return fmt.Errorf("conformance resource %q %s: {id} is only for endpoints of one record", r.Name, key)
			}
		}
	}
	return nil
}

func (e *Endpoint) fill(method string) error {
	if e.Path == "" || !strings.HasPrefix(e.Path, "/") {
		return fmt.Errorf("path %q must start with /", e.Path)
	}
	if e.Method == "" {
		e.Method = method
	}
	e.Method = strings.ToUpper(e.Method)
	if len(e.Body) > 0 && string(e.Body) == "null" {
		e.Body = nil
	}
	return nil
}

// Audience is the token audience the app expects: its client id, which defaults to its slug.
func (m *Manifest) Audience() string {
	if m.ClientID != "" {
		return m.ClientID
	}
	return m.Slug
}

// AllPermissions is every concrete permission the manifest names (catalogue, roles and conformance endpoints),
// sorted, without "*". A token carrying them can do everything the checker asks.
func (m *Manifest) AllPermissions() []string {
	set := map[string]bool{}
	for _, p := range m.Permissions {
		set[p.Name] = true
	}
	for _, r := range m.Roles {
		for _, p := range r.Permissions {
			set[p] = true
		}
	}
	if m.Conformance != nil {
		if c := m.Conformance.Cache; c != nil {
			set[c.Write.Permission], set[c.Read.Permission] = true, true
		}
		if t := m.Conformance.Tasks; t != nil {
			set[t.Start.Permission], set[t.List.Permission] = true, true
		}
		for _, r := range m.Conformance.Resources {
			set[r.Create.Permission] = true
			set[r.List.Permission] = true
			for _, e := range []*Endpoint{r.Read, r.Update, r.Delete, r.Search, r.Export} {
				if e != nil {
					set[e.Permission] = true
				}
			}
		}
	}
	delete(set, "")
	delete(set, "*")
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// role is the app role the test users are granted.
func (m *Manifest) role() string {
	switch {
	case m.OwnerRole != "":
		return m.OwnerRole
	case m.DefaultRole != "":
		return m.DefaultRole
	case len(m.Roles) > 0:
		return m.Roles[0].Name
	}
	return "member"
}
