#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Looks for secrets in the commits of this repository (gitleaks, in a container). Values are never printed.
#
#   scripts/ci/secrets.sh                      every commit
#   scripts/ci/secrets.sh <base>..<head>       the commits of a pull request
set -euo pipefail
cd "$(dirname "$0")/../.."
image=ghcr.io/gitleaks/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f
args=()
if [ -n "${1:-}" ]; then
    [[ "$1" =~ ^[0-9a-f]{40}\.\.[0-9a-f]{40}$ ]] || { echo "give a range of two full commit ids, got '$1'" >&2 && exit 2; }
    args+=("--log-opts=$1")
fi
docker run --rm --network none -v "$PWD:/repo:ro" -w /repo \
    -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0=/repo "$image" \
    git --no-banner --redact --verbose --config scripts/ci/gitleaks.toml \
    --gitleaks-ignore-path scripts/ci/gitleaksignore "${args[@]}" /repo
