#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Known vulnerabilities in the lock files that govulncheck and npm audit do not cover (osv-scanner, in a container):
# the Python SDK, the sample MCP server, the browser tests and the Keycloak extension's Maven project.
set -euo pipefail
cd "$(dirname "$0")/../.."
image=ghcr.io/google/osv-scanner:v2.7.1@sha256:a70ffffc2bfd33482953e5d6b64c6fcdb30239717a07b0f0d3ab2859ce3e4cde
# --no-resolve: of the Maven project, what its pom declares. The transitive ones are the Keycloak server's own
# libraries ("provided"; the extension's jar ships none), which are scanned in the built image (scan-images.sh).
docker run --rm -v "$PWD:/repo:ro" -w /repo "$image" scan source --config scripts/ci/osv-scanner.toml --no-resolve \
    -L sdk/python/uv.lock -L examples/mcp/uv.lock -L e2e/package-lock.json -L keycloak/extensions/pom.xml
