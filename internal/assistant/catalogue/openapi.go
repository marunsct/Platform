// SPDX-License-Identifier: Apache-2.0

package catalogue

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// methods are the HTTP methods an OpenAPI path item may have operations for.
var methods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

// operation is one operation of the OpenAPI document.
type operation struct {
	id, method, path string
	summary          string
	description      string
	security         []string // the security schemes it accepts; empty when it needs none
	public           bool     // security: [] (no credential)
	params           []map[string]any
	body             map[string]any            // request body schema (JSON), resolved one level
	responses        map[string]map[string]any // status → media type → schema
}

// spec is the parsed OpenAPI document.
type spec struct {
	doc        map[string]any
	schemas    map[string]any
	parameters map[string]any
	ops        map[string]*operation
}

func parseSpec(raw []byte) (*spec, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("api/openapi.yaml: %w", err)
	}
	comps, _ := doc["components"].(map[string]any)
	s := &spec{doc: doc, ops: map[string]*operation{}}
	s.schemas, _ = comps["schemas"].(map[string]any)
	s.parameters, _ = comps["parameters"].(map[string]any)
	paths, _ := doc["paths"].(map[string]any)
	if len(paths) == 0 {
		return nil, fmt.Errorf("api/openapi.yaml has no paths")
	}
	var globalSecurity []string
	if gs, ok := doc["security"].([]any); ok {
		globalSecurity = schemeNames(gs)
	}
	for path, raw := range paths {
		item, _ := raw.(map[string]any)
		shared, _ := item["parameters"].([]any)
		for _, m := range methods {
			o, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			op := &operation{method: strings.ToUpper(m), path: path, responses: map[string]map[string]any{}}
			op.id, _ = o["operationId"].(string)
			op.summary, _ = o["summary"].(string)
			op.description, _ = o["description"].(string)
			if op.id == "" {
				return nil, fmt.Errorf("api/openapi.yaml: %s %s has no operationId", op.method, path)
			}
			if _, dup := s.ops[op.id]; dup {
				return nil, fmt.Errorf("api/openapi.yaml: operationId %s is used twice", op.id)
			}
			op.security = globalSecurity
			if sec, ok := o["security"].([]any); ok {
				op.security = schemeNames(sec)
				op.public = len(sec) == 0
			}
			for _, list := range [][]any{shared, asList(o["parameters"])} {
				for _, p := range list {
					if pm := s.resolveParam(p); pm != nil {
						op.params = append(op.params, pm)
					}
				}
			}
			if rb, ok := o["requestBody"].(map[string]any); ok {
				content, _ := rb["content"].(map[string]any)
				if js, ok := content["application/json"].(map[string]any); ok {
					op.body, _ = js["schema"].(map[string]any)
				}
			}
			rs, _ := o["responses"].(map[string]any)
			for code, r := range rs {
				rm, _ := s.resolve(r).(map[string]any)
				content, _ := rm["content"].(map[string]any)
				byType := map[string]any{}
				for ct, c := range content {
					cm, _ := c.(map[string]any)
					if sc, ok := cm["schema"]; ok {
						byType[ct] = sc
					}
				}
				op.responses[code] = byType
			}
			s.ops[op.id] = op
		}
	}
	return s, nil
}

func asList(v any) []any { l, _ := v.([]any); return l }

func schemeNames(sec []any) []string {
	var out []string
	for _, req := range sec {
		rm, _ := req.(map[string]any)
		for k := range rm {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// resolve follows a $ref to components, any number of times.
func (s *spec) resolve(v any) any {
	for i := 0; i < 16; i++ {
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return v
		}
		v = s.lookup(ref)
	}
	return v
}

func (s *spec) lookup(ref string) any {
	parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
	var cur any = s.doc
	for _, p := range parts {
		m, _ := cur.(map[string]any)
		cur = m[p]
	}
	return cur
}

func (s *spec) resolveParam(p any) map[string]any {
	m, _ := s.resolve(p).(map[string]any)
	return m
}

// refName is the component a schema refers to, or "".
func refName(v any) string {
	m, _ := v.(map[string]any)
	ref, _ := m["$ref"].(string)
	if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
		return name
	}
	return ""
}

// pathParams returns the wildcards of a path template, in order: /v1/tenants/{tid}/members/{uid} → tid, uid.
func pathParams(path string) []string {
	var out []string
	for _, m := range wildcardRE.FindAllStringSubmatch(path, -1) {
		out = append(out, m[1])
	}
	return out
}

var wildcardRE = regexp.MustCompile(`\{([^}]+)\}`)

// templateRE turns a path template into a regular expression: a wildcard matches one segment, never a slash or the
// colon that starts an action (/v1/tenants/{tid}:restore).
func templateRE(path string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	last := 0
	for _, loc := range wildcardRE.FindAllStringIndex(path, -1) {
		b.WriteString(regexp.QuoteMeta(path[last:loc[0]]))
		b.WriteString(`([^/:]+)`)
		last = loc[1]
	}
	b.WriteString(regexp.QuoteMeta(path[last:]))
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// successSchemas returns the JSON schemas of the operation's 2xx responses.
func (op *operation) successSchemas() []any {
	var codes []string
	for c := range op.responses {
		if strings.HasPrefix(c, "2") {
			codes = append(codes, c)
		}
	}
	slices.Sort(codes)
	var out []any
	for _, c := range codes {
		for ct, sc := range op.responses[c] {
			if ct == "application/json" || strings.HasSuffix(ct, "+json") || ct == "application/x-ndjson" {
				out = append(out, sc)
			}
		}
	}
	return out
}
