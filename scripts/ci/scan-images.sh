#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Fails when a built image holds a vulnerability of high or critical severity that has a fix (Grype, in a container).
#
#   scripts/ci/scan-images.sh <local image>…
set -euo pipefail
cd "$(dirname "$0")/../.."
grype=anchore/grype:v0.122.1@sha256:661583704a253c0448ed63998b5ea2cd9d5a76ee71eedc4aed439b8ce3e93a1c
[ $# -gt 0 ] || { echo "usage: $0 <local image>…" >&2 && exit 2; }
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
failed=0
for image in "$@"; do
    echo "# $image"
    # as an archive: the scanner gets no access to the Docker daemon
    docker save -o "$tmp/image.tar" "$image"
    chmod 755 "$tmp" && chmod 644 "$tmp/image.tar"
    docker run --rm -v "$tmp:/scan:ro" -v "$PWD/scripts/ci/grype.yaml:/grype.yaml:ro" "$grype" \
        docker-archive:/scan/image.tar --config /grype.yaml --only-fixed --fail-on high || failed=1
done
exit $failed
