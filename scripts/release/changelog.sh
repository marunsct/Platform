#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Prints the CHANGELOG.md section of a release.
#
#   scripts/release/changelog.sh 1.0.0
#
# The section is headed "## 1.0.0", "## v1.0.0" or "## [1.0.0]", optionally followed by a date. A pre-release without a
# section of its own takes that of the version it leads to, or else "## Unreleased". An empty or missing section is an error.
set -euo pipefail
root="${MATURA_RELEASE_ROOT:-$(dirname "$0")/../..}"
version="${1:?usage: changelog.sh <version>}"

section() { # section <name>: the lines under "## <name>" up to the next "## "
    awk -v want="$1" '
        /^## / { if (found) exit
                 name = $2; gsub(/^\[|\]$/, "", name); sub(/^v/, "", name)
                 if (name == want) { found = 1; next } }
        found { print }
    ' "$root/CHANGELOG.md" | sed -e '/./,$!d'
}

notes="$(section "$version")"
if [ -z "$notes" ] && [[ "$version" == *-* ]]; then
    notes="$(section "${version%%-*}")"
    [ -n "$notes" ] || notes="$(section Unreleased)"
fi
[ -n "$notes" ] || { echo "CHANGELOG.md has no section '## $version' with notes in it" >&2 && exit 1; }
printf '%s\n' "$notes"
