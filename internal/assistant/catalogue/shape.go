// SPDX-License-Identifier: Apache-2.0

package catalogue

import (
	"regexp"
	"slices"
	"strings"
)

// Shape is what a JSON schema says about a value, for redaction: an object's fields, an array's items, and whether
// a string is free text that a tenant may have written. Shapes are built once from the OpenAPI document; oneOf,
// anyOf and allOf are merged, so a field any alternative declares is known.
type Shape struct {
	Fields     map[string]*Field
	Items      *Shape // arrays
	Additional *Shape // objects with additionalProperties: any key
	String     bool
	// FreeText is a string without enum, const or a structured format (uuid, date-time, date, byte): text a person
	// may have typed, such as a display name. Email addresses and URLs count as free text.
	FreeText bool
}

// Field is one property of an object shape.
type Field struct {
	Shape *Shape
	// Secret: the property is marked x-matura-secret in api/openapi.yaml or listed in secret-fields.yaml.
	Secret bool
}

// structured are string formats whose values nobody can use to write instructions.
var structured = map[string]bool{"uuid": true, "date-time": true, "date": true, "byte": true, "int64": true,
	"int32": true, "binary": true, "duration": true, "ipv4": true, "ipv6": true,
	"cursor": true} // a list's next_cursor (api/openapi.yaml #/components/schemas/Cursor): Matura's, no one typed it

// shapes builds Shapes from the spec's schemas, sharing one Shape per component so that recursive schemas end.
type shapes struct {
	s      *spec
	marks  map[string][]string // component → secret property paths
	byComp map[string]*Shape
}

func (b *shapes) build(schema any) *Shape {
	if name := refName(schema); name != "" {
		if sh, ok := b.byComp[name]; ok {
			return sh
		}
		sh := &Shape{}
		b.byComp[name] = sh
		b.fill(sh, b.s.schemas[name], name)
		return sh
	}
	sh := &Shape{}
	b.fill(sh, schema, "")
	return sh
}

// fill adds what schema says to sh. comp is the component schema is, for its secret marks.
func (b *shapes) fill(sh *Shape, schema any, comp string) {
	m, _ := b.s.resolve(schema).(map[string]any)
	if m == nil {
		return
	}
	if name := refName(schema); name != "" && comp == "" {
		comp = name
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, sub := range asList(m[k]) {
			subComp := comp
			if n := refName(sub); n != "" {
				subComp = n
			}
			b.fill(sh, sub, subComp)
			// a component inside allOf keeps the outer component's marks too (AgentWithSecret over Agent)
			if comp != "" && subComp != comp {
				b.mark(sh, comp)
			}
		}
	}
	types := typeNames(m["type"])
	if slices.Contains(types, "string") {
		sh.String = true
		format, _ := m["format"].(string)
		_, hasEnum := m["enum"]
		_, hasConst := m["const"]
		if !hasEnum && !hasConst && !structured[format] {
			sh.FreeText = true
		}
	}
	if items, ok := m["items"]; ok {
		if sh.Items == nil {
			sh.Items = &Shape{}
		}
		if n := refName(items); n != "" {
			if sh.Items.Fields == nil && sh.Items.Items == nil && !sh.Items.String {
				sh.Items = b.build(items)
			} else {
				b.fill(sh.Items, items, n)
			}
		} else {
			b.fill(sh.Items, items, "")
		}
	}
	if props, ok := m["properties"].(map[string]any); ok {
		if sh.Fields == nil {
			sh.Fields = map[string]*Field{}
		}
		for name, p := range props {
			pm, _ := b.s.resolve(p).(map[string]any)
			f := sh.Fields[name]
			if f == nil {
				f = &Field{Shape: b.build(p)}
				sh.Fields[name] = f
			} else if refName(p) == "" {
				b.fill(f.Shape, p, "")
			}
			if secret, _ := pm["x-matura-secret"].(bool); secret {
				f.Secret = true
			}
		}
	}
	if ap, ok := m["additionalProperties"].(map[string]any); ok {
		sh.Additional = b.build(ap)
	} else if ap, ok := m["additionalProperties"].(bool); ok && ap {
		sh.Additional = &Shape{String: true, FreeText: true}
	}
	if comp != "" {
		b.mark(sh, comp)
	}
}

// mark applies a component's secret marks from secret-fields.yaml to its shape.
func (b *shapes) mark(sh *Shape, comp string) {
	for _, p := range b.marks[comp] {
		if f := sh.Lookup(p); f != nil {
			f.Secret = true
		}
	}
}

func typeNames(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Lookup returns the field at a dotted path, arrays being transparent, or nil.
func (sh *Shape) Lookup(path string) *Field {
	cur := sh
	var f *Field
	for _, seg := range strings.Split(path, ".") {
		for cur != nil && cur.Items != nil && cur.Fields == nil {
			cur = cur.Items
		}
		if cur == nil {
			return nil
		}
		if f = cur.Fields[seg]; f == nil {
			return nil
		}
		cur = f.Shape
	}
	return f
}

// Leaf is one field of a shape that holds a value: a string, number or boolean, or an object or array with no
// declared fields.
type Leaf struct {
	Path     string
	Secret   bool // the field or one above it is secret
	FreeText bool
}

// Leaves lists the shape's fields down to depth levels, arrays being transparent.
func (sh *Shape) Leaves(depth int) []Leaf {
	var out []Leaf
	var walk func(s *Shape, prefix string, secret bool, d int, seen map[*Shape]bool)
	walk = func(s *Shape, prefix string, secret bool, d int, seen map[*Shape]bool) {
		for s != nil && s.Items != nil && s.Fields == nil {
			s = s.Items
		}
		if s == nil || d > depth || seen[s] {
			return
		}
		if len(s.Fields) == 0 {
			if prefix != "" {
				out = append(out, Leaf{Path: prefix, Secret: secret, FreeText: s.FreeText})
			}
			return
		}
		seen[s] = true
		defer delete(seen, s)
		names := make([]string, 0, len(s.Fields))
		for n := range s.Fields {
			names = append(names, n)
		}
		slices.Sort(names)
		for _, n := range names {
			f := s.Fields[n]
			p := n
			if prefix != "" {
				p = prefix + "." + n
			}
			walk(f.Shape, p, secret || f.Secret, d+1, seen)
		}
	}
	walk(sh, "", false, 0, map[*Shape]bool{})
	return out
}

// secretNameRE is the net under the marks: any field whose name looks like it holds a secret is removed before a
// model sees it, unless the catalogue lists it as safe (section 8.1).
var secretNameRE = regexp.MustCompile(`(?i)secret|token|password|passwd|credential|private|signing|accept_url|key_material|plaintext|api_key|apikey`)

// NameLooksSecret says whether a field's name looks like it holds a secret.
func NameLooksSecret(name string) bool { return secretNameRE.MatchString(name) }
