#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Writes llms.txt, the index of the guides for language models, from the titles of docs/integrate and
# the tables of docs/guide/README.md.
#   scripts/llms-txt.sh           writes it
#   scripts/llms-txt.sh --check   fails when it is not what this script would write (CI)
set -euo pipefail
cd "$(dirname "$0")/.."

# a link of docs/guide/README.md as seen from the repository's root
from_root() { sed -E 's#\]\(([a-z])#](docs/guide/\1#g; s#\]\(docs/guide/(https?:)#](\1#g; s#\]\(\.\./\.\./#](#g; s#\]\(\.\./#](docs/#g'; }

write() {
  cat <<'HEAD'
# Matura

> Open-source, self-hosted enterprise readiness for any app: sign-in, organisations, roles and permissions, audit,
> data placement and readiness controls. An app joins over OIDC, signed webhooks and SQL, with or without an SDK.

## Add Matura to an app

Each file is complete: manifest, settings, code, and the command that proves sign-in works.

HEAD
  for f in fastapi nextjs express go; do printf -- '- [%s](docs/integrate/%s.md)\n' "$(sed -n '1s/^# //p' "docs/integrate/$f.md")" "$f"; done
  cat <<'MORE'
- [Other languages, what comes after sign-in, mistakes to avoid](docs/integrate/README.md)

## Reference

- [Integration contract](docs/spec/03-app-integration-contract.md): tokens, events, tables; it wins over the guides
- [OpenAPI document](api/openapi.yaml): every route
- [README.md](README.md): quick start and installation
- [AGENTS.md](AGENTS.md): layout, tests and rules, for working on Matura itself

`docs/plan`, `docs/review`, `docs/research` and `docs/handover` are history: they do not describe the product.

## Guides

MORE
  sed -nE 's/^\| (\[[^]]+\]\([^)]+\)) \| (.*) \|$/- \1: \2/p' docs/guide/README.md | from_root
  printf '\n## SDKs\n\n'
  sed -nE 's/^\| ([^|]+) \| `([^`]+)` \| \[[^]]+\](\([^)]+\)) \|$/- [\1]\3: `\2`/p' docs/guide/README.md | from_root
}

if [ "${1:-}" = --check ]; then
  diff -u llms.txt <(write) || { echo "llms.txt does not match docs/integrate and docs/guide/README.md: run scripts/llms-txt.sh" >&2; exit 1; }
else
  write > llms.txt
fi
