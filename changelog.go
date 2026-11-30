// SPDX-License-Identifier: Apache-2.0

// Package platform embeds the files at the root of the repository that maturad ships. Today that is the changelog,
// which the in-product assistant answers from (docs/review/2026-11-29-assistant.md §4.1); an embed directive cannot
// reach CHANGELOG.md from docs/.
package platform

import _ "embed"

// Changelog is CHANGELOG.md as built into this binary.
//
//go:embed CHANGELOG.md
var Changelog []byte
