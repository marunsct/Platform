#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Packages the Helm chart for a release: its version and appVersion (the default image tag) become the release's, and
# the images point at the registry of the owner who builds it, so that a fork's chart installs the fork's images.
#
#   scripts/release/package-chart.sh <version> <registry owner> <output directory>
set -euo pipefail
root="${MATURA_RELEASE_ROOT:-$(dirname "$0")/../..}"
version="${1:?usage: package-chart.sh <version> <owner> <output directory>}"
owner="$(printf '%s' "${2:?registry owner}" | tr '[:upper:]' '[:lower:]')"
out="${3:?output directory}"

mkdir -p "$out"
work="$(mktemp -d "$out/.chart.XXXXXX")"
trap 'rm -rf "$work"' EXIT
cp -RL "$root/deploy/helm/matura" "$work/matura" # -L: files/ links to the realm in keycloak/
rm -rf "$work/matura/ci" # values for this repository's own checks
values="$work/matura/values.yaml"
sed -i "s#^\( *repository: \)ghcr\.io/[^/ ]*/\(maturad\|matura-keycloak\)\b#\1ghcr.io/$owner/\2#" "$values"
for image in maturad matura-keycloak; do
    grep -qE "^ *repository: ghcr\.io/$owner/$image( |\$)" "$values" ||
        { echo "values.yaml does not name the image $image as expected" >&2 && exit 1; }
done
helm package "$work/matura" --version "$version" --app-version "$version" --destination "$out"
