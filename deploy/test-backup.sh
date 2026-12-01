#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Checks scripts/backup.sh against a real Postgres and OpenFGA (throwaway containers): a permission tuple written
# before the backup survives restore-test and a real restore. Needs docker, curl and python3. BACKUP_TEST_SUFFIX is
# added to its container and network names, BACKUP_TEST_PORT is OpenFGA's port on this machine (default 16904).
set -euo pipefail
cd "$(dirname "$0")/.."
n=matura-deploytest-backup${BACKUP_TEST_SUFFIX:-} port=${BACKUP_TEST_PORT:-16904}
cleanup() { docker rm -f -v $n-pg $n-fga >/dev/null 2>&1 || true; docker network rm $n >/dev/null 2>&1 || true; }
trap cleanup EXIT; cleanup
docker network create $n >/dev/null
docker run -d --name $n-pg --network $n -e POSTGRES_PASSWORD=postgres-dev \
  -v "$PWD/deploy/compose/init-db.sql:/docker-entrypoint-initdb.d/init-db.sql:ro" -v "$PWD/scripts:/scripts:ro" "$(sed -n 's/.*image: \(postgres:[^ ]*\).*/\1/p' deploy/compose/compose.yaml | head -n1)" >/dev/null
until docker exec $n-pg pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; do read -t 1 <> <(:) || true; done
image=$(sed -n 's/.*image: \(openfga\/openfga:[^ ]*\).*/\1/p' deploy/compose/compose.yaml | head -n1)
fga() { # fga <database>: (re)starts OpenFGA on it
  docker rm -f $n-fga >/dev/null 2>&1 || true
  docker run -d --name $n-fga --network $n -p 127.0.0.1:$port:8080 -e OPENFGA_DATASTORE_ENGINE=postgres \
    -e OPENFGA_DATASTORE_URI="postgres://openfga:openfga-dev@$n-pg:5432/$1?sslmode=disable" "$image" run >/dev/null
  until curl -fsS 127.0.0.1:$port/healthz >/dev/null 2>&1; do read -t 1 <> <(:) || true; done
}
post() { curl -fsS -X POST -H 'Content-Type: application/json' "127.0.0.1:$port$1" -d "$2"; }
json() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"; }
docker run --rm --network $n -e OPENFGA_DATASTORE_ENGINE=postgres \
  -e OPENFGA_DATASTORE_URI="postgres://openfga:openfga-dev@$n-pg:5432/openfga?sslmode=disable" "$image" migrate >/dev/null 2>&1
fga openfga
store=$(post /stores '{"name":"matura"}' | json id)
post "/stores/$store/authorization-models" '{"schema_version":"1.1","type_definitions":[{"type":"user"},
  {"type":"doc","relations":{"reader":{"this":{}}},"metadata":{"relations":{"reader":{"directly_related_user_types":[{"type":"user"}]}}}}]}' >/dev/null
tuple='{"user":"user:ana","relation":"reader","object":"doc:before-backup"}'
post "/stores/$store/write" "{\"writes\":{\"tuple_keys\":[$tuple]}}" >/dev/null

backup() { docker exec -e MATURA_BACKUP_URL="${url:-postgres://postgres:postgres-dev@127.0.0.1:5432}" \
  ${dbs:+-e MATURA_BACKUP_DATABASES="$dbs"} $n-pg bash /scripts/backup.sh "$@"; }
backup backup /tmp/b
docker exec $n-pg test -s /tmp/b/openfga.dump || { echo "FAIL R11 the backup has no OpenFGA dump"; exit 1; }
docker exec $n-pg grep -qE '^public\.tuple 1$' /tmp/b/openfga.counts || { echo "FAIL R11 the tuple is not counted"; exit 1; }
out=$(backup restore-test /tmp/b); echo "$out"
grep -q 'openfga: restored, row counts match' <<<"$out" || { echo "FAIL R11 restore-test does not cover OpenFGA"; exit 1; }

# a real restore into an empty database, as its owner; OpenFGA on it still allows what the tuple allows
post "/stores/$store/write" "{\"deletes\":{\"tuple_keys\":[$tuple]}}" >/dev/null
docker rm -f $n-fga >/dev/null
docker exec $n-pg psql -qU postgres -c 'CREATE DATABASE openfga_restored OWNER openfga'
url=postgres://openfga:openfga-dev@127.0.0.1:5432 backup restore /tmp/b openfga openfga_restored
fga openfga_restored
[ "$(post "/stores/$store/check" "{\"tuple_key\":$tuple}" | json allowed)" = True ] ||
  { echo "FAIL R11 the restored OpenFGA does not know the tuple"; exit 1; }
echo "ok    R11 a tuple written before the backup is restored"

# an installation without OpenFGA still backs up; a database asked for by name must exist
docker rm -f $n-fga >/dev/null
docker exec $n-pg psql -qU postgres -c 'DROP DATABASE openfga'
backup backup /tmp/c
backup restore-test /tmp/c >/dev/null
echo "ok    R11 without an openfga database the other two are backed up and restored"
if dbs="matura keycloak openfga" backup backup /tmp/d >/dev/null 2>&1; then
  echo "FAIL R11 a database named in MATURA_BACKUP_DATABASES is silently skipped"; exit 1; fi
echo "ok    R11 a database named in MATURA_BACKUP_DATABASES must exist"
