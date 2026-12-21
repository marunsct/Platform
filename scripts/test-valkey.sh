#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Starts throwaway Valkey (or Redis) servers in Docker for the integration tests and prints what to export:
#   eval "$(scripts/test-valkey.sh)"   then   make test
# Stop them with: scripts/test-valkey.sh stop
#
# Without the variables the Valkey tests are skipped. Settings:
#   MATURA_TEST_VALKEY_IMAGE    default valkey/valkey:9-alpine; also valkey/valkey:8-alpine, redis:7-alpine
#   MATURA_TEST_VALKEY_NAME     prefix of the container names (default matura-test-valkey)
#   MATURA_TEST_VALKEY_NETWORK  a Docker network to join, for tests that run in a container on it; without it the
#                               servers use the host's network (Linux) on ports from MATURA_TEST_VALKEY_PORT (46379).
#                               A cluster node also listens 10000 above its own port, so the eighth one has to stay at
#                               55535 or below.
set -euo pipefail

IMAGE="${MATURA_TEST_VALKEY_IMAGE:-valkey/valkey:9-alpine}"
NAME="${MATURA_TEST_VALKEY_NAME:-matura-test-valkey}"
NET="${MATURA_TEST_VALKEY_NETWORK:-}"
BASE="${MATURA_TEST_VALKEY_PORT:-46379}"
PASSWORD=matura-test-admin
SERVERS=(main bare primary replica cluster1 cluster2 cluster3 cluster4)
case "$IMAGE" in *redis*) SERVER=redis-server CLI=redis-cli ;; *) SERVER=valkey-server CLI=valkey-cli ;; esac

if [ "${1:-}" = stop ]; then
  for s in "${SERVERS[@]}"; do docker stop "$NAME-$s" >/dev/null 2>&1 || true; done
  exit 0
fi

address() { # server index
  if [ -n "$NET" ]; then echo "$NAME-$1 6379"; else echo "127.0.0.1 $((BASE + $2))"; fi
}

users="$(mktemp)"
trap 'unlink "$users"' EXIT
printf 'user default on >%s ~* &* +@all\n' "$PASSWORD" >"$users"
chmod 644 "$users"

start() { # server index acl(yes|no) args...
  local s="$1" i="$2" acl="$3" host port
  shift 3
  read -r host port <<<"$(address "$s" "$i")"
  local run=(--rm --name "$NAME-$s") args=(--port "$port" --protected-mode no --save "")
  if [ -n "$NET" ]; then run+=(--network "$NET"); else run+=(--network host); fi
  [ "$acl" = yes ] && args+=(--aclfile /data/users.acl)
  docker create "${run[@]}" "$IMAGE" "$SERVER" "${args[@]}" "$@" >/dev/null
  [ "$acl" = yes ] && docker cp "$users" "$NAME-$s:/data/users.acl" >/dev/null
  docker start "$NAME-$s" >/dev/null
}

cli() { # server index args...
  local s="$1" i="$2" host port
  shift 2
  read -r host port <<<"$(address "$s" "$i")"
  docker exec "$NAME-$s" "$CLI" -p "$port" -a "$PASSWORD" --no-auth-warning "$@"
}

# until_ok retries a command for up to 30 s
until_ok() {
  for _ in $(seq 150); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    read -r -t 0.2 <> <(:) || true
  done
  echo "timed out: $*" >&2
  return 1
}

announce() { # server index: what a node tells others to connect to
  local host port
  read -r host port <<<"$(address "$1" "$2")"
  if [ -n "$NET" ]; then
    docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$NAME-$1"
  else
    echo "$host"
  fi
}

start main 0 yes
start bare 1 no
read -r phost pport <<<"$(address primary 2)"
start primary 2 yes --masterauth "$PASSWORD"
extra=()
[ -z "$NET" ] && extra=(--replica-announce-ip 127.0.0.1)
start replica 3 yes --masterauth "$PASSWORD" --replicaof "$phost" "$pport" "${extra[@]}"
for n in 1 2 3 4; do
  extra=()
  [ -z "$NET" ] && extra=(--cluster-announce-ip 127.0.0.1)
  # Redis 8 wants to hear that its cluster bus, unauthenticated without TLS, is only reachable by trusted hosts
  case "$IMAGE" in *redis:8*) extra+=(--cluster-bus-port-protected-mode no) ;; esac
  start "cluster$n" $((3 + n)) yes --cluster-enabled yes --masterauth "$PASSWORD" "${extra[@]}"
done

until_ok cli main 0 ping
until_ok docker exec "$NAME-bare" "$CLI" -p "$(address bare 1 | cut -d' ' -f2)" ping
until_ok cli primary 2 ping
until_ok cli replica 3 ping
for n in 1 2 3 4; do until_ok cli "cluster$n" $((3 + n)) ping; done
replicated() { cli replica 3 info replication | grep -q master_link_status:up; }
until_ok replicated

# three primaries, then a replica of the first
nodes=()
for n in 1 2 3; do
  read -r _ port <<<"$(address "cluster$n" $((3 + n)))"
  nodes+=("$(announce "cluster$n" $((3 + n))):$port")
done
cli cluster1 4 --cluster create "${nodes[@]}" --cluster-yes >&2
agreed() { cli "cluster$1" $((3 + $1)) cluster info | grep -q cluster_state:ok; }
for n in 1 2 3; do until_ok agreed "$n"; done
read -r _ port <<<"$(address cluster4 7)"
cli cluster1 4 --cluster add-node "$(announce cluster4 7):$port" "${nodes[0]}" --cluster-slave >&2
joined() { cli cluster4 7 info replication | grep -q master_link_status:up; }
until_ok joined

url() { local host port; read -r host port <<<"$(address "$1" "$2")"; echo "redis://default:$PASSWORD@$host:$port"; }
echo "export MATURA_TEST_VALKEY_URL=$(url main 0)"
echo "export MATURA_TEST_VALKEY_BARE_URL=$(url bare 1)"
echo "export MATURA_TEST_VALKEY_REPLICATED_URL=$(url primary 2)"
echo "export MATURA_TEST_VALKEY_CLUSTER_URL=$(url cluster1 4)"
