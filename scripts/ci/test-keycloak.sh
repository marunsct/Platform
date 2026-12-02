#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# The Go tests that need a real Keycloak with Matura's extension: starts the given image as a throwaway container and
# runs them against it. Needs go, docker, a Linux host (the container uses the host's network, so that Keycloak
# reaches the maturad a test serves) and MATURA_TEST_DATABASE_URL (a Postgres superuser).
#
#   scripts/ci/test-keycloak.sh <keycloak image> [container name]
set -euo pipefail
cd "$(dirname "$0")/../.."
image="${1:?usage: test-keycloak.sh <keycloak image> [container name]}"
name="${2:-matura-ci-keycloak}"
: "${MATURA_TEST_DATABASE_URL:?the tests of internal/api need a Postgres superuser URL}"
port="${MATURA_CI_KEYCLOAK_PORT:-8085}"
export MATURA_TEST_KEYCLOAK_URL="http://127.0.0.1:$port"
export MATURA_TEST_KEYCLOAK_MATURA_ADDR="127.0.0.1:${MATURA_CI_MATURA_PORT:-18007}"
export MATURA_TEST_KEYCLOAK_INTERNAL_TOKEN=matura-ci-internal-token-0123456789 # made up for this run

docker run -d --name "$name" --network host \
    -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin \
    -e MATURA_URL="http://$MATURA_TEST_KEYCLOAK_MATURA_ADDR" \
    -e MATURA_INTERNAL_TOKEN="$MATURA_TEST_KEYCLOAK_INTERNAL_TOKEN" \
    "$image" start-dev --http-host=127.0.0.1 --http-port="$port" >/dev/null
log="$(mktemp)"
trap 'docker rm -f -v "$name" >/dev/null 2>&1; rm -f "$log"' EXIT
if ! curl -fsS -o /dev/null --retry 90 --retry-delay 2 --retry-all-errors "$MATURA_TEST_KEYCLOAK_URL/realms/master" 2>/dev/null; then
    echo "Keycloak did not become ready" >&2
    docker logs "$name" 2>&1 | tail -n 30 >&2
    exit 1
fi

status=0
go test -count=1 -p 1 -v -run 'AgainstKeycloak|^TestRealmExportImports$' ./internal/keycloak ./internal/api >"$log" 2>&1 ||
    status=$?
grep -vE '^(=== |\{)' "$log" || true
# a test that skips itself would make this job pass while it checks nothing
passed="$(grep -c -- '^--- PASS' "$log" || true)"
if [ "$status" != 0 ] || grep -q -- '^--- SKIP' "$log" || [ "$passed" -lt 4 ]; then
    echo "expected the four Keycloak tests to run and pass; $passed passed" >&2
    docker logs "$name" 2>&1 | grep -E 'ERROR|WARN' | tail -n 20 >&2 || true
    exit 1
fi
