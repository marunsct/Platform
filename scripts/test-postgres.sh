#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Starts a throwaway Postgres for the integration tests and prints the URL to export:
#   eval "$(scripts/test-postgres.sh)"   then   make test
# Uses the local Postgres binaries (no Docker needed). Stop it with: scripts/test-postgres.sh stop
set -euo pipefail

DIR="${MATURA_TEST_PGDATA:-/tmp/matura-test-pg}"
PORT="${MATURA_TEST_PGPORT:-55432}"
BIN="$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -V | tail -1 || true)" # Debian and Ubuntu: not on the PATH
[ -n "$BIN" ] || BIN="$(dirname "$(command -v initdb || true)")"
if [ ! -x "$BIN/initdb" ]; then
  echo "scripts/test-postgres.sh: no PostgreSQL here: install PostgreSQL 16 (its initdb must be on the PATH, or" \
    "under /usr/lib/postgresql), or set MATURA_TEST_DATABASE_URL to a superuser of a server of your own and run go test" >&2
  exit 1
fi

as_pg() { if [ "$(id -u)" = 0 ]; then su postgres -s /bin/bash -c "$*"; else bash -c "$*"; fi; }
ctl() { as_pg "$BIN/pg_ctl -D $DIR $*" >/dev/null 2>&1; }

if [ "${1:-}" = stop ]; then
  ctl -m fast stop || true
  exit 0
fi

if [ ! -f "$DIR/PG_VERSION" ]; then
  mkdir -p "$DIR"
  if [ "$(id -u)" = 0 ]; then chown postgres "$DIR"; fi
  as_pg "$BIN/initdb -D $DIR -U postgres --auth=trust" >/dev/null
fi
ctl status || ctl "-o '-p $PORT -k /tmp -c listen_addresses=localhost' -l $DIR/log -w start" || true
# the server of $DIR, and not another one that has the port
if ! ctl status || ! "$BIN/pg_isready" -q -h localhost -p "$PORT"; then
  echo "scripts/test-postgres.sh: PostgreSQL does not answer on port $PORT: read $DIR/log (is the port taken? choose" \
    "another with MATURA_TEST_PGPORT)" >&2
  exit 1
fi
echo "export MATURA_TEST_DATABASE_URL=postgres://postgres@localhost:$PORT/postgres?sslmode=disable"
