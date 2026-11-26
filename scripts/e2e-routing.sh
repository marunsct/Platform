#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Tenant database routing of the Python, Go and TypeScript SDKs against a real maturad, its provisioner and a real
# Postgres (scripts/e2e_sdk_routing.py says what is checked; docs/guide/end-to-end-tests.md).
#   scripts/e2e-routing.sh
# Needs Docker, uv, and Node 24 with npm. Go is used when installed (and ROUTING_GO_IMAGE is not set); otherwise the
# binaries are built in Docker.
# Linux: they run on this machine.
#
#   ROUTING_PG_PORT     port of the Postgres this script starts, default 27532
#   ROUTING_PG_IMAGE    its image, default the one the Compose file pins
#   ROUTING_PG_NAME     its container, default matura-routing-pg; removed afterwards
#   ROUTING_GO_IMAGE    image that builds without a local Go, default golang:<the version in go.mod>
#   ROUTING_GOCACHE, ROUTING_GOMODCACHE
#                       Docker volumes for that build, default matura-routing-gocache and matura-routing-gomod (kept)
#   ROUTING_SKIP        "go", "typescript" or "go typescript" to leave those SDKs out
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

port=${ROUTING_PG_PORT:-27532}
name=${ROUTING_PG_NAME:-matura-routing-pg}
skip=" ${ROUTING_SKIP:-} "
out="$root/e2e/.cache/routing"
step() { printf '\n== %s\n' "$*"; }

started=
builder=
cleanup() {
  status=$?
  [ -z "$builder" ] || docker rm -f "$builder" >/dev/null 2>&1 || true
  [ -z "$started" ] || docker rm -f -v "$name" >/dev/null 2>&1 || true
  exit $status
}
trap cleanup EXIT
trap 'exit 130' INT TERM

step "build maturad and the Go SDK's checks"
mkdir -p "$out"
build='CGO_ENABLED=0 go build -o "$1/maturad" ./cmd/maturad && cd sdk/go && CGO_ENABLED=0 go test -c -o "$1/sdk-go.test" .'
rm -f "$out/maturad" "$out/sdk-go.test"
if [ -z "${ROUTING_GO_IMAGE:-}" ] && command -v go >/dev/null; then
  sh -c "$build" sh "$out" || true
fi
# no Go here, or one that did not build (an unconfigured or confined snap, for one): build in Docker
if [ ! -x "$out/maturad" ] || [ ! -x "$out/sdk-go.test" ]; then
  image=${ROUTING_GO_IMAGE:-golang:$(sed -n 's/^go \([0-9]*\.[0-9]*\).*/\1/p' go.mod)}
  builder=$name-build
  docker rm -f "$builder" >/dev/null 2>&1 || true
  docker run --name "$builder" -v "$root":/src:ro -w /src \
    -v "${ROUTING_GOCACHE:-matura-routing-gocache}":/gocache -v "${ROUTING_GOMODCACHE:-matura-routing-gomod}":/gomod \
    -e GOCACHE=/gocache -e GOMODCACHE=/gomod -e GOFLAGS=-buildvcs=false \
    "$image" sh -c "mkdir /out && $build" sh /out
  docker cp "$builder:/out/maturad" "$out/maturad"
  docker cp "$builder:/out/sdk-go.test" "$out/sdk-go.test"
fi

extra=()
case $skip in *" go "*) ;; *) extra+=(--go "$out/sdk-go.test") ;; esac
case $skip in
  *" typescript "*) ;;
  *)
    step "TypeScript SDK dependencies"
    (cd sdk/typescript && npm ci --no-audit --no-fund)
    extra+=(--typescript)
    ;;
esac

step "Postgres on 127.0.0.1:$port"
MATURA_CI_IMAGE=${ROUTING_PG_IMAGE:-} scripts/ci/service.sh postgres "$name" -p "127.0.0.1:$port:5432"
started=1

step "checks"
uv run --project sdk/python --locked --extra postgres --extra migrate python scripts/e2e_sdk_routing.py \
  --postgres "postgres://postgres:postgres@127.0.0.1:$port/postgres" --maturad "$out/maturad" "${extra[@]}"
