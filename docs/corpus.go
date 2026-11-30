// SPDX-License-Identifier: Apache-2.0

// Package docs embeds the product documentation that ships inside maturad, so that the in-product assistant answers
// from the documentation of the running version (docs/review/2026-11-29-assistant.md §4.1). An embed directive
// cannot reach outside its own directory, which is why this file lives here.
//
// Plans, research, reviews, handover notes, ADRs and templates are deliberately not embedded: they describe
// intentions and defects, not the product. Images are not embedded either. Two guides about developing Matura
// itself (releasing.md, end-to-end-tests.md) are embedded with the rest of docs/guide and left out of the index by
// internal/assistant/knowledge, because an embed pattern cannot exclude single files.
package docs

import "embed"

// Corpus holds the user guide, the guides, the specification, the SQL contract and the assistant's own knowledge
// files (screens.json, recipes.md and the retrieval questions).
//
//go:embed user-guide/*.md guide/*.md spec/*.md contract/sql/* assistant/screens.json assistant/recipes.md
//go:embed assistant/eval/questions.yaml
var Corpus embed.FS
