// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	apispec "github.com/marunsct/Platform/api"
	"github.com/marunsct/Platform/docs"
	"github.com/marunsct/Platform/internal/store"
)

const (
	manifestSchemaFile = "../../docs/contract/manifest.schema.json"
	schemaRef          = "#/components/schemas/"
)

// manifestSchema is the schema Manifest of api/openapi.yaml as a JSON Schema of its own: OpenAPI 3.1's schemas are
// JSON Schema 2020-12, so only the references change, to the schemas they name in $defs.
func manifestSchema(t *testing.T) []byte {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(apispec.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := asObject(asObject(doc["components"])["schemas"])
	defs := map[string]any{}
	var move func(v any)
	move = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				move(x)
			}
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				name, ok := strings.CutPrefix(ref, schemaRef)
				if !ok || schemas[name] == nil {
					t.Fatalf("a reference that is no schema: %s", ref)
				}
				v["$ref"] = "#/$defs/" + name
				if defs[name] == nil {
					defs[name] = schemas[name]
					move(schemas[name])
				}
			}
			for _, x := range v {
				move(x)
			}
		}
	}
	out := asObject(schemas["Manifest"])
	move(out)
	out["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	out["$id"] = "https://raw.githubusercontent.com/marunsct/Platform/main/docs/contract/manifest.schema.json"
	out["title"] = "Matura app manifest"
	out["$defs"] = defs
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestManifestSchemaIsGenerated: docs/contract/manifest.schema.json, which matura app schema prints, is what
// api/openapi.yaml says. MATURA_UPDATE_SCHEMA=1 writes it.
func TestManifestSchemaIsGenerated(t *testing.T) {
	want := manifestSchema(t)
	if os.Getenv("MATURA_UPDATE_SCHEMA") != "" {
		if err := os.WriteFile(manifestSchemaFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return // the embedded copy is the one of this build
	}
	if !bytes.Equal(docs.ManifestSchema, want) {
		t.Error("docs/contract/manifest.schema.json is not what api/openapi.yaml says: run " +
			"MATURA_UPDATE_SCHEMA=1 go test -run TestManifestSchema ./internal/api/")
	}
}

// TestManifestSchemaMatchesServerTypes: every member of a manifest that the server reads is in the schema, and the
// schema has no other. Unlike TestOpenAPISchemasMatchTypes, no type may be left undescribed.
func TestManifestSchemaMatchesServerTypes(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal(docs.ManifestSchema, &schema); err != nil {
		t.Fatal(err)
	}
	c := &schemaSet{t: t, doc: schema, seen: map[reflect.Type]bool{}, request: true}
	c.compare("Manifest", schema, reflect.TypeFor[store.Manifest]())

	reached := map[reflect.Type]bool{}
	var reach func(typ reflect.Type)
	reach = func(typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map:
			reach(typ.Elem())
		case reflect.Struct:
			if reached[typ] {
				return
			}
			reached[typ] = true
			if !c.seen[typ] {
				t.Errorf("the schema does not describe %s", typ)
			}
			for _, f := range jsonFields(typ) {
				reach(f.typ)
			}
		}
	}
	reach(reflect.TypeFor[store.Manifest]())
	if len(reached) < 20 {
		t.Errorf("only %d types reached", len(reached))
	}
}
