// SPDX-License-Identifier: Apache-2.0

// Package docs embeds the product documentation that ships inside maturad, so that the in-product assistant answers
// from the documentation of the running version (docs/review/2026-11-29-assistant.md §4.1). An embed directive
// cannot reach outside its own directory, which is why this file lives here.
//
// Plans, research, reviews, handover notes, ADRs and templates are deliberately not embedded: they describe
// intentions and defects, not the product. Images are not embedded either, nor are two guides about developing
// Matura itself (releasing.md, end-to-end-tests.md): an embed pattern cannot exclude single files, so the patterns for
// docs/guide take every first letter but e and r, and name the other guides with those letters. TestDocsExcluded in
// internal/assistant/knowledge fails when a new guide is missing.
package docs

import "embed"

// Corpus holds the user guide, the guides, the specification, the SQL contract and the assistant's own knowledge
// files (screens.json, recipes.md and the retrieval questions).
//
//go:embed user-guide/*.md guide/[^er]*.md guide/readiness.md spec/*.md contract/sql/* assistant/screens.json assistant/recipes.md
//go:embed assistant/eval/questions.yaml
var Corpus embed.FS
