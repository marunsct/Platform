// SPDX-License-Identifier: Apache-2.0

// Package catalogue says what the in-product assistant may do with each operation of maturad's API
// (docs/review/2026-11-29-assistant.md §5.2). It joins catalogue.yaml, which classifies every operation, with
// api/openapi.yaml, which says what each operation takes and returns, and secret-fields.yaml, which marks the
// response fields that hold secrets until api/openapi.yaml carries x-matura-secret itself.
//
// The catalogue is policy, not enforcement of permissions: whatever it allows still goes through the API as the
// signed-in user, with every check the API makes.
package catalogue

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"gopkg.in/yaml.v3"

	apispec "github.com/marunsct/Platform/api"
)

// Class is what the assistant may do with an operation.
type Class string

const (
	// Read operations may be called during a turn without asking (GET only).
	Read Class = "read"
	// Change operations may be proposed; the user confirms with one click.
	Change Class = "change"
	// Sensitive operations may be proposed; the user types a word to confirm.
	Sensitive Class = "sensitive"
	// Handoff operations are never executed through the assistant; it offers a button to the right page.
	Handoff Class = "handoff"
	// Never operations are not known to the model at all.
	Never Class = "never"
)

var classes = []Class{Read, Change, Sensitive, Handoff, Never}

// Proposable says whether calls of this class are proposed and confirmed rather than run at once.
func (c Class) Proposable() bool { return c == Change || c == Sensitive }

// Visible says whether the model may know about operations of this class.
func (c Class) Visible() bool { return c != Never }

// Rule gives a call another class when its request body matches.
type Rule struct {
	Class Class `yaml:"class"`
	// Only: the body has no fields other than these.
	Only []string `yaml:"only"`
	// In: each named field is present and its value is one of these.
	In map[string][]string `yaml:"in"`
}

// Confirmation words for sensitive operations: what the user types on the card.
const (
	ConfirmEmail        = "email"        // the member's email address
	ConfirmOrganisation = "organisation" // the organisation's address name
	ConfirmWord         = "confirm"      // the word "confirm"
)

// Entry is one operation and what the assistant may do with it.
type Entry struct {
	Class   Class             `yaml:"class"`
	When    []Rule            `yaml:"when"`
	Once    bool              `yaml:"once"`
	Safe    []string          `yaml:"safe"`
	Redact  []string          `yaml:"redact"`
	Card    string            `yaml:"card"`
	Confirm string            `yaml:"confirm"`
	Resolve map[string]string `yaml:"resolve"`
	Page    string            `yaml:"page"`
	Doc     string            `yaml:"doc"`
	Note    string            `yaml:"note"`
	// Action is the verb on a proposal's confirm button ("Send invitation"); empty: Confirm.
	Action string `yaml:"action"`
	// Next are the operations whose tasks the person is offered once this one is done (most relevant first).
	Next []string `yaml:"next"`

	ID      string `yaml:"-"`
	Method  string `yaml:"-"`
	Path    string `yaml:"-"` // the OpenAPI path template: /v1/tenants/{tid}/members/{uid}
	Summary string `yaml:"-"`

	op       *operation
	spec     *spec
	pathRE   *regexp.Regexp
	response *Shape
}

// ResolveKinds are the kinds of record a card's placeholder can name.
var ResolveKinds = []string{"member", "user", "app", "workspace", "role", "invitation", "agent", "domain", "grant",
	"sink", "mapping", "token", "tenant", "collection"}

// Catalogue is the parsed catalogue. It is read-only and safe for concurrent use.
type Catalogue struct {
	Version       int               `yaml:"version"`
	PrivacyFields []string          `yaml:"privacy_fields"`
	MaxItems      int               `yaml:"max_items"`
	Operations    map[string]*Entry `yaml:"operations"`

	spec    *spec
	shapes  *shapes
	mu      sync.Mutex // guards shapes after Load
	unknown []string   // operationIds in catalogue.yaml that api/openapi.yaml lacks
	missing []string   // operationIds in api/openapi.yaml that catalogue.yaml lacks
	opMarks map[string][]string
}

// SecretFields is secret-fields.yaml.
type SecretFields struct {
	Schemas    map[string][]string `yaml:"schemas"`
	Operations map[string][]string `yaml:"operations"`
}

//go:embed catalogue.yaml
var catalogueYAML []byte

//go:embed secret-fields.yaml
var secretFieldsYAML []byte

var (
	defaultOnce sync.Once
	defaultCat  *Catalogue
	defaultErr  error
)

// Default is the catalogue built into this binary, with this binary's OpenAPI document.
func Default() (*Catalogue, error) {
	defaultOnce.Do(func() { defaultCat, defaultErr = Load(catalogueYAML, apispec.OpenAPI, secretFieldsYAML) })
	return defaultCat, defaultErr
}

// Load parses a catalogue against an OpenAPI document. Operations that one has and the other lacks are reported by
// Unclassified and Unknown, not as an error, so that a server can start; the tests make them fail CI.
func Load(catalogue, openapi, secretFields []byte) (*Catalogue, error) {
	s, err := parseSpec(openapi)
	if err != nil {
		return nil, err
	}
	var c Catalogue
	dec := yaml.NewDecoder(strings.NewReader(string(catalogue)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("catalogue.yaml: %w", err)
	}
	var sf SecretFields
	if len(secretFields) > 0 {
		sdec := yaml.NewDecoder(strings.NewReader(string(secretFields)))
		sdec.KnownFields(true)
		if err := sdec.Decode(&sf); err != nil {
			return nil, fmt.Errorf("secret-fields.yaml: %w", err)
		}
	}
	if c.MaxItems <= 0 {
		c.MaxItems = 50
	}
	c.spec, c.opMarks = s, sf.Operations
	b := &shapes{s: s, marks: sf.Schemas, byComp: map[string]*Shape{}}
	c.shapes = b
	for id, e := range c.Operations {
		if e == nil {
			return nil, fmt.Errorf("catalogue.yaml: %s has no entry", id)
		}
		if !slices.Contains(classes, e.Class) {
			return nil, fmt.Errorf("catalogue.yaml: %s: class %q is not one of %v", id, e.Class, classes)
		}
		for _, r := range e.When {
			if !slices.Contains(classes, r.Class) {
				return nil, fmt.Errorf("catalogue.yaml: %s: a when rule's class %q is not one of %v", id, r.Class, classes)
			}
		}
		if (e.Action != "" || len(e.Next) > 0) && !e.Class.Proposable() {
			return nil, fmt.Errorf("catalogue.yaml: %s: only a change or sensitive operation has an action and next", id)
		}
		for _, n := range e.Next {
			if next, ok := c.Operations[n]; !ok || next == nil || !next.Class.Proposable() {
				return nil, fmt.Errorf("catalogue.yaml: %s: next names %q, which is not a change or sensitive operation", id, n)
			}
		}
		e.ID = id
		op, ok := s.ops[id]
		if !ok {
			c.unknown = append(c.unknown, id)
			continue
		}
		e.op, e.spec, e.Method, e.Path, e.Summary = op, s, op.method, op.path, op.summary
		e.pathRE = templateRE(op.path)
		e.response = &Shape{}
		for _, sc := range op.successSchemas() {
			b.fill(e.response, sc, refName(sc))
		}
		for _, p := range sf.Operations[id] {
			if f := e.response.Lookup(p); f != nil {
				f.Secret = true
			}
		}
	}
	for id := range s.ops {
		if _, ok := c.Operations[id]; !ok {
			c.missing = append(c.missing, id)
		}
	}
	sort.Strings(c.unknown)
	sort.Strings(c.missing)
	return &c, nil
}

// Unclassified lists the operations of the API that the catalogue does not classify. The assistant treats them as
// never.
func (c *Catalogue) Unclassified() []string { return slices.Clone(c.missing) }

// Unknown lists catalogue entries for operations the API does not have.
func (c *Catalogue) Unknown() []string { return slices.Clone(c.unknown) }

// Get returns an operation's entry. An operation the catalogue does not classify, or the API does not have, is not
// found, which callers treat as never.
func (c *Catalogue) Get(id string) (*Entry, bool) {
	e, ok := c.Operations[id]
	if !ok || e.op == nil {
		return nil, false
	}
	return e, true
}

// Entries returns every entry the API has, sorted by operationId.
func (c *Catalogue) Entries() []*Entry {
	var out []*Entry
	for _, e := range c.Operations {
		if e.op != nil {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b *Entry) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Match finds the operation a request is for and its path parameters. A path that matches several templates goes to
// the one with the most literal characters.
func (c *Catalogue) Match(method, path string) (*Entry, map[string]string, bool) {
	var best *Entry
	var bestVals []string
	bestLit := -1
	for _, e := range c.Operations {
		if e.op == nil || e.Method != strings.ToUpper(method) {
			continue
		}
		m := e.pathRE.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		if lit := len(wildcardRE.ReplaceAllString(e.Path, "")); lit > bestLit {
			best, bestVals, bestLit = e, m[1:], lit
		}
	}
	if best == nil {
		return nil, nil, false
	}
	params := map[string]string{}
	for i, name := range pathParams(best.Path) {
		params[name] = bestVals[i]
	}
	return best, params, true
}

// Find searches the operations the model may know about by their id and summary, for the find_operations tool.
func (c *Catalogue) Find(query string, n int) []*Entry {
	q := words(query)
	type scored struct {
		e *Entry
		s int
	}
	var all []scored
	for _, e := range c.Entries() {
		if !e.Class.Visible() {
			continue
		}
		have := words(e.Summary + " " + splitCamel(e.ID))
		s := 0
		for _, w := range q {
			if slices.Contains(have, w) {
				s++
			}
		}
		if s > 0 {
			all = append(all, scored{e, s})
		}
	}
	slices.SortStableFunc(all, func(a, b scored) int { return b.s - a.s })
	var out []*Entry
	for i := 0; i < len(all) && i < n; i++ {
		out = append(out, all[i].e)
	}
	return out
}

func words(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		w = strings.TrimSuffix(w, "s")
		if len(w) > 2 {
			out = append(out, w)
		}
	}
	return out
}

func splitCamel(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ClassFor is the class of one call of the operation: the first when rule its body matches, else the entry's class.
// body is the decoded JSON request body (nil without one).
func (e *Entry) ClassFor(body map[string]any) Class {
	for _, r := range e.When {
		if r.matches(body) {
			return r.Class
		}
	}
	return e.Class
}

func (r Rule) matches(body map[string]any) bool {
	if len(r.Only) > 0 {
		if len(body) == 0 {
			return false
		}
		for k := range body {
			if !slices.Contains(r.Only, k) {
				return false
			}
		}
	}
	for k, allowed := range r.In {
		v, ok := body[k].(string)
		if !ok || !slices.Contains(allowed, v) {
			return false
		}
	}
	return len(r.Only) > 0 || len(r.In) > 0
}

// Component returns the shape of a component schema of the OpenAPI document (such as Problem), or nil.
func (c *Catalogue) Component(name string) *Shape {
	if _, ok := c.spec.schemas[name]; !ok {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shapes.build(map[string]any{"$ref": "#/components/schemas/" + name})
}

// Response is the shape of the operation's successful responses, for the redactor.
func (e *Entry) Response() *Shape { return e.response }

// PathParams lists the operation's path parameters, in order.
func (e *Entry) PathParams() []string { return pathParams(e.Path) }

// BodyFields lists the top-level fields of the operation's JSON request body.
func (e *Entry) BodyFields() []string {
	if e.op == nil || e.op.body == nil {
		return nil
	}
	names := e.spec.propNames(e.op.body, 0)
	slices.Sort(names)
	return slices.Compact(names)
}

// BodyEnum returns the allowed values of a top-level body field that is an enum, or nil.
func (e *Entry) BodyEnum(field string) []string {
	if e.op == nil || e.op.body == nil {
		return nil
	}
	return e.spec.propEnum(e.op.body, field, 0)
}

// Placeholders lists the {names} of the card template.
func (e *Entry) Placeholders() []string {
	var out []string
	for _, m := range wildcardRE.FindAllStringSubmatch(e.Card, -1) {
		out = append(out, m[1])
	}
	return out
}
