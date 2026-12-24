#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Checks scripts/backup.sh against a real Postgres and OpenFGA (throwaway containers): a permission tuple written
# before the backup survives restore-test and a real restore; rows written during a backup do not fail restore-test;
# encrypted and signed backups restore, altered ones are refused. Needs docker, curl and python3. BACKUP_TEST_SUFFIX is
# added to its container and network names, BACKUP_TEST_PORT is OpenFGA's port on this machine (default 16904).
set -euo pipefail
cd "$(dirname "$0")/.."
n=matura-deploytest-backup${BACKUP_TEST_SUFFIX:-} port=${BACKUP_TEST_PORT:-16904}
cleanup() { docker rm -f -v $n-pg $n-fga $n-bare >/dev/null 2>&1 || true; docker network rm $n >/dev/null 2>&1 || true; }
trap cleanup EXIT; cleanup
docker network create $n >/dev/null
postgres=$(sed -n 's/.*image: \(postgres:[^ ]*\).*/\1/p' deploy/compose/compose.yaml | head -n1)
# --init: the script runs beside this server, so Postgres must not be the process that adopts GPG's helpers
docker run -d --init --name $n-pg --network $n --memory 512m --tmpfs /small:size=1m -e POSTGRES_PASSWORD=postgres-dev \
  -v "$PWD/deploy/compose/init-db.sql:/docker-entrypoint-initdb.d/init-db.sql:ro" -v "$PWD/scripts:/scripts:ro" "$postgres" >/dev/null
until docker exec $n-pg pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; do read -t 1 <> <(:) || true; done
image=$(sed -n 's/.*image: \(openfga\/openfga:[^ ]*\).*/\1/p' deploy/compose/compose.yaml | head -n1)
fga() { # fga <database>: (re)starts OpenFGA on it
  docker rm -f $n-fga >/dev/null 2>&1 || true
  docker run -d --name $n-fga --network $n --memory 256m -p 127.0.0.1:$port:8080 -e OPENFGA_DATASTORE_ENGINE=postgres \
    -e OPENFGA_DATASTORE_URI="postgres://openfga:openfga-dev@$n-pg:5432/$1?sslmode=disable" "$image" run >/dev/null
  until curl -fsS 127.0.0.1:$port/healthz >/dev/null 2>&1; do read -t 1 <> <(:) || true; done
}
post() { curl -fsS -X POST -H 'Content-Type: application/json' "127.0.0.1:$port$1" -d "$2"; }
json() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"; }
docker run --rm --name $n-fga --network $n --memory 256m -e OPENFGA_DATASTORE_ENGINE=postgres \
  -e OPENFGA_DATASTORE_URI="postgres://openfga:openfga-dev@$n-pg:5432/openfga?sslmode=disable" "$image" migrate >/dev/null 2>&1
fga openfga
store=$(post /stores '{"name":"matura"}' | json id)
post "/stores/$store/authorization-models" '{"schema_version":"1.1","type_definitions":[{"type":"user"},
  {"type":"doc","relations":{"reader":{"this":{}}},"metadata":{"relations":{"reader":{"directly_related_user_types":[{"type":"user"}]}}}}]}' >/dev/null
tuple='{"user":"user:ana","relation":"reader","object":"doc:before-backup"}'
post "/stores/$store/write" "{\"writes\":{\"tuple_keys\":[$tuple]}}" >/dev/null

extra=() # more options for docker exec
backup() { docker exec -e MATURA_BACKUP_URL="${url:-postgres://postgres:postgres-dev@127.0.0.1:5432}" \
  ${dbs:+-e MATURA_BACKUP_DATABASES="$dbs"} "${extra[@]}" $n-pg bash /scripts/backup.sh "$@"; }
in_pg() { docker exec $n-pg bash -ec "$1"; }
fail() { echo "FAIL $1"; exit 1; }
# passes <what> <backup.sh args…>; refused <what> <text it must say> <backup.sh args…>
passes() { local what=$1 out; shift; out=$(backup "$@" 2>&1) || { echo "$out"; fail "$what"; }; echo "ok    $what"; }
refused() {
  local what=$1 want=$2 out; shift 2
  if out=$(backup "$@" 2>&1); then echo "$out"; fail "$what: it succeeded"; fi
  grep -qF -- "$want" <<<"$out" || { echo "$out"; fail "$what: wrong message"; }
  echo "ok    $what"
}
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

# E8: the databases are dumped matura first (a Matura row never names a Keycloak account newer than keycloak's dump),
# each with its snapshot's time and WAL position in the manifest
manifest=$(docker exec $n-pg cat /tmp/b/manifest.json)
python3 -I -c 'import json,sys; m=json.loads(sys.argv[1]); d=m["dumps"]
assert [x["database"] for x in d]==["matura","keycloak","openfga"], d
assert all(x["started_at"].endswith("Z") and "/" in x["lsn"] for x in d), d
assert [x["started_at"] for x in d]==sorted(x["started_at"] for x in d), d
assert m["encryption"]=="none" and m["signed"] is False and m["created_at"], m' "$manifest" ||
  fail "E8 the manifest does not record each dump's order, time and WAL position: $manifest"
echo "ok    E8 matura is dumped first; the manifest records each dump's time and WAL position"
[ "$(in_pg 'stat -c %a /tmp/c/matura.dump')" = 600 ] || fail "E8 a dump is readable by others"
echo "ok    E8 dumps are readable by their owner only"
url='postgres://postgres:postgres-dev@127.0.0.1:5432?sslmode=disable' passes "E8 parameters stay after the database" \
  backup /tmp/params

# E8: rows written while the backup runs (here: right after each dump) do not make restore-test fail
in_pg 'psql -qU postgres -d matura -c "CREATE TABLE during_backup (id serial)"
mkdir -p /tmp/shim; cat > /tmp/shim/pg_dump <<"SH"
#!/bin/bash
PATH="${PATH#/tmp/shim:}"
pg_dump "$@" || exit
psql -qU postgres -d matura -c "INSERT INTO during_backup DEFAULT VALUES" >&2
SH
chmod +x /tmp/shim/pg_dump'
extra=(-e "PATH=/tmp/shim:$(in_pg 'echo $PATH')")
backup backup /tmp/live >/dev/null
extra=()
[ "$(in_pg 'psql -qAtU postgres -d matura -c "SELECT count(*) FROM during_backup"')" != 0 ] || fail "E8 the shim did not run"
passes "E8 rows written during the backup do not fail restore-test" restore-test /tmp/live

# E8: encrypted (GPG, which the postgres images have) and signed
in_pg 'mkdir -m 700 /tmp/keys /tmp/keys/g; cd /tmp/keys
gpg --homedir g --batch --quiet --passphrase "" --quick-generate-key backup@test.invalid future-default default never 2>/dev/null
gpg --homedir g --armor --export > backup.pub; gpg --homedir g --batch --armor --export-secret-keys > backup.sec
gpgconf --homedir g --kill all
for k in sign other; do openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out $k.pem 2>/dev/null; done
openssl pkey -in sign.pem -pubout -out verify.pem; openssl pkey -in other.pem -pubout -out other.pub'
enc=(-e MATURA_BACKUP_RECIPIENT=/tmp/keys/backup.pub -e MATURA_BACKUP_SIGNING_KEY=/tmp/keys/sign.pem)
ver=(-e MATURA_BACKUP_VERIFY_KEY=/tmp/keys/verify.pem)
dec=(-e MATURA_BACKUP_IDENTITY=/tmp/keys/backup.sec "${ver[@]}")
in_pg 'mkdir -p /tmp/enc; echo old > /tmp/enc/matura.dump' # a plain dump an earlier run left
extra=("${enc[@]}"); passes "E8 an encrypted, signed backup" backup /tmp/enc
in_pg 'cd /tmp/enc; test -s matura.dump.gpg -a -s keycloak.dump.gpg -a -s SHA256SUMS.sig
test -z "$(ls ./*.dump 2>/dev/null)"; for f in *.dump.gpg; do test "$(head -c 5 "$f")" != PGDMP; done' ||
  fail "E8 the encrypted backup holds a plain dump"
echo "ok    E8 no plain dump is written"
extra=("${ver[@]}"); passes "E8 verify checks the signature" verify /tmp/enc
refused "E8 restore-test needs the identity" "MATURA_BACKUP_IDENTITY" restore-test /tmp/enc
extra=("${dec[@]}"); passes "E8 an encrypted backup passes restore-test" restore-test /tmp/enc
in_pg 'psql -qU postgres -c "CREATE DATABASE matura_restored"'
passes "E8 an encrypted dump restores" restore /tmp/enc matura matura_restored
[ "$(in_pg 'psql -qAtU postgres -d matura_restored -c "SELECT count(*) > 0 FROM during_backup"')" = t ] ||
  fail "E8 the restored database lacks its rows"
extra=(-e MATURA_BACKUP_RECIPIENT=nobody@test.invalid)
refused "E8 an unknown recipient stops the backup" "cannot encrypt" backup /tmp/norecipient
in_pg 'test -z "$(ls /tmp/norecipient 2>/dev/null)"' || fail "E8 a dump was written without its recipient"

# E8: an altered backup is refused; recomputed sums do not help against the signature
tamper() { in_pg "rm -rf /tmp/t; cp -r /tmp/enc /tmp/t; cd /tmp/t; $1"; }
resum='sha256sum ./*.dump.gpg ./*.counts ./manifest.json > SHA256SUMS'
extra=("${dec[@]}")
tamper 'printf x >> matura.dump.gpg'
refused "E8 a tampered dump fails verify" "FAILED" verify /tmp/t
tamper "printf x >> matura.dump.gpg; $resum"
refused "E8 a tampered dump with new sums fails verify" "signature does not match" verify /tmp/t
refused "E8 and is not restored" "signature does not match" restore /tmp/t matura matura_restored
refused "E8 and fails restore-test" "do not match" restore-test /tmp/t
tamper "rm SHA256SUMS.sig; $resum"
refused "E8 an unsigned backup is refused when a key is given" "not signed" verify /tmp/t
tamper 'echo x > extra.counts'
refused "E8 a file the sums leave out is refused" "not in SHA256SUMS" verify /tmp/t
tamper 'sed -i "s/matura keycloak openfga/matura/;s/matura keycloak\"/matura\"/" manifest.json'
refused "E8 an altered manifest fails verify" "manifest.json" verify /tmp/t
extra=(-e MATURA_BACKUP_VERIFY_KEY=/tmp/keys/other.pub)
refused "E8 another key's signature is refused" "signature does not match" verify /tmp/enc

# E8: --report works where there is no curl (the postgres images), and a stale backup fails restore-test
in_pg '! command -v curl' >/dev/null || echo "note  the image has curl: the report without it is not covered"
listen() { docker exec -d $n-pg bash -c 'rm -f /tmp/report; exec perl -MIO::Socket::IP -e '\''
  my $l = IO::Socket::IP->new(LocalHost => "127.0.0.1", LocalPort => 6001, Listen => 1, ReuseAddr => 1) or die;
  my $c = $l->accept; my ($head, $len) = ("", 0);
  while (my $line = <$c>) { $head .= $line; $len = $1 if $line =~ /^content-length: (\d+)/i; last if $line eq "\r\n" }
  read $c, my $body, $len; print $c "HTTP/1.1 201 Created\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";
  open my $f, ">", "/tmp/report.tmp"; print $f $head, $body; close $f; rename "/tmp/report.tmp", "/tmp/report"'\'
  until in_pg 'grep -q ":1771 .* 0A " /proc/net/tcp' 2>/dev/null; do read -t 1 <> <(:) || true; done; }
in_pg 'rm -rf /tmp/old; cp -r /tmp/live /tmp/old; cd /tmp/old
sed -i "s/\"created_at\":\"[^\"]*\"/\"created_at\":\"2020-01-01T00:00:00Z\"/" manifest.json
sha256sum ./*.dump ./*.counts ./manifest.json > SHA256SUMS'
listen
extra=(-e MATURA_BACKUP_MAX_AGE_HOURS=48 -e MATURA_TOKEN=mop_made-up)
refused "E8 a backup older than the limit fails restore-test" "older than 48 hours" \
  restore-test /tmp/old --report http://127.0.0.1:6001
in_pg 'until test -f /tmp/report; do read -t 1 <> <(:) || true; done
grep -q "^POST /admin/v1/evidence " /tmp/report; grep -q "^Authorization: Bearer mop_made-up" /tmp/report
grep -q "\"passed\":false" /tmp/report; grep -q "\"age\":\"older than 48 hours\"" /tmp/report' ||
  fail "E8 the failed result is not reported: $(in_pg 'cat /tmp/report' || true)"
echo "ok    E8 the result is reported without curl"
passes "E8 a fresh backup is within the limit" restore-test /tmp/live
extra=()

# E8: what the CronJobs use: the newest complete backup, and pruning that never removes it
in_pg 'mkdir -p /tmp/root/{2020-01-01,2020-02-01T010000Z,2020-03-01T010000Z,keep-me}
touch /tmp/root/2020-01-01/SHA256SUMS /tmp/root/2020-02-01T010000Z/SHA256SUMS'
[ "$(backup latest /tmp/root)" = /tmp/root/2020-02-01T010000Z ] || fail "E8 latest picks an incomplete backup"
backup prune /tmp/root 35 >/dev/null
[ "$(in_pg 'ls /tmp/root | tr "\n" " "')" = "2020-02-01T010000Z keep-me " ] ||
  fail "E8 prune kept or removed the wrong directories: $(in_pg 'ls /tmp/root')"
recent=$(date -u +%Y-%m-%dT%H%M%SZ)
in_pg "mkdir /tmp/root/$recent /tmp/root/2019-01-01; touch /tmp/root/$recent/SHA256SUMS"
backup prune /tmp/root 35 >/dev/null
[ "$(in_pg 'ls /tmp/root | tr "\n" " "')" = "$recent keep-me " ] || fail "E8 prune by age: $(in_pg 'ls /tmp/root')"
echo "ok    E8 latest and prune: the newest complete backup stays, older dated ones go"

# S27: a backup that was cut off leaves nothing behind, and prune removes what a killed one left
in_pg "mkdir /tmp/root/2020-05-05T010000Z; touch -d '3 days ago' /tmp/root/2020-05-05T010000Z"
for when in '3 days' '5 hours'; do
  killed=$(date -u -d "$when ago" +%Y-%m-%dT%H%M%SZ)
  in_pg "mkdir /tmp/root/$killed; touch -d '$when ago' /tmp/root/$killed/matura.dump /tmp/root/$killed"
done
copied=$(date -u -d '4 days ago' +%Y-%m-%d)
in_pg "mkdir /tmp/root/$copied; touch /tmp/root/$copied/matura.dump" # an old name, but something still writes there
backup prune /tmp/root 35 >/dev/null
want=$(printf '%s\n' "$recent" "$copied" "$killed" keep-me | LC_ALL=C sort | tr '\n' ' ')
[ "$(in_pg 'ls /tmp/root | LC_ALL=C sort | tr "\n" " "')" = "$want" ] ||
  fail "S27 prune and incomplete backups: $(in_pg 'ls /tmp/root'), want $want"
echo "ok    S27 prune removes incomplete backups a day old, not one that is being written"
in_pg 'head -c 2M /dev/zero > /small/fill 2>/dev/null || true'
if out=$(backup backup /small/2026-01-01 2>&1); then echo "$out"; fail "S27 a backup to a full volume succeeded"; fi
in_pg 'test ! -e /small/2026-01-01' || fail "S27 a full volume keeps a partial backup: $(in_pg 'ls -l /small/2026-01-01')"
in_pg 'rm /small/fill'
passes "S27 a full volume keeps no partial backup, and the next one with room succeeds" backup /small/2026-01-01
in_pg 'head -c 2M /dev/zero > /small/fill 2>/dev/null || true'
extra=(-e MATURA_BACKUP_RECIPIENT=nobody@test.invalid)
refused "S27 a run that cannot start" "cannot encrypt" backup /small/2026-01-01
extra=()
in_pg 'rm /small/fill'
passes "S27 leaves the backup that was there" verify /small/2026-01-01
in_pg 'mkdir /tmp/shared; echo mine > /tmp/shared/notes'
extra=(-e "PATH=/tmp/shim:$(in_pg 'echo $PATH')")
in_pg 'printf "#!/bin/sh\nexit 1\n" > /tmp/shim/sha256sum; chmod +x /tmp/shim/sha256sum'
if backup backup /tmp/shared >/dev/null 2>&1; then fail "S27 a backup without its sums succeeded"; fi
extra=(); in_pg 'rm /tmp/shim/sha256sum'
[ "$(in_pg 'ls -A /tmp/shared')" = notes ] || fail "S27 a failed backup left: $(in_pg 'ls -A /tmp/shared')"
echo "ok    S27 a failed backup removes only its own files"

# S27: databases that a killed restore test left behind do not fail the next one, and go once they are a day old
now=$(date -u +%Y%m%d%H%M%S)
in_pg "for d in restore_test_matura_20200101000000_7 restore_test_matura_${now}_7 restore_test_app; do
  psql -qU postgres -c \"CREATE DATABASE \$d\"; done"
# exec keeps the process id, which the script puts in the names it uses (in the chart's job it is always 1)
out=$(docker exec -e MATURA_BACKUP_URL=postgres://postgres:postgres-dev@127.0.0.1:5432 $n-pg bash -ec '
  psql -qU postgres -c "CREATE DATABASE restore_test_matura_$$" -c "CREATE DATABASE restore_test_keycloak_$$"
  exec bash /scripts/backup.sh restore-test /tmp/live' 2>&1) ||
  { echo "$out"; fail "S27 a database left by a killed restore test fails the next one"; }
[ "$(in_pg "psql -qAtU postgres -c \"SELECT datname FROM pg_database WHERE datname LIKE 'restore_test_%' ORDER BY 1\"" |
  tr '\n' ' ')" = "restore_test_app restore_test_matura_${now}_7 " ] ||
  fail "S27 the wrong restore_test_ databases are left: $(in_pg "psql -qAtU postgres -c 'SELECT datname FROM pg_database'")"
in_pg "psql -qU postgres -c 'DROP DATABASE restore_test_app' -c 'DROP DATABASE restore_test_matura_${now}_7'"
echo "ok    S27 what a killed restore test left does not fail the next one and is removed"

# E8: a server where Postgres is process 1, as in the Compose stack: GPG is refused inside its container, and the way
# the guide gives, from another container, backs it up encrypted without disturbing it
docker run -d --name $n-bare --network $n --memory 512m -e POSTGRES_PASSWORD=postgres-dev \
  -v "$PWD/deploy/compose/init-db.sql:/docker-entrypoint-initdb.d/init-db.sql:ro" -v "$PWD/scripts:/scripts:ro" "$postgres" >/dev/null
until docker exec $n-bare pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; do read -t 1 <> <(:) || true; done
if out=$(docker exec -e MATURA_BACKUP_URL=postgres://postgres:postgres-dev@127.0.0.1:5432 \
  -e MATURA_BACKUP_RECIPIENT=nobody@test.invalid $n-bare bash /scripts/backup.sh backup /tmp/x 2>&1); then
  fail "E8 GPG runs beside the server: it succeeded"; fi
grep -qF "database server's own container" <<<"$out" || { echo "$out"; fail "E8 GPG beside the server: wrong message"; }
echo "ok    E8 GPG is refused in the database server's own container"
out=$(docker run --rm --network $n --memory 512m --user "$(id -u):$(id -g)" -v "$PWD/scripts:/scripts:ro" \
  -e MATURA_BACKUP_URL=postgres://postgres:postgres-dev@$n-bare:5432 "$postgres" bash -ec '
  mkdir -m 700 /tmp/g; export HOME=/tmp
  gpg --homedir /tmp/g --batch --quiet --passphrase "" --quick-generate-key backup@test.invalid future-default default never 2>/dev/null
  gpg --homedir /tmp/g --armor --export > /tmp/backup.pub
  gpg --homedir /tmp/g --batch --armor --export-secret-keys > /tmp/backup.sec
  gpgconf --homedir /tmp/g --kill all
  MATURA_BACKUP_RECIPIENT=/tmp/backup.pub bash /scripts/backup.sh backup /tmp/enc
  MATURA_BACKUP_IDENTITY=/tmp/backup.sec bash /scripts/backup.sh restore-test /tmp/enc' 2>&1) ||
  { echo "$out"; fail "E8 an encrypted backup from another container"; }
logs=$(docker logs $n-bare 2>&1)
! grep -q 'reinitializing' <<<"$logs" || fail "E8 the server restarted during a backup from another container"
echo "ok    E8 an encrypted backup and restore test from another container leave the server running"
