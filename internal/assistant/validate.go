// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"encoding/json"
	"fmt"
	"math"
	"net/mail"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// validate checks a decoded JSON value against a JSON schema as catalogue.Entry.Describe inlines it from
// api/openapi.yaml: types, required and unknown properties, enums, formats, lengths, ranges, items, and allOf, oneOf
// and anyOf. It is what the plan asks of "validated against the OpenAPI schema before anything is stored or called"
// (§5.2): strict where the schema is, and it never makes a call valid that the API would refuse for its shape. The
// API checks everything again.
func validate(schema any, v any, path string) error {
	s, _ := schema.(map[string]any)
	if s == nil {
		return nil
	}
	if path == "" {
		path = "body"
	}
	if subs, ok := s["allOf"].([]any); ok {
		for _, sub := range subs {
			if err := validate(sub, v, path); err != nil {
				return err
			}
		}
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		subs, ok := s[k].([]any)
		if !ok || len(subs) == 0 {
			continue
		}
		var first error
		matched := false
		for _, sub := range subs {
			err := validate(sub, v, path)
			if err == nil {
				matched = true
				break
			}
			if first == nil {
				first = err
			}
		}
		if !matched {
			return first
		}
	}
	if enum, ok := s["enum"].([]any); ok && len(enum) > 0 {
		if !slices.ContainsFunc(enum, func(e any) bool { return jsonEqual(e, v) }) {
			return fmt.Errorf("%s: must be one of %s", path, enumList(enum))
		}
	}
	if c, ok := s["const"]; ok && !jsonEqual(c, v) {
		return fmt.Errorf("%s: must be %v", path, c)
	}
	types := schemaTypes(s)
	if len(types) > 0 && !slices.ContainsFunc(types, func(t string) bool { return isType(t, v) }) {
		return fmt.Errorf("%s: must be %s", path, strings.Join(types, " or "))
	}
	switch x := v.(type) {
	case string:
		return checkString(s, x, path)
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return fmt.Errorf("%s: not a number", path)
		}
		if m, ok := num(s["minimum"]); ok && f < m {
			return fmt.Errorf("%s: at least %v", path, m)
		}
		if m, ok := num(s["maximum"]); ok && f > m {
			return fmt.Errorf("%s: at most %v", path, m)
		}
	case []any:
		if m, ok := num(s["maxItems"]); ok && float64(len(x)) > m {
			return fmt.Errorf("%s: at most %v items", path, m)
		}
		if m, ok := num(s["minItems"]); ok && float64(len(x)) < m {
			return fmt.Errorf("%s: at least %v items", path, m)
		}
		for i, item := range x {
			if err := validate(s["items"], item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		for _, r := range asStrings(s["required"]) {
			if _, ok := x[r]; !ok {
				return fmt.Errorf("%s: %s is required", path, r)
			}
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sub, known := props[k]
			if !known {
				if closedObject(s) {
					return fmt.Errorf("%s: unknown field %s (known: %s)", path, k, strings.Join(propNames(props), ", "))
				}
				if ap, ok := s["additionalProperties"].(map[string]any); ok {
					sub = ap
				}
			}
			if err := validate(sub, x[k], path+"."+k); err != nil {
				return err
			}
		}
	}
	return nil
}

// closedObject: the schema forbids properties it does not declare. A schema composed with allOf, oneOf or anyOf is
// judged by its parts.
func closedObject(s map[string]any) bool {
	ap, ok := s["additionalProperties"].(bool)
	return ok && !ap
}

var (
	dateTimeRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
	dateRE     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

func checkString(s map[string]any, x, path string) error {
	n := utf8.RuneCountInString(x)
	if m, ok := num(s["maxLength"]); ok && float64(n) > m {
		return fmt.Errorf("%s: at most %v characters", path, m)
	}
	if m, ok := num(s["minLength"]); ok && float64(n) < m {
		return fmt.Errorf("%s: at least %v characters", path, m)
	}
	if p, ok := s["pattern"].(string); ok {
		if re, err := regexp.Compile(p); err == nil && !re.MatchString(x) {
			return fmt.Errorf("%s: does not match %s", path, p)
		}
	}
	switch f, _ := s["format"].(string); f {
	case "uuid":
		if _, err := uuid.Parse(x); err != nil || len(x) != 36 {
			return fmt.Errorf("%s: not a UUID", path)
		}
	case "email":
		if a, err := mail.ParseAddress(x); err != nil || a.Address != x || !strings.Contains(x, "@") {
			return fmt.Errorf("%s: not an email address", path)
		}
	case "date-time":
		if !dateTimeRE.MatchString(x) {
			return fmt.Errorf("%s: not a date and time (RFC 3339)", path)
		}
	case "date":
		if !dateRE.MatchString(x) {
			return fmt.Errorf("%s: not a date (YYYY-MM-DD)", path)
		}
	}
	return nil
}

func schemaTypes(s map[string]any) []string {
	switch t := s["type"].(type) {
	case string:
		return []string{t}
	case []any:
		return asStrings(t)
	}
	return nil
}

func isType(t string, v any) bool {
	switch t {
	case "null":
		return v == nil
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		f, err := n.Float64()
		return err == nil && f == math.Trunc(f)
	}
	return false
}

func jsonEqual(a, b any) bool {
	ra, err1 := json.Marshal(a)
	rb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ra) == string(rb)
}

func enumList(enum []any) string {
	var out []string
	for _, e := range enum {
		out = append(out, fmt.Sprint(e))
	}
	return strings.Join(out, ", ")
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case uint64:
		return float64(x), true
	}
	return 0, false
}

func asStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func propNames(props map[string]any) []string {
	out := make([]string, 0, len(props))
	for k := range props {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// decodeJSON decodes one JSON value with numbers kept as json.Number, refusing trailing data.
func decodeJSON(raw []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("more than one JSON value")
	}
	return nil
}
