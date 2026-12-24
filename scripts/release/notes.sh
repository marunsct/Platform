#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Writes the text of a GitHub release: the changelog's section, then what was published and how to check it.
# GitHub takes at most 125,000 characters: of a longer section the entries in the first 100,000 are printed, and a link.
#
#   scripts/release/notes.sh <version> <owner/repository> <commit>
set -euo pipefail
here="$(dirname "$0")"
version="${1:?usage: notes.sh <version> <owner/repository> <commit>}"
repo="${2:?owner/repository}"
commit="${3:?commit}"
owner="$(printf '%s' "${repo%%/*}" | tr '[:upper:]' '[:lower:]')" # registry names are lower case

# cut before a line that starts an entry or a heading, outside code blocks. No early exit: changelog.sh writes it all.
"$here/changelog.sh" "$version" | awk -v limit=100000 -v version="$version" \
    -v rest="https://github.com/$repo/blob/v$version/CHANGELOG.md" '
    /^ *```/ { block = !block }
    !block && /^(- |#)/ { if (size <= limit) printf "%s", entry; else cut = 1; entry = "" }
    { size += length($0) + 1; if (!cut) entry = entry $0 "\n" }
    END { if (size <= limit) printf "%s", entry; else cut = 1
          if (cut) printf "\nThis is the first part of the notes. All of them: [CHANGELOG.md for %s](%s).\n", version, rest }'
cat <<NOTES

## Artefacts

| Artefact | Reference |
|---|---|
| Control plane image (amd64, arm64) | \`ghcr.io/$owner/maturad:$version\` |
| Keycloak image (amd64, arm64) | \`ghcr.io/$owner/matura-keycloak:$version\` |
| Helm chart | \`oci://ghcr.io/$owner/charts/matura\`, version \`$version\` |
| Command-line tools image (amd64, arm64) | \`ghcr.io/$owner/matura-cli:$version\` |
| \`matura\` and \`matura-conformance\` binaries (attached) | \`<command>-$version-<linux, darwin or windows>-<amd64 or arm64>\`, \`.exe\` on Windows |

\`\`\`sh
helm install matura oci://ghcr.io/$owner/charts/matura --version $version -f values.yaml
\`\`\`

The images and the chart are signed with [cosign](https://docs.sigstore.dev/) (keyless) by this repository's release
workflow, and the images carry an SBOM and build provenance. Check a signature before you deploy:

\`\`\`sh
cosign verify ghcr.io/$owner/maturad:$version \\
  --certificate-identity https://github.com/$repo/.github/workflows/release.yml@refs/tags/v$version \\
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
\`\`\`

The command-line tools need no Go toolchain. Download the one for your platform, \`checksums.txt\` and
\`checksums.txt.sigstore.json\`, then:

\`\`\`sh
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \\
  --certificate-identity https://github.com/$repo/.github/workflows/release.yml@refs/tags/v$version \\
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --check --ignore-missing checksums.txt
chmod +x matura-$version-linux-amd64
\`\`\`

## Go SDK

The Go SDK is a module of its own, versioned by tags named \`sdk/go/vX.Y.Z\`. This release does not create one. To
publish the SDK as it is in this release, a maintainer runs:

\`\`\`sh
git tag sdk/go/v$version $commit
git push origin sdk/go/v$version
\`\`\`

Never move or reuse such a tag: the Go module proxy keeps the first content it saw.
NOTES
