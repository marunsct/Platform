// SPDX-License-Identifier: Apache-2.0

package anthropic

import "slices"

// normalise rewrites, in place, a nullable enum ({"type": [T, "null"], "enum": [..., null]}) as Anthropic's strict
// schemas want it: an anyOf of the enum and null
// (https://platform.claude.com/docs/en/build-with-claude/structured-outputs/schema-rules).
func normalise(schema map[string]any) {
	for _, v := range schema {
		walk(v)
	}
	types, ok := schema["type"].([]any)
	enum, hasEnum := schema["enum"].([]any)
	if !ok || !hasEnum || !slices.Contains(types, any("null")) || !slices.Contains(enum, any(nil)) {
		return
	}
	isNull := func(v any) bool { return v == nil || v == "null" }
	types = slices.DeleteFunc(types, isNull)
	one := map[string]any{"type": any(types), "enum": slices.DeleteFunc(enum, func(v any) bool { return v == nil })}
	if len(types) == 1 {
		one["type"] = types[0]
	}
	delete(schema, "type")
	delete(schema, "enum")
	schema["anyOf"] = []any{one, map[string]any{"type": "null"}}
}

func walk(v any) {
	switch x := v.(type) {
	case map[string]any:
		normalise(x)
	case []any:
		for _, el := range x {
			walk(el)
		}
	}
}
