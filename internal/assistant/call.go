// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
)

// buildCall makes the concrete path and query of a call from the model's parameters: the organisation is the
// conversation's, whatever the model passes; every other path parameter must be given and valid; query parameters
// must be declared; nothing else is accepted.
func (ts *turnState) buildCall(e *catalogue.Entry, params []pair) (string, url.Values, error) {
	d := e.Describe()
	declared := map[string]catalogue.Parameter{}
	for _, p := range d.Parameters {
		if p.In == "path" || p.In == "query" {
			declared[p.Name] = p
		}
	}
	given := map[string]string{}
	for _, p := range params {
		name := strings.TrimSpace(p.Name)
		if name == catalogue.TenantParam {
			return "", nil, fmt.Errorf("the organisation is set by the server; do not pass %s", catalogue.TenantParam)
		}
		if _, ok := declared[name]; !ok {
			return "", nil, fmt.Errorf("%s has no parameter %q (it takes: %s)", e.ID, name, strings.Join(paramNames(d), ", "))
		}
		if _, dup := given[name]; dup {
			return "", nil, fmt.Errorf("%s is given twice", name)
		}
		given[name] = p.Value
	}
	path := e.Path
	for _, name := range e.PathParams() {
		if name == catalogue.TenantParam {
			path = strings.ReplaceAll(path, "{"+name+"}", ts.p.TenantID.String())
			continue
		}
		v, ok := given[name]
		if !ok || v == "" {
			return "", nil, fmt.Errorf("%s needs the path parameter %s", e.ID, name)
		}
		if err := checkParam(declared[name], v); err != nil {
			return "", nil, err
		}
		path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(v))
	}
	q := url.Values{}
	for name, v := range given {
		p := declared[name]
		if p.In != "query" {
			continue
		}
		if err := checkParam(p, v); err != nil {
			return "", nil, err
		}
		q.Set(name, v)
	}
	for _, p := range d.Parameters {
		if p.In == "query" && p.Required && q.Get(p.Name) == "" {
			return "", nil, fmt.Errorf("%s needs the query parameter %s", e.ID, p.Name)
		}
	}
	return path, q, nil
}

func paramNames(d catalogue.Description) []string {
	var out []string
	for _, p := range d.Parameters {
		if p.In == "path" || p.In == "query" {
			out = append(out, p.Name)
		}
	}
	return out
}

// checkParam validates one path or query value against its schema, after reading it as the type the schema says.
// Path values may not contain anything that changes the path.
func checkParam(p catalogue.Parameter, v string) error {
	bad := len(v) > 512 || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f })
	if p.In == "path" {
		bad = bad || strings.ContainsAny(v, "/?#%\\") || strings.Contains(v, "..")
	}
	if bad {
		return fmt.Errorf("%s: not a valid value", p.Name)
	}
	schema, _ := p.Schema.(map[string]any)
	var val any = v
	types := schemaTypes(schema)
	switch {
	case slices.Contains(types, "integer") || slices.Contains(types, "number"):
		val = json.Number(v)
		if _, err := json.Number(v).Float64(); err != nil {
			return fmt.Errorf("%s: must be a number", p.Name)
		}
	case slices.Contains(types, "boolean"):
		switch v {
		case "true":
			val = true
		case "false":
			val = false
		default:
			return fmt.Errorf("%s: must be true or false", p.Name)
		}
	}
	return validate(schema, val, p.Name)
}

// bodyOf decodes and validates a request body against the operation's schema. An operation without a body takes
// none.
func bodyOf(e *catalogue.Entry, raw string) ([]byte, map[string]any, error) {
	d := e.Describe()
	raw = strings.TrimSpace(raw)
	if d.Body == nil {
		if raw != "" && raw != "null" && raw != "{}" {
			return nil, nil, fmt.Errorf("%s takes no request body", e.ID)
		}
		return nil, nil, nil
	}
	if raw == "" || raw == "null" {
		raw = "{}"
	}
	var v any
	if err := decodeJSON([]byte(raw), &v); err != nil {
		return nil, nil, fmt.Errorf("the body is not JSON: %v", err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("the body must be a JSON object")
	}
	if err := validate(d.Body, v, "body"); err != nil {
		return nil, nil, err
	}
	// sent as the canonical encoding of what was validated, so that what is stored, hashed, shown and sent is one thing
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, nil, err
	}
	return out, obj, nil
}
