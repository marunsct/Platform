// SPDX-License-Identifier: Apache-2.0

// Package api embeds the OpenAPI document of maturad's HTTP API, from which the in-product assistant builds its
// catalogue of operations (docs/review/2026-11-29-assistant.md §5.2). Import it under another name where package
// internal/api is also imported:
//
//	import apispec "github.com/marunsct/Platform/api"
package api

import _ "embed"

// OpenAPI is api/openapi.yaml as built into this binary.
//
//go:embed openapi.yaml
var OpenAPI []byte
