// SPDX-License-Identifier: Apache-2.0

package docs

import _ "embed"

// ManifestSchema is the JSON Schema of an app manifest, for editors: matura app schema prints it. It is generated from
// api/openapi.yaml (TestManifestSchemaIsGenerated in internal/api) and is no part of Corpus.
//
//go:embed contract/manifest.schema.json
var ManifestSchema []byte
