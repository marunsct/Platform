#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Decides whether a tag may be released, and prints the release's facts as key=value lines (for $GITHUB_OUTPUT).
#
#   scripts/release/check.sh v1.0.0[-rc.1]
#
# The tag is v<major>.<minor>.<patch> with an optional pre-release suffix. The chart's version and appVersion must name
# the same <major>.<minor>.<patch>, and CHANGELOG.md must have notes for the release (see notes.sh) that GitHub accepts:
# it is the last step of a release, after the images and the chart are public.
set -euo pipefail
here="$(dirname "$0")"
root="${MATURA_RELEASE_ROOT:-$here/../..}"
die() { echo "release check: $1" >&2 && exit 1; }

tag="${1:-}"
number='(0|[1-9][0-9]*)'
[[ "$tag" =~ ^v$number\.$number\.$number(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$ ]] ||
    die "'$tag' is not a release tag: use vX.Y.Z or vX.Y.Z-rc.1 (no build metadata)"
version="${tag#v}"
base="${version%%-*}"
prerelease=false
[ "$version" = "$base" ] || prerelease=true

for key in version appVersion; do
    got="$(sed -n "s/^$key: *\"\{0,1\}\([^\"# ]*\)\"\{0,1\}.*/\1/p" "$root/deploy/helm/matura/Chart.yaml")"
    [ "${got%%-*}" = "$base" ] ||
        die "deploy/helm/matura/Chart.yaml has $key '$got'; set it to $base in the release commit"
done

MATURA_RELEASE_ROOT="$root" "$here/changelog.sh" "$version" >/dev/null || die "CHANGELOG.md has no notes for $version"
size="$(MATURA_RELEASE_ROOT="$root" "$here/notes.sh" "$version" "${GITHUB_REPOSITORY:-owner/repository}" \
    "${GITHUB_SHA:-0000000000000000000000000000000000000000}" | wc -m)"
[ "$size" -le 125000 ] || die "the release notes have $size characters, and GitHub takes 125000: shorten them (notes.sh)"

echo "version=$version"
echo "prerelease=$prerelease"
