#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Tests the release scripts against throwaway copies of the files they read. Needs helm.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
repo="$here/../.."
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failed=0
pass() { echo "ok    $1"; }
fail() { echo "FAIL  $1"; failed=1; }
accepts() { local what=$1; shift; if "$@" >/dev/null 2>&1; then pass "$what"; else fail "$what"; fi; }
refuses() { local what=$1; shift; if "$@" >/dev/null 2>&1; then fail "$what"; else pass "$what"; fi; }

mkdir -p "$tmp/root/deploy/helm"
cp -RL "$repo/deploy/helm/matura" "$tmp/root/deploy/helm/"
sed -i 's/^version: .*/version: 1.2.0/; s/^appVersion: .*/appVersion: "1.2.0"/' "$tmp/root/deploy/helm/matura/Chart.yaml"
cat > "$tmp/root/CHANGELOG.md" <<'LOG'
# Changelog

## Unreleased

- not yet released

## [1.2.0] - 2027-01-02

### Added
- the thing

## 1.1.0

- the earlier thing
LOG
export MATURA_RELEASE_ROOT="$tmp/root"

accepts "a release tag" "$here/check.sh" v1.2.0
[ "$("$here/check.sh" v1.2.0 2>/dev/null)" = $'version=1.2.0\nprerelease=false' ] && pass "its facts" || fail "its facts"
[ "$("$here/check.sh" v1.2.0-rc.1 2>/dev/null)" = $'version=1.2.0-rc.1\nprerelease=true' ] &&
    pass "a pre-release tag" || fail "a pre-release tag"
for tag in 1.2.0 v1.2 v01.2.0 v1.2.0+build v1.2.0- 'v1.2.0-rc 1' sdk/go/v1.2.0 ''; do
    refuses "the tag '$tag' is refused" "$here/check.sh" "$tag"
done
refuses "a tag the chart does not name is refused" "$here/check.sh" v1.1.0
refuses "a release without notes is refused" "$here/changelog.sh" 1.3.0
[ "$("$here/changelog.sh" 1.2.0)" = $'### Added\n- the thing' ] && pass "only its own section" || fail "only its own section"
[ "$("$here/changelog.sh" 1.1.0)" = "- the earlier thing" ] && pass "the last section" || fail "the last section"
[ "$("$here/changelog.sh" 1.3.0-rc.1)" = "- not yet released" ] &&
    pass "a pre-release takes Unreleased" || fail "a pre-release takes Unreleased"

notes="$("$here/notes.sh" 1.2.0 Someone/Platform abc123)"
for want in "- the thing" 'ghcr.io/someone/maturad:1.2.0' 'git tag sdk/go/v1.2.0 abc123' \
    'https://github.com/Someone/Platform/.github/workflows/release.yml@refs/tags/v1.2.0'; do
    grep -qF -- "$want" <<<"$notes" && pass "notes: $want" || fail "notes: $want"
done

accepts "the chart packages" "$here/package-chart.sh" 1.2.0-rc.1 SomeOne "$tmp/out"
rendered="$(helm template matura "$tmp/out/matura-1.2.0-rc.1.tgz" -f "$repo/deploy/helm/matura/ci/values.yaml" 2>&1)"
for want in 'ghcr.io/someone/maturad:1.2.0-rc.1' 'ghcr.io/someone/matura-keycloak:1.2.0-rc.1'; do
    grep -qF -- "$want" <<<"$rendered" && pass "the packaged chart installs $want" ||
        fail "the packaged chart installs $want"
done
if grep -qF 'kind: Deployment' <<<"$rendered" && ! grep -qF 'ghcr.io/marunsct/' <<<"$rendered"; then
    pass "no other owner's image is left"
else fail "no other owner's image is left"; fi
helm show chart "$tmp/out/matura-1.2.0-rc.1.tgz" 2>/dev/null | grep -qx 'version: 1.2.0-rc.1' &&
    pass "the chart has the release's version" || fail "the chart has the release's version"
tar -xzOf "$tmp/out/matura-1.2.0-rc.1.tgz" matura/files/matura-realm.json 2>/dev/null |
    cmp -s - "$repo/keycloak/realm/matura-realm.json" && pass "the package holds the realm" || fail "the package holds the realm"
[ "$(ls -A "$tmp/out")" = matura-1.2.0-rc.1.tgz ] && pass "only the package is left behind" || fail "only the package is left behind"

[ $failed -eq 0 ] && echo "all release checks passed" || echo "some release checks failed"
exit $failed
