#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Every action a workflow uses is pinned to a full commit SHA with the version in a comment, so that a moved tag
# cannot change what runs. Workflows in this repository ("./…") are exempt.
#
#   scripts/ci/check-action-pins.sh [workflow directory]
set -euo pipefail
dir="${1:-$(dirname "$0")/../../.github/workflows}"
bad="$(grep -rnE '^[[:space:]]*(-[[:space:]]+)?uses:' "$dir" |
    grep -vE 'uses:[[:space:]]+\./' |
    grep -vE 'uses:[[:space:]]+[A-Za-z0-9_./-]+@[0-9a-f]{40}[[:space:]]+# v[0-9]+\.[0-9]+\.[0-9]+$' || true)"
if [ -n "$bad" ]; then
    echo "pin these to a commit SHA, followed by '# vX.Y.Z':" >&2
    echo "$bad" >&2
    exit 1
fi
echo "every action is pinned by commit SHA"
