#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Tenant database routing, cache helpers and (Python) Celery integration of the SDKs against a real maturad, its
# provisioner, a real Postgres and real Valkey (scripts/e2e_sdk_routing.py and e2e_sdk_cache.py say what is checked;
# docs/guide/end-to-end-tests.md).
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
#   ROUTING_VALKEY_IMAGE  image of the Valkey servers (default valkey/valkey:9-alpine; also valkey 8 or redis 7),
#                       containers <ROUTING_PG_NAME>-valkey and -valkey-cluster, removed afterwards
#   ROUTING_VALKEY_PORT   their ports: this one and the next, default 27533
#   ROUTING_SKIP        words to leave parts out: "go", "typescript" (those SDKs), "valkey" (the cache helpers)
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
valkeys=()
cleanup() {
  status=$?
  # started with --rm: stopping one removes it
  for v in "${valkeys[@]}"; do docker stop "$v" >/dev/null 2>&1 || true; done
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

case $skip in
  *" valkey "*) ;;
  *)
    image=${ROUTING_VALKEY_IMAGE:-valkey/valkey:9-alpine}
    case $image in *redis*) server=redis-server cli=redis-cli ;; *) server=valkey-server cli=valkey-cli ;; esac
    vport=${ROUTING_VALKEY_PORT:-27533}
    step "Valkey on 127.0.0.1:$vport, a cluster of one node on $((vport + 1))"
    acl="$out/users.acl"
    printf 'user default on >routing-admin ~* &* +@all\n' >"$acl"
    chmod 644 "$acl"
    for kind in valkey valkey-cluster; do
      v=$name-$kind p=$vport node=()
      if [ "$kind" = valkey-cluster ]; then
        # one node holding every slot, which announces the address it is published at
        p=$((vport + 1))
        node=(--cluster-enabled yes --cluster-announce-ip 127.0.0.1)
        case $image in *redis:8*) node+=(--cluster-bus-port-protected-mode no) ;; esac
      fi
      docker create --rm --name "$v" -p "127.0.0.1:$p:$p" "$image" "$server" --port "$p" --protected-mode no \
        --save "" --aclfile /data/users.acl "${node[@]}" >/dev/null
      valkeys+=("$v")
      docker cp "$acl" "$v:/data/users.acl"
      docker start "$v" >/dev/null
      run_cli() { docker exec "$v" "$cli" -p "$p" -a routing-admin --no-auth-warning "$@"; }
      ready() {
        for _ in $(seq 150); do
          if "$@" 2>/dev/null; then return 0; fi
          read -r -t 0.2 <> <(:) || true
        done
        echo "$v did not become ready" >&2
        return 1
      }
      pings() { run_cli ping | grep -q PONG; }
      ready pings
      if [ "$kind" = valkey-cluster ]; then
        run_cli cluster addslotsrange 0 16383 >/dev/null
        agreed() { run_cli cluster info | grep -q cluster_state:ok; }
        ready agreed
      fi
    done
    extra+=(--valkey "redis://default:routing-admin@127.0.0.1:$vport"
      --valkey-cluster "redis://default:routing-admin@127.0.0.1:$((vport + 1))")
    ;;
esac

step "checks"
uv run --project sdk/python --locked --extra postgres --extra migrate --extra cache --extra celery \
  python scripts/e2e_sdk_routing.py \
  --postgres "postgres://postgres:postgres@127.0.0.1:$port/postgres" --maturad "$out/maturad" "${extra[@]}"
