#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Fails when something Matura's code depends on has a licence that is not in the list below (ADR 0002: open-source
# components only). A new licence is added here only after a review that it is an OSI-approved one we accept.
#
#   scripts/ci/licences.sh go        the Go modules: Matura, its SDK and the example in Go (needs go)
#   scripts/ci/licences.sh python    the Python SDK with every extra, and the example of an MCP server (needs uv)
#   scripts/ci/licences.sh npm       what the portal, the TypeScript SDK and the examples use (needs node; run npm ci in the
#                                    first two)
set -euo pipefail
cd "$(dirname "$0")/../.."

# SPDX identifiers, as the Go and npm tools report them
spdx=(Apache-2.0 MIT MIT-0 BSD-2-Clause BSD-3-Clause ISC MPL-2.0 0BSD Unlicense)

join() { local IFS=$1; shift; echo "$*"; }

case "${1:-}" in
go)
    for module in . sdk/go examples/go; do
        echo "# $module"
        (cd "$module" && go run github.com/google/go-licenses/v2@v2.0.1 check ./... \
            --ignore github.com/marunsct/Platform --allowed_licenses="$(join , "${spdx[@]}")")
    done
    ;;
python)
    # Python packages name their licences in their own words; these are the accepted spellings, each in full
    python=("${spdx[@]}" "MIT License" "BSD License" "Apache Software License" "Apache License 2.0"
        "Apache License, Version 2.0" "Mozilla Public License 2.0 (MPL 2.0)" "ISC License (ISCL)" "The MIT License (MIT)"
        "3-Clause BSD License" "PSF-2.0" "Python Software Foundation License"
        "Apache-2.0 OR BSD-2-Clause" "Apache-2.0 OR BSD-3-Clause" "MIT AND PSF-2.0"
        # psycopg, an extra the application installs and loads; Matura ships none of it
        "LGPL-3.0-only" "GNU Lesser General Public License v3 (LGPLv3)")
    for project in sdk/python examples/mcp; do
        echo "# $project"
        (cd "$project" && uv run --locked --all-extras --no-dev --with pip-licenses==5.5.5 \
            pip-licenses --from=mixed --ignore-packages matura notes-mcp --allow-only="$(join ';' "${python[@]}")")
    done
    ;;
npm)
    for package in web/portal sdk/typescript sdk/react examples/express examples/nextjs; do
        echo "# $package"
        allowed=("${spdx[@]}")
        case "$package" in
        sdk/react | examples/*) (cd "$package" && npm ci --no-audit --no-fund) ;; # an example builds the SDKs it uses
        esac
        # Next.js installs a library that resizes pictures and a table of browsers; the example's image has neither
        [ "$package" != examples/nextjs ] || allowed+=(LGPL-3.0-or-later CC-BY-4.0)
        # a package that ships no dependency has nothing to check, which the tool treats as an error
        if [ "$(node -p "Object.keys(require('./$package/package.json').dependencies || {}).length")" = 0 ]; then
            echo "no dependencies"
            continue
        fi
        npx --yes license-checker-rseidelsohn@5.0.1 --start "$package" --production --excludePrivatePackages \
            --summary --onlyAllow "$(join ';' "${allowed[@]}")"
    done
    ;;
*)
    echo "usage: $0 go|python|npm" >&2
    exit 2
    ;;
esac
