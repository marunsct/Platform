// SPDX-License-Identifier: Apache-2.0

package catalogue

import "slices"

// propNames lists the properties a schema declares, through $ref, allOf, oneOf and anyOf.
func (s *spec) propNames(schema any, depth int) []string {
	m, _ := s.resolve(schema).(map[string]any)
	if m == nil || depth > 8 {
		return nil
	}
	var out []string
	if props, ok := m["properties"].(map[string]any); ok {
		for n := range props {
			out = append(out, n)
		}
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, sub := range asList(m[k]) {
			out = append(out, s.propNames(sub, depth+1)...)
		}
	}
	return out
}

// propEnum returns the enum of a property, through composition.
func (s *spec) propEnum(schema any, field string, depth int) []string {
	m, _ := s.resolve(schema).(map[string]any)
	if m == nil || depth > 8 {
		return nil
	}
	if props, ok := m["properties"].(map[string]any); ok {
		if p, ok := props[field]; ok {
			pm, _ := s.resolve(p).(map[string]any)
			var out []string
			for _, v := range asList(pm["enum"]) {
				if str, ok := v.(string); ok {
					out = append(out, str)
				}
			}
			return out
		}
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, sub := range asList(m[k]) {
			if out := s.propEnum(sub, field, depth+1); out != nil {
				return out
			}
		}
	}
	return nil
}

// inline returns schema with every $ref replaced by the schema it names, down to depth levels (deeper ones become
// {"type": "object"}), and descriptions kept: what describe_operation shows the model.
func (s *spec) inline(schema any, depth int) any {
	switch v := schema.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			if depth <= 0 {
				return map[string]any{"type": "object"}
			}
			return s.inline(s.lookup(ref), depth-1)
		}
		out := make(map[string]any, len(v))
		for k, x := range v {
			if k == "example" || k == "examples" {
				continue
			}
			out[k] = s.inline(x, depth)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = s.inline(x, depth)
		}
		return out
	}
	return schema
}

// Parameter is one parameter of an operation, for describe_operation.
type Parameter struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	Schema      any    `json:"schema,omitempty"`
}

// Description is what describe_operation tells the model about an operation. The organisation's id is not among
// the parameters: the server fills it from the conversation (section 7).
type Description struct {
	ID          string      `json:"id"`
	Class       Class       `json:"class"`
	Method      string      `json:"method"`
	Path        string      `json:"path"`
	Summary     string      `json:"summary"`
	Description string      `json:"description,omitempty"`
	Parameters  []Parameter `json:"parameters,omitempty"`
	Body        any         `json:"body,omitempty"`
	Doc         string      `json:"doc,omitempty"`
}

// TenantParam is the path parameter that names the organisation; the server sets it, never the model.
const TenantParam = "tid"

// Describe returns the operation's parameters and body schema for the model, without the organisation parameter
// and the idempotency key, which the server sets.
func (e *Entry) Describe() Description {
	d := Description{ID: e.ID, Class: e.Class, Method: e.Method, Path: e.Path, Summary: e.Summary, Doc: e.Doc}
	if e.op == nil {
		return d
	}
	d.Description = e.op.description
	for _, p := range e.op.params {
		name, _ := p["name"].(string)
		in, _ := p["in"].(string)
		if (in == "path" && name == TenantParam) || (in == "header" && name == "Idempotency-Key") {
			continue
		}
		req, _ := p["required"].(bool)
		desc, _ := p["description"].(string)
		d.Parameters = append(d.Parameters, Parameter{Name: name, In: in, Required: req, Description: desc,
			Schema: e.spec.inline(p["schema"], 3)})
	}
	slices.SortStableFunc(d.Parameters, func(a, b Parameter) int {
		if a.In != b.In {
			if a.In == "path" {
				return -1
			}
			if b.In == "path" {
				return 1
			}
		}
		return 0
	})
	if e.op.body != nil {
		d.Body = e.spec.inline(e.op.body, 4)
	}
	return d
}
