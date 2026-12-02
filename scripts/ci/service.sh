#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Starts a service the tests need, with the image the Compose file pins, so that there is one place to update.
#
#   scripts/ci/service.sh postgres [name] [docker run options…]   password "postgres", 300 connections (the Go
#                                                                 packages' tests run in parallel)
#   scripts/ci/service.sh openfga [name] [docker run options…]    in-memory datastore, no authentication
#
# The default name is matura-ci-<service>; publish a port with an option such as -p 127.0.0.1:5432:5432.
# MATURA_CI_IMAGE runs that image instead, as the provisioner's tests do for another Postgres version.
set -euo pipefail
cd "$(dirname "$0")/../.."
service="${1:-}"
case "$service" in postgres | openfga) ;; *) echo "usage: $0 postgres|openfga [name] [docker run options…]" >&2 && exit 2 ;; esac
name="${2:-matura-ci-$service}"
shift "$(($# < 2 ? $# : 2))"
repo=$service
[ "$service" != openfga ] || repo=openfga/openfga
image="${MATURA_CI_IMAGE:-$(sed -n "s#^ *image: \($repo:[^ ]*\).*#\1#p" deploy/compose/compose.yaml | head -n1)}"
[ -n "$image" ] || { echo "no $repo image in deploy/compose/compose.yaml" >&2 && exit 1; }

# wait_for <command…>: until it succeeds, for at most a minute
wait_for() {
    local i
    for i in $(seq 60); do
        "$@" >/dev/null 2>&1 && return 0
        sleep 1
    done
    echo "$name did not become ready" >&2
    docker logs "$name" 2>&1 | tail -n 20 >&2
    return 1
}

if [ "$service" = postgres ]; then
    docker run -d --name "$name" -e POSTGRES_PASSWORD=postgres "$@" "$image" -c max_connections=300 >/dev/null
    # over TCP: during initialisation the server listens on the socket only
    wait_for docker exec "$name" pg_isready -h 127.0.0.1 -U postgres
else
    docker run -d --name "$name" "$@" "$image" run >/dev/null
    wait_for docker exec "$name" /usr/local/bin/grpc_health_probe -addr=127.0.0.1:8081
fi
echo "$name is ready ($image)"
