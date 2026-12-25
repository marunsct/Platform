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

[ "$("$here/changelog.sh" 1.2.0-rc.1)" = $'### Added\n- the thing' ] &&
    pass "or the notes of the version it leads to" || fail "or the notes of the version it leads to"

# this repository's own changelog, with the chart as the release commit will have it
real="$tmp/real"; mkdir -p "$real/deploy/helm"; cp -RL "$repo/deploy/helm/matura" "$real/deploy/helm/"
cp "$repo/CHANGELOG.md" "$real/"
next="$(sed -n 's/^## \([0-9][0-9.]*\).*/\1/p' "$real/CHANGELOG.md" | head -n1)"
sed -i "s/^version: .*/version: $next/; s/^appVersion: .*/appVersion: \"$next\"/" "$real/deploy/helm/matura/Chart.yaml"
for tag in "v$next-rc.1" "v$next"; do
    accepts "this repository could release $tag" env MATURA_RELEASE_ROOT="$real" "$here/check.sh" "$tag"
done

# GitHub takes 125,000 characters: a longer section is cut between two entries, never inside a code block
big="$tmp/big"; mkdir -p "$big"; cp -R "$tmp/root/deploy" "$big/"
{ printf '# Changelog\n\n## 1.2.0\n\n### Added\n'
  for i in $(seq 1700); do printf -- '- entry %s: %s\n  its second line\n  ```sh\n  - in a block\n  ```\n' "$i" "$(printf 'x%.0s' {1..70})"; done
} > "$big/CHANGELOG.md"
cut="$(MATURA_RELEASE_ROOT="$big" "$here/notes.sh" 1.2.0 Someone/Platform abc123)"
[ "$(wc -c < "$big/CHANGELOG.md")" -gt 200000 ] && [ "${#cut}" -lt 110000 ] && [ "${#cut}" -gt 90000 ] &&
    pass "a long section is cut" || fail "a long section is cut: ${#cut} characters"
grep -qF 'https://github.com/Someone/Platform/blob/v1.2.0/CHANGELOG.md' <<<"$cut" && pass "with a link to the rest" ||
    fail "with a link to the rest"
before="$(sed '/blob\/v1.2.0\/CHANGELOG.md/,$d' <<<"$cut" | sed '/^$/d' | tail -n1)"
[ "$before" = '  ```' ] && pass "after a whole entry" || fail "after a whole entry, not: $before"
grep -qF '## Artefacts' <<<"$cut" && pass "and what was published follows" || fail "and what was published follows"
accepts "such a release passes the check" env MATURA_RELEASE_ROOT="$big" "$here/check.sh" v1.2.0
sed 's/^cat <<NOTES$/head -c 130000 \/dev\/zero | tr "\\0" x; &/' "$here/notes.sh" > "$tmp/notes.sh"
cp "$here/changelog.sh" "$here/check.sh" "$tmp/"; chmod +x "$tmp"/*.sh
refuses "notes over GitHub's limit are refused before anything is published" "$tmp/check.sh" v1.2.0
! grep -qF 'blob/v1.2.0/CHANGELOG.md' <<<"$("$here/notes.sh" 1.2.0 Someone/Platform abc123)" &&
    pass "a short section is not cut" || fail "a short section is not cut"

notes="$("$here/notes.sh" 1.2.0 Someone/Platform abc123)"
for want in "- the thing" 'ghcr.io/someone/maturad:1.2.0' 'git tag sdk/go/v1.2.0 abc123' \
    'https://github.com/Someone/Platform/.github/workflows/release.yml@refs/tags/v1.2.0'; do
    grep -qF -- "$want" <<<"$notes" && pass "notes: $want" || fail "notes: $want"
done

for want in "ghcr.io/someone/matura-cli:1.2.0" 'checksums.txt.sigstore.json' 'matura-1.2.0-linux-amd64'; do
    grep -qF -- "$want" <<<"$notes" && pass "notes: $want" || fail "notes: $want"
done

# the command-line tools: every platform, named for it, with checksums. A stand-in for go records what it is asked for.
cat > "$tmp/go" <<'STUB'
#!/usr/bin/env bash
args="$*"
while [ $# -gt 1 ]; do [ "$1" != -o ] || out="$2"; shift; done
echo "GOOS=$GOOS GOARCH=$GOARCH CGO_ENABLED=$CGO_ENABLED $args" > "$out"
STUB
chmod +x "$tmp/go"
accepts "the command-line tools build" env GO="$tmp/go" "$here/build-cli.sh" 1.2.0 abc123 "$tmp/cli"
want="$(for os in linux darwin windows; do for arch in amd64 arm64; do for c in matura matura-conformance; do
    [ $os = windows ] && e=.exe || e=; echo "$c-1.2.0-$os-$arch$e"; done; done; done; echo checksums.txt)"
[ "$(ls -A "$tmp/cli" | LC_ALL=C sort)" = "$(LC_ALL=C sort <<<"$want")" ] && pass "twelve binaries and their checksums" ||
    fail "twelve binaries and their checksums"
accepts "the checksums match" bash -c "cd '$tmp/cli' && sha256sum --check --strict --quiet checksums.txt && [ \$(wc -l < checksums.txt) = 12 ]"
for want in 'GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 build' '-trimpath' 'internal/version.Version=1.2.0' \
    'internal/version.Commit=abc123' './cmd/matura-conformance'; do
    grep -qF -- "$want" "$tmp/cli/matura-conformance-1.2.0-darwin-arm64" && pass "built with $want" || fail "built with $want"
done
refuses "an output directory with files in it is refused" env GO="$tmp/go" "$here/build-cli.sh" 1.2.0 abc123 "$tmp/cli"
for command in matura matura-conformance; do
    grep -qF "COPY --chmod=0755 $command-\${VERSION}-linux-\${TARGETARCH} " "$here/cli.Dockerfile" &&
        pass "the image takes the $command binary by that name" || fail "the image takes the $command binary by that name"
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
for script in update_realm.py require_operator_second_factor.py; do
    tar -xzOf "$tmp/out/matura-1.2.0-rc.1.tgz" "matura/files/$script" 2>/dev/null | cmp -s - "$repo/keycloak/$script" &&
        pass "the package holds $script" || fail "the package holds $script"
done
[ "$(ls -A "$tmp/out")" = matura-1.2.0-rc.1.tgz ] && pass "only the package is left behind" || fail "only the package is left behind"

[ $failed -eq 0 ] && echo "all release checks passed" || echo "some release checks failed"
exit $failed
