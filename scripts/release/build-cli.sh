#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Cross-compiles the command-line tools a release publishes, matura and matura-conformance, for Linux, macOS and
# Windows on amd64 and arm64, and writes their checksums to checksums.txt beside them (needs go).
#
#   scripts/release/build-cli.sh <version> <commit> <output directory, new or empty>
#
# A file is named <command>-<version>-<os>-<arch>, with .exe for Windows.
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
version="${1:?usage: build-cli.sh <version> <commit> <output directory>}"
commit="${2:?commit}"
out="${3:?output directory}"
go="${GO:-go}"

mkdir -p "$out"
out="$(cd "$out" && pwd)"
[ -z "$(ls -A "$out")" ] || { echo "$out is not empty" >&2 && exit 1; }
ldflags="-s -w -X github.com/marunsct/Platform/internal/version.Version=$version"
ldflags="$ldflags -X github.com/marunsct/Platform/internal/version.Commit=$commit"
names=()
cd "$root"
for os in linux darwin windows; do
    for arch in amd64 arm64; do
        for command in matura matura-conformance; do
            name="$command-$version-$os-$arch"
            [ "$os" != windows ] || name="$name.exe"
            CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$go" build -buildvcs=false -trimpath -ldflags "$ldflags" \
                -o "$out/$name" "./cmd/$command"
            names+=("$name")
        done
    done
done
(cd "$out" && sha256sum "${names[@]}" >checksums.txt)
