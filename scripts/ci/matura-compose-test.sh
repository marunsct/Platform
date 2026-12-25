#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Tests scripts/matura-compose without Docker: stand-ins for docker and curl come first on the PATH, record how they are
# called and answer from files. Needs bash, git, openssl and python3. scripts/ci/single-server.sh runs the real thing.
#   scripts/ci/matura-compose-test.sh           prints one line per check, and the output of a command that surprised it
set -uo pipefail
src=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
export HOME=$work FAKE=$work/fake GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@test.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@test.invalid
for v in $(compgen -e); do case "$v" in MATURA_* | COMPOSE_*) unset "$v" ;; esac; done
failed=0 out="" status=0
pass() { echo "ok    $1"; }
fail() { echo "FAIL  $1"; failed=1; [ -z "${2:-}" ] || sed 's/^/        /' <<<"$2" | tail -n 25; }

# --- the stand-ins
mkdir -p "$work/bin"
cat >"$work/bin/docker" <<'SH'
#!/usr/bin/env bash
# state in $FAKE: calls (every command line), up (the stack runs), container-id, volume-id, network-id (the label on them),
# old/<service> (a development stack's containers: running or not) with old-env.<service>, new-data (the new stack has rows),
# image.<name>, migrate (the status of migrate --check), hook.<step> (run before that step; its status is the step's)
echo "[${MATURA_IMAGE_TAG:-}] $*" >>"$FAKE/calls"
hook() { [ ! -x "$FAKE/hook.$1" ] || "$FAKE/hook.$1" "$PPID" || exit; }
label() { [ -f "$FAKE/$1" ] && cat "$FAKE/$1"; }
old() { # what is asked about a container of the development stack, old-<service>
  local id=${!#} s
  s=${id#old-}
  case "$*" in
  *'.State.Running'*) [ -f "$FAKE/old/$s" ] || exit 1; [ "$(cat "$FAKE/old/$s")" = running ] && echo true || echo false ;;
  *project.config_files*) cat "$FAKE/old-file" ;;
  *compose.service*) echo "$s|" ;;
  *compose.project*) echo "$(cat "$FAKE/old-project")|" ;;
  *.Config.Env*) cat "$FAKE/old-env.$s" ;;
  *Networks*) echo olddev_default ;;
  *Config.Image*) echo postgres:16@sha256:old ;;
  esac
}
case "$1 $*" in
inspect*" old-"*) old "$@"; exit ;;
"ps "*service=maturad*) [ ! -f "$FAKE/old/maturad" ] || echo old-maturad; exit 0 ;;
"ps "*"project=olddev"*) for f in "$FAKE"/old/*; do echo "old-${f##*/}"; done; exit 0 ;;
port*) echo "0.0.0.0:1"; echo "127.0.0.1:${3%/tcp}"; exit 0 ;;
stop* | start*)
  for a in "$@"; do case "$a" in old-*) [ "$1" = stop ] && echo exited >"$FAKE/old/${a#old-}" || echo running >"$FAKE/old/${a#old-}" ;; esac; done
  hook "old-$1"; exit 0 ;;
exec*" old-postgres "*)
  [ "$(cat "$FAKE/old/postgres")" = running ] || exit 1
  case "$*" in
  *"from pg_database"*) cat "$FAKE/old-databases" 2>/dev/null ;;
  *"from tuple"*) cat "$FAKE/old-tuples" 2>/dev/null || echo 0 ;;
  *redirect_uris*) echo "canvas  http://localhost:7777/callback" ;;
  *webhook_endpoint*) echo "canvas http://172.17.0.1:7777/hooks" ;;
  *"count(*)"*) echo 3 ;;
  esac
  exit 0 ;;
esac
case "$1" in
info) [ "${2:-}" != -f ] || echo /tmp; exit 0 ;;
ps) [ ! -f "$FAKE/container-id" ] || echo c-any ;;
volume) label volume-id ;;
network) label network-id ;;
wait) cat "$FAKE/realm" 2>/dev/null || echo 0 ;;
image)
  case "$2" in
  inspect) [ -f "$FAKE/image.$3" ] ;;
  ls) cd "$FAKE" && for f in image.*; do echo "${f#image.}"; done ;;
  rm) rm "$FAKE/image.$3" ;;
  esac ;;
inspect)
  case "$3" in
  *installation*) label container-id ;;
  *Running*) echo true ;;
  *Config.Image*) echo postgres:16@sha256:x ;;
  *) echo "running healthy, started again 0 times" ;;
  esac ;;
run)
  dir=""
  for a in "$@"; do case "$a" in *:/backup) dir=${a%:/backup} ;; esac; done
  case "$*" in
  *"backup.sh backup"*) hook backup; echo x >"$dir/matura.dump"; echo x >"$dir/keycloak.dump"; echo x >"$dir/openfga.dump"
    for db in matura keycloak openfga; do echo "public.$db 7" >"$dir/$db.counts"; done; echo x >"$dir/SHA256SUMS" ;;
  *adopt_realm.py*) env | grep '^OLD_\|^KC_ADMIN' >>"$FAKE/realm-environment"; hook realm; echo "done: the addresses"; echo "* the realm's own remark" ;;
  *"backup.sh restore-test"*) hook restore-test ;;
  *"backup.sh restore "*) hook load ;;
  *--encrypt*) echo sealed >"$dir/prod.env.gpg" ;;
  esac ;;
compose)
  [ "$2" != version ] || exit 0
  shift; project="" envfile=""
  while :; do case "$1" in -p) project=$2; shift 2 ;; --env-file) envfile=$2; shift 2 ;; -f | --profile) shift 2 ;; *) break ;; esac; done
  [ -n "${MATURA_IMAGE_TAG:-}" ] || { echo "no MATURA_IMAGE_TAG" >&2; exit 1; }
  env | grep '^MATURA_\|^COMPOSE_\|^KC_' >>"$FAKE/environment"
  case "$1" in
  config) hook config ;;
  build) hook build; : >"$FAKE/image.$project-maturad:$MATURA_IMAGE_TAG"; : >"$FAKE/image.$project-keycloak:$MATURA_IMAGE_TAG" ;;
  up)
    case "$*" in *postgres*) hook postgres ;; *keycloak*) ;; *) hook up ;; esac
    : >"$FAKE/up"; for f in container volume network; do sed -n 's/^MATURA_INSTALLATION_ID=//p' "$envfile" >"$FAKE/$f-id"; done ;;
  down) rm -f "$FAKE/up" "$FAKE/container-id" "$FAKE/network-id" ;;
  ps) [ ! -f "$FAKE/up" ] || echo "id-${!#}" ;;
  exec) case "$*" in *"RENAME TO"*) hook swap ;; *query_to_xml*) q="$*"; q=${q#*-d }; q=${q%%_*}; hook copied; echo "public.$q ${COPIED:-7}" ;;
    *"to_regclass('tenant')"*) [ -f "$FAKE/new-data" ] && echo 1 || echo 0 ;; *redirect_uris*) echo "canvas  http://localhost:7777/callback" ;;
    *webhook_endpoint*) echo "canvas http://172.17.0.1:7777/hooks" ;; *"count(*)"*) echo 3 ;; *operator*) echo "Password     first-password" ;; esac ;;
  run)
    case "$*" in
    *--check*) if [ -f "$FAKE/ahead" ] && [ "$(cat "$FAKE/ahead")" != "$MATURA_IMAGE_TAG" ]; then exit 1; fi
      echo "pending  0999_x.sql"; exit "$(cat "$FAKE/migrate" 2>/dev/null || echo 0)" ;;
    *"keys rewrap"*) echo "previous $MATURA_KEK_PREVIOUS" >>"$FAKE/rewrap-environment"; hook rewrap; echo "rewrapped 3, unchanged 0, failed none" ;;
    *"keys status"*) echo "previous ${MATURA_KEK_PREVIOUS:-}" >>"$FAKE/rewrap-environment"; hook keys ;;
    *reconcile*) exit "$(cat "$FAKE/reconcile" 2>/dev/null || echo 0)" ;;
    esac ;;
  cp) echo root >"${!#}" ;;
  esac ;;
esac
SH
cat >"$work/bin/curl" <<'SH'
#!/usr/bin/env bash
case "$*" in *http_code*) printf 204 ;; esac
case "$*" in *password@-*) [ "$(cat; echo .)" = "$(cat "$FAKE/old-admin" 2>/dev/null || echo admin)." ] || exit 22 ;; esac
exit 0
SH
chmod 755 "$work/bin/docker" "$work/bin/curl"
export PATH=$work/bin:$PATH

# --- a repository to run from: the real files, and versions that follow each other
origin=$work/origin repo=$work/checkout
mkdir -p "$origin"
(cd "$src" && tar cf - scripts/matura-compose scripts/backup.sh deploy/compose keycloak/Dockerfile keycloak/realm keycloak/*.py) | tar xf - -C "$origin"
g() { git -C "$origin" "$@"; }
g init -q -b main && g add -A && g commit -qm one
version() { echo "$1" >"$origin/version"; g add -A; g commit -qm "$1"; g rev-parse HEAD; }

fresh() { # a new installation directory, checkout and Docker
  rm -rf "$FAKE" "$repo" "$work/matura"; mkdir "$FAKE"; : >"$FAKE/calls"
  (umask 022; git clone -q "$origin" "$repo"); mc=$repo/scripts/matura-compose
}
run() { out=$("$mc" "$@" 2>&1 </dev/null); status=$?; }
names=(--host id.matura.test --login-host login.matura.test)
installed() { fresh; run init "${names[@]}" --tls internal; run up; [ $status = 0 ] || fail "set-up: up" "$out"; : >"$FAKE/calls"; }
works() { local what=$1; shift; run "$@"; if [ $status = 0 ]; then pass "$what"; else fail "$what: status $status" "$out"; fi; }
stops() { # stops <what> <text it must say> <arguments…>
  local what=$1 want=$2; shift 2; run "$@"
  if [ $status = 0 ]; then fail "$what: it went on" "$out"
  elif grep -qF -- "$want" <<<"$out"; then pass "$what"; else fail "$what: another message" "$out"; fi
}
is() { local what=$1; shift; if "$@"; then pass "$what"; else fail "$what" "${out:-}"; fi; }
called() { grep -qE -- "$1" "$FAKE/calls"; }
not_called() { ! called "$1"; }
before() { # before <pattern> <pattern>: the first call of the one comes before the first call of the other
  local a b; a=$(grep -nE -m1 -- "$1" "$FAKE/calls" | cut -d: -f1) b=$(grep -nE -m1 -- "$2" "$FAKE/calls" | cut -d: -f1)
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]
}
at() { [ "$(git -C "$repo" rev-parse HEAD)" = "$1" ]; }
env=$work/matura/prod.env
setting() { sed -n "s/^$1=//p" "$env"; }
change() { python3 -I -c 'import re,sys; p,k,v=sys.argv[1:]; s=open(p).read(); open(p,"w").write(re.sub(r"(?m)^%s=.*$"%k, lambda m: k+"="+v, s))' "$env" "$1" "$2"; }
secrets=(MATURA_DB_SUPERUSER_PASSWORD MATURA_DB_OWNER_PASSWORD MATURA_DB_APP_PASSWORD KEYCLOAK_DB_PASSWORD OPENFGA_DB_PASSWORD
  KC_BOOTSTRAP_ADMIN_PASSWORD MATURA_INTERNAL_TOKEN MATURA_KEYCLOAK_CLIENT_SECRET MATURA_OPENFGA_KEY MATURA_KEK)
values() { for s in "${secrets[@]}"; do setting "$s"; done; }
shows_no_secret() { local v; while read -r v; do ! grep -qF -- "$v" "$@" || return 1; done < <(values); }

echo "# init"
fresh
stops "init needs the names when nobody can be asked" "init needs --host" init
is "and writes nothing" test ! -e "$env"
stops "one name for both is refused" "two different names" init --host a.matura.test --login-host a.matura.test --tls internal
stops "localhost is refused" "is not a host name" init --host localhost --login-host login.matura.test --tls internal
stops "an address is refused" "is not a host name" init --host 192.168.1.2 --login-host login.matura.test --tls internal
stops "a public certificate for a private name is refused" "no public authority" init "${names[@]}" --tls acme
stops "a development stack's project name is refused" "belongs to a development stack" init "${names[@]}" --tls internal --project matura
stops "and the end-to-end tests' names" "belongs to a development stack" init "${names[@]}" --tls internal --project matura-e2e-x
is "nothing was written by any of them" test ! -e "$env"
MATURA_SMTP_PASSWORD='pa$$ #word' works "init" init "${names[@]}" --tls internal --smtp-host smtp.example.com --smtp-from no-reply@example.com --smtp-user me
is "the file is for its owner only" test "$(stat -c %a "$env")" = 600
is "every password and key is set, and no two are the same" test "$(values | grep -c .) $(values | sort -u | wc -l)" = "10 10"
printf %s "$out" >"$work/out"; is "init prints none of them" shows_no_secret "$work/out"
is "nor the mail password" test -z "$(grep -F 'pa$$' <<<"$out")"
is "the mail password is kept as it was typed" grep -qxF "MATURA_SMTP_PASSWORD='pa\$\$ #word'" "$env"
is "it says to keep a copy" grep -qF "Keep a copy of this file somewhere else, now" <<<"$out"
is "no region is given by itself" test -z "$(setting MATURA_REGION)"
cp "$env" "$work/first"
stops "a second init is refused" "exists already" init "${names[@]}" --tls internal
is "and changes nothing" cmp -s "$env" "$work/first"
echo MATURA_KEK_PREVIOUS=x >>"$env"
works "init --force" init --force --smtp-host "" --openfga on
is "keeps every password and key" test "$(values | sha256sum)" = "$(env=$work/first values | sha256sum)"
is "keeps what it does not know" grep -qx MATURA_KEK_PREVIOUS=x "$env"
is "keeps answers that were not given again" test "$(setting MATURA_HOST)" = id.matura.test
is "and says what no mail server means" grep -qF "nobody can reset a forgotten password by mail" <<<"$out"
works "init takes the region" init --force --region "Tokyo (ap-northeast-1)"
is "it is in the file" grep -qxF "MATURA_REGION='Tokyo (ap-northeast-1)'" "$env"
LC_ALL=C works "a region in another script" init --force --region "東京都千代田区丸の内一丁目九番一号東京駅構内データセンター内"
stops "a region with markup is refused" "the region (--region" init --force --region "<b>Tokyo</b>"
stops "and one over 64 characters" "the region (--region" init --force --region "$(printf 'a%.0s' {1..65})"
is "English alone unless asked" test "$(setting MATURA_LANGUAGES)" = en
works "init takes the languages" init --force --languages ja,en
is "they are in the file" test "$(setting MATURA_LANGUAGES)" = ja,en
stops "a language without texts is refused" "--languages is en, ja" init --force --languages en,fr
echo theirs >"$FAKE/volume-id"
rm "$env"; stops "data without its settings file is not given new keys" "Bring back your copy" init "${names[@]}" --tls internal

fresh # a person answers: names, certificates, no mail server, no OpenFGA, everywhere
python3 -I - "$mc" >"$work/talk" 2>&1 <<'PY'
import os, pty, sys
answers = [b"ID.matura.test", b"login.matura.test", b"internal", b"", b"", b"", b"our server room, Osaka", b"en,ja"]
pid, fd = pty.fork()
if pid == 0:
    os.execv(sys.argv[1], [sys.argv[1], "init"])
said = b""
while True:
    try:
        more = os.read(fd, 4096)
    except OSError:
        break
    if not more:
        break
    said += more
    if answers and said.rstrip(b" ").endswith((b":", b"?")) and said.endswith(b": "):
        os.write(fd, answers.pop(0) + b"\n"); said = b""
    os.write(1, more)
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
PY
status=$? out=$(cat "$work/talk"); is "init asks a person" test "$status $(setting MATURA_HOST) $(setting MATURA_TLS) $(setting MATURA_OPENFGA) $(setting MATURA_REGION) $(setting MATURA_LANGUAGES)" = "0 id.matura.test internal off 'our server room, Osaka' en,ja"

echo "# checks"
fresh; run init "${names[@]}" --tls internal
stops_unstarted() { stops "$@"; is "  and nothing was started" not_called 'compose .* (up|build|run|exec)'; }
chmod 644 "$env"; stops_unstarted "a settings file others may read" "chmod 600" up; chmod 600 "$env"
cp "$env" "$work/good"
published=(postgres-dev matura-owner-dev matura-app-dev keycloak-dev openfga-dev matura-internal-development-token-0001
  matura-admin-development-secret-0001 matura-openfga-development-key-0001 "$(sed -n 's/^ *MATURA_KEK: \([^ ]*\).*/\1/p' "$src/deploy/compose/compose.yaml")" admin)
for i in "${!secrets[@]}"; do
  change "${secrets[$i]}" "${published[$i]}"
  stops_unstarted "a published value as ${secrets[$i]}" "${secrets[$i]} has a value that is published" up
  is "  which is not repeated" test -z "$(grep -wF -- "${published[8]}" <<<"$out")"
  cp "$work/good" "$env"
done
echo "MATURA_KEK_PREVIOUS=${published[8]}" >>"$env"; stops_unstarted "the development key as an earlier key" "published" up; cp "$work/good" "$env"
echo "MATURA_SOCIAL_GOOGLE_CLIENT_SECRET=${published[6]}" >>"$work/matura/maturad.env"
stops_unstarted "a published value in maturad.env" "published" up; echo >"$work/matura/maturad.env"
change MATURA_KEK "$(head -c 30 /dev/urandom | base64)"; stops_unstarted "a key of 30 bytes" "not 32 bytes" up; cp "$work/good" "$env"
change MATURA_DB_APP_PASSWORD short-one; stops_unstarted "a short password" "at least 32" up; cp "$work/good" "$env"
change MATURA_PROJECT matura; stops_unstarted "the project matura" "development stack" up; cp "$work/good" "$env"
echo somebody-else >"$FAKE/container-id"; stops_unstarted "containers of somebody else under this name" "Nothing was touched" up; rm "$FAKE/container-id"
echo somebody-else >"$FAKE/volume-id"; stops_unstarted "a volume of somebody else under this name" "Nothing was touched" up
stops "which down does not touch either" "Nothing was touched" down; rm "$FAKE/volume-id"
is "  nor stop" not_called 'compose .* (down|stop)'
cert() { openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj /CN=x -addext "subjectAltName=$2" \
  -keyout "$work/$1.key" -out "$work/$1.pem" 2>/dev/null; chmod 600 "$work/$1.key"; }
cert one DNS:id.matura.test; cert both DNS:id.matura.test,DNS:login.matura.test
files() { run init --force --tls files --cert "$work/$1.pem" --key "$work/$2.key"; }
stops "a certificate for one name only" "does not name login.matura.test" init --force --tls files --cert "$work/one.pem" --key "$work/one.key"
stops "a key of another certificate" "is not the key" init --force --tls files --cert "$work/both.pem" --key "$work/one.key"
files both both; is "a certificate for both names" test $status = 0
is "is what the proxy gets" grep -qx 'tls /certs/cert.pem /certs/key.pem' "$work/matura/tls.caddy"
chmod 644 "$work/both.key"; stops_unstarted "a certificate's key others may read" "chmod 600" up

echo "# up"
fresh; run init "${names[@]}" --tls internal
one=$(g rev-parse HEAD)
MATURA_KEK=from-the-shell KC_BOOTSTRAP_ADMIN_PASSWORD=from-the-shell MATURA_HOST=evil.example COMPOSE_PROFILES=openfga COMPOSE_FILE=/x works "up" up
is "takes no setting from the shell" test -z "$(grep -E 'from-the-shell|evil|^COMPOSE_(PROFILES|FILE)' "$FAKE/environment")"
is "always names its project, file and settings" test -z "$(grep ' compose ' "$FAKE/calls" | grep -v "compose version" | grep -vF -- "compose -p matura-prod --env-file $env -f $repo/deploy/compose/compose.prod.yaml")"
is "completes the databases before it starts the rest" before 'exec -T postgres bash /docker-entrypoint-initdb.d' 'up -d --no-build$'
fresh; run init "${names[@]}" --tls internal
printf '#!/bin/sh\nrm "$0"\necho "Conflict. The container name is already in use" >&2\nexit 1\n' >"$FAKE/hook.postgres"; chmod +x "$FAKE/hook.postgres"
run up; if [ $status = 0 ]; then pass "up waits for a container that Docker is still making"; else fail "up waits for a container that Docker is still making" "$out"; fi
is "no secret is on a command line" shows_no_secret "$FAKE/calls"
is "nor in the log" shows_no_secret "$work/matura/log/up.log"
: >"$FAKE/calls"; works "up again" up; is "builds nothing" not_called ' build'
is "operator passes its arguments on" test "$(run operator add me@x.test --name 'A B'; grep -c 'exec -T maturad /maturad operator add me@x.test --name A B$' "$FAKE/calls")" = 1
run operator add me@x.test; is "and shows the first password" grep -q first-password <<<"$out"
is "which no file keeps" test -z "$(grep -rl first-password "$work/matura")"
change MATURA_HOST new.matura.test; cp "$env" "$work/x"
stops "the names cannot change once there is data" "cannot be changed any more" init --force --host other.matura.test
installed; run ca; is "ca gives the certificate" grep -q "$work/matura/matura-root.crt" <<<"$out"
run status; is "status sees that no proxy answers and that no backup was made, and ends with 1" \
  test "$status $(grep -c 'no certificate\|no backup yet' <<<"$out") $(grep -c 'is ready' <<<"$out")" = "1 3 1"
is "status changes nothing" not_called 'compose .* (up|build|run|stop|down) '
works "down" down

echo "# backup"
installed; works "backup" backup
newest() { find "$work/matura/backups" -mindepth 1 -maxdepth 1 -type d | sort | tail -n 1; }
b=$(newest)
is "its name is one that prune knows" test -n "$(grep -E '/[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{6}Z$' <<<"$b")"
is "it is checked" called 'backup.sh verify /backup'
is "prod.env is not in it, which is said" test ! -e "$b/prod.env" -a -n "$(grep 'NOT in the backup' <<<"$out")"
is "no secret is in it, or on a command line" test -z "$(values | grep -rFf - "$b" "$FAKE/calls")"
run backup; is "it is said once" test -z "$(grep 'NOT in the backup' <<<"$out")"
works "restore-test" restore-test
echo "-----BEGIN PGP PUBLIC KEY BLOCK-----" >"$work/pub"; change MATURA_BACKUP_RECIPIENT "$work/pub"
sleep 1; works "backup to a GPG key" backup; is "has the settings, encrypted" called '--encrypt "\$f"' 
stops "an upgrade that could not test its backup" "MATURA_BACKUP_IDENTITY" upgrade
printf '#!/bin/sh\nexit 1\n' >"$FAKE/hook.backup"; chmod +x "$FAKE/hook.backup"; n=$(find "$work/matura/backups" -mindepth 1 -maxdepth 1 | wc -l)
sleep 1; stops "a backup that fails" "the backup failed" backup
is "leaves nothing" test "$(find "$work/matura/backups" -mindepth 1 -maxdepth 1 | wc -l)" = "$n"

echo "# upgrade and rollback"
two() { two=$(version "two $RANDOM$RANDOM"); }
installed; one=$(git -C "$repo" rev-parse HEAD)
run upgrade; is "nothing to do on the newest version" grep -q "nothing to do" <<<"$out"
two; works "upgrade --check" upgrade --check
is "changes nothing" not_called 'compose .* (up|build|run|stop|down)|docker run|^\[[^]]*\] run|image rm'
is "nor the checkout" at "$one"
works "upgrade" upgrade
is "moves the checkout" at "$two"
is "backs up and tests the backup before it builds" before 'backup.sh restore-test' ' build$'
is "asks the new version about the database before it starts it" before "^\\[${two:0:12}\\].*migrate --check" "^\\[${two:0:12}\\].* up -d --no-build"
is "keeps the images of the version before" test -f "$FAKE/image.matura-prod-maturad:${one:0:12}"
: >"$FAKE/calls"; works "rollback" rollback
is "starts the version before" called "^\\[${one:0:12}\\].* up -d --no-build\$"
is "and its checkout" at "$one"
is "without touching the data" not_called 'DROP|RENAME|backup.sh restore '
stops "there is no second rollback" "no upgrade is on record" rollback

state=$work/matura/state/last-upgrade.env
installed; one=$(git -C "$repo" rev-parse HEAD); two; echo 2 >"$FAKE/migrate"
cat >"$FAKE/hook.up" <<SH
#!/bin/sh
cp "$state" "$FAKE/state-at-start"
SH
chmod +x "$FAKE/hook.up"
works "upgrade with a change the old version cannot work with" upgrade
is "it says so" grep -q "a way back from this upgrade needs the backup" <<<"$out"
is "the way back is on record before the new version starts" grep -qx "OLD=$one" "$FAKE/state-at-start"
is "with the status" grep -qx STATUS=2 "$FAKE/state-at-start"
is "the old server is stopped before the database changes" before 'stop maturad' 'up -d --no-build$'
: >"$FAKE/calls"; stops "rollback stops" "rollback --yes-replace-the-data" rollback
is "and says what would be lost" grep -q "would be lost" <<<"$out"
is "and changed nothing" at "$two"
is "nor stopped anything" not_called ' stop| up -d --no-build'
sleep 1; works "rollback with the data of the backup" rollback --yes-replace-the-data
is "loads it" called 'backup.sh restore /backup matura matura_restoring'
is "after a backup of what is there" before 'backup.sh backup' 'backup.sh restore '
is "with the earlier version" at "$one"

installed; two; run upgrade; echo "${two:0:12}" >"$FAKE/ahead"; : >"$FAKE/calls"
stops "a wrong record: the old version itself says no" "cannot work with the database" rollback
is "and nothing was changed" at "$two"
installed; one=$(git -C "$repo" rev-parse HEAD)
sed -i 's#keycloak:26[^@ ]*@#keycloak:99.0.0@#' "$origin/keycloak/Dockerfile"; two; run upgrade
stops "a newer Keycloak needs the backup to go back" "Keycloak goes from" rollback
installed; sed -i 's/postgres:16@/postgres:17@/' "$origin/deploy/compose/compose.prod.yaml"; two
stops "another major version of PostgreSQL is refused" "cannot read the files" upgrade
is "before a backup is made" not_called backup.sh
sed -i 's/postgres:17@/postgres:16@/' "$origin/deploy/compose/compose.prod.yaml"; two
installed; echo mine >>"$repo/keycloak/Dockerfile"; two; stops "changes in the checkout stop an upgrade" "not committed" upgrade
git -C "$repo" checkout -q .; stops "an unknown version" "no commit or tag" upgrade --to nothing
git -C "$repo" checkout -q -b mine; echo x >"$repo/x"; git -C "$repo" add x; git -C "$repo" commit -qm x
stops "a commit that is on no main branch and no tag" "neither on the main branch nor a tag" upgrade --to mine

echo "# interruptions"
kill_at() { # kill_at <step> <signal>: the script gets the signal in that step
  printf '#!/bin/bash\nkill -%s "$1"; sleep 0.3; exit 1\n' "$2" >"$FAKE/hook.$1"; chmod +x "$FAKE/hook.$1"; }
for step in backup restore-test config build; do
  installed; one=$(git -C "$repo" rev-parse HEAD); two; kill_at $step TERM
  run upgrade; is "an upgrade ended in $step does not succeed" test $status != 0
  is "  the checkout is where it was" at "$one"
  is "  nothing new was started" not_called "^\\[${two:0:12}\\].* up "
  rm "$FAKE/hook.$step"; sleep 1; works "  up works" up; works "  and so does the upgrade" upgrade
done
installed; one=$(git -C "$repo" rev-parse HEAD); two; kill_at build KILL
run upgrade; is "killed outright in the build, the checkout is ahead" at "$two"
rm "$FAKE/hook.build"; : >"$FAKE/calls"; stops "  up does not start the new version without a backup" "Finish the step to the newer version" up
is "  and starts nothing" not_called ' up '
sleep 1; works "  the upgrade finishes" upgrade --to "$two"
works "  and can be taken back" rollback; is "  to the version before" at "$one"
installed; one=$(git -C "$repo" rev-parse HEAD); two; kill_at up KILL; run upgrade; rm "$FAKE/hook.up"
works "killed while the new version starts, up goes on with it" up; is "  the new version" at "$two"
kill_at up KILL; run rollback; rm "$FAKE/hook.up"; works "a rollback killed while it starts goes on with up" up; is "  the earlier version" at "$one"
works "  and rollback has nothing left to do" rollback

installed; run backup; b=$(newest); : >"$FAKE/calls"
stops "restore asks for the option" "--yes-replace-the-data" restore "$b"
is "and stops nothing" not_called ' stop'
sleep 1; works "restore" restore "$b" --yes-replace-the-data
is "backs up what is there, then stops, then loads" before 'backup.sh backup' 'stop caddy'
is "every database as its owner, beside the present one" called 'backup.sh restore /backup keycloak keycloak_restoring'
is "all change places in one transaction" called 'psql .* -1 .*matura RENAME TO matura_replaced.*keycloak_restoring RENAME TO keycloak.*openfga_restoring RENAME TO openfga'
is "migrates and compares before the server starts" before 'reconcile --after-restore' 'up -d --no-build$'
for step in load swap; do
  sleep 1; kill_at $step TERM; run restore "$b" --yes-replace-the-data; is "a restore ended in $step does not succeed" test $status != 0; rm "$FAKE/hook.$step"
done
stops "after the change of places, up does not serve half a restore" "a restore was interrupted" up
sleep 1; works "  the same command finishes it" restore "$b" --yes-replace-the-data; works "  then up works" up
sed -i 's/^KEK_ID=.*/KEK_ID=0000000000000000/' "$b/matura.info"; : >"$FAKE/calls"
stops "a backup made with another key" "another MATURA_KEK" restore "$b" --yes-replace-the-data
is "stops nothing" not_called ' stop'

exec 8>"$work/matura/.lock"; flock 8
stops "two at a time" "another matura-compose command" down
exec 8>&-

echo "# old images"
installed; touch "$FAKE/image.matura-prod-maturad:0123456789ab" "$FAKE/image.other-maturad:0123456789ab" "$FAKE/image.matura-prod-maturad:latest"; two; run upgrade
is "an upgrade removes the images of versions long gone" test ! -e "$FAKE/image.matura-prod-maturad:0123456789ab"
is "and no other image" test -e "$FAKE/image.other-maturad:0123456789ab" -a -e "$FAKE/image.matura-prod-maturad:latest"

echo "# the realm's mail server"
if python3 -I - "$src/keycloak/realm_mail.py" <<'PY'
import http.server, json, os, subprocess, sys, threading
seen = []
class Keycloak(http.server.BaseHTTPRequestHandler):
    def do(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode()
        seen.append((self.command, self.path, body))
        out = json.dumps({"access_token": "t"}).encode() if "token" in self.path else b""
        self.send_response(200 if out else 204); self.send_header("Content-Length", str(len(out))); self.end_headers(); self.wfile.write(out)
    do_POST = do_PUT = do_GET = do
    def log_message(self, *a): pass
server = http.server.HTTPServer(("127.0.0.1", 0), Keycloak)
threading.Thread(target=server.serve_forever, daemon=True).start()
def run(**smtp):
    env = {"PATH": os.environ["PATH"], "KC_ADMIN_USER": "admin", "KC_ADMIN_PASSWORD": "p", **{"MATURA_KEYCLOAK_SMTP_" + k: v for k, v in smtp.items()}}
    r = subprocess.run([sys.executable, "-I", "-B", sys.argv[1], "--url", f"http://127.0.0.1:{server.server_port}"], env=env, capture_output=True, text=True)
    assert r.returncode == 0, r.stderr
    return r.stdout + r.stderr
run(HOST="", STARTTLS="true"); assert not seen, seen
said = run(HOST="smtp.x.test", PORT="587", FROM="a@x.test", STARTTLS="true", SSL="false", AUTH="true", USER="u", PASSWORD="hidden-one")
method, path, body = seen[-1]
assert (method, path) == ("PUT", "/admin/realms/matura") and "hidden-one" not in said, (method, path, said)
assert json.loads(body)["smtpServer"] == {"host": "smtp.x.test", "port": "587", "from": "a@x.test", "starttls": "true", "ssl": "false", "auth": "true", "user": "u", "password": "hidden-one"}, body
PY
then pass "is set from the settings, never printed, and left alone without them"; else fail "is set from the settings, never printed, and left alone without them"; fi

echo "# a development stack moves here"
kek=${published[8]}
develop() { # a running development stack, made from the same checkout as the new one's
  mkdir "$FAKE/old"; echo olddev >"$FAKE/old-project"; echo "$repo/deploy/compose/compose.yaml" >"$FAKE/old-file"
  for s in postgres keycloak maturad mailpit openfga; do echo running >"$FAKE/old/$s"; done
  for s in keycloak-dev-setup sign-in-mode-check agentcanvas; do echo exited >"$FAKE/old/$s"; done; echo running >"$FAKE/old/agentcanvas"
  printf '%s\n' MATURA_ENV=development MATURA_AUTH=oidc "MATURA_KEK=$kek" MATURA_KEYCLOAK_CLIENT_SECRET=matura-admin-development-secret-0001 \
    MATURA_SMTP_ADDR=smtp.example.com:587 MATURA_SMTP_FROM=no-reply@example.com MATURA_SMTP_USER=me 'MATURA_SMTP_PASSWORD=mail pa$$' \
    MATURA_ISSUER=http://localhost:6002/realms/matura MATURA_PUBLIC_URL=http://localhost:6001 MATURA_LANGUAGES=en,ja \
    MATURA_SOCIAL_GOOGLE_CLIENT_ID=google-id 'MATURA_SOCIAL_GOOGLE_CLIENT_SECRET=goo$gle secret' MATURA_OPERATOR_SECOND_FACTOR=off \
    MATURA_SOMETHING=else-secret >"$FAKE/old-env.maturad"
  printf '%s\n' KC_BOOTSTRAP_ADMIN_USERNAME=admin KC_BOOTSTRAP_ADMIN_PASSWORD=admin KC_HTTP_PORT=6002 >"$FAKE/old-env.keycloak"
  echo POSTGRES_PASSWORD=postgres-dev >"$FAKE/old-env.postgres"
}
old_is() { local s; for s in postgres keycloak maturad mailpit openfga; do [ "$(cat "$FAKE/old/$s")" = "$1" ] || return 1; done; }
nothing_removed() { ! grep -qE '(^| )(rm|down|prune|kill) .*old|olddev.* (down|rm|up)|volume (rm|prune)|--volumes|down +-v' "$FAKE/calls"; }
adopt() { run adopt "${names[@]}" --tls internal; }
stage_is() { grep -qx "STAGE=$1" "$work/matura/state/adopt"; }
fresh; develop; works "adopt --check, before anything is set up" adopt --check
is "says what it would do, with the apps" grep -q "canvas  http://localhost:7777/callback" <<<"$out"
is "and which address of an app must be allowed" grep -q "MATURA_OUTBOUND_ALLOW=172.17.0.1" <<<"$out"
is "and which setting is not carried over, without its value" test "$(grep -c MATURA_SOMETHING <<<"$out") $(grep -c else-secret <<<"$out")" = "1 0"
is "and leaves an app's own container alone" grep -q "agentcanvas is not Matura's" <<<"$out"
is "it writes no settings" test ! -e "$env"
only_looked() { not_called '\] (run|stop|start|compose .* (up|run|build|stop|down))'; }
is "and changes nothing" only_looked
for refuse in "MATURA_AUTH=dev|without passwords" "MATURA_ENV=production|not a development stack" "MATURA_DEV_SEED=/x|quick start" "MATURA_KEK_PROVIDER=transit|key service"; do
  fresh; develop; name=${refuse%%=*}; sed -i "/^$name=/d" "$FAKE/old-env.maturad"; echo "${refuse%|*}" >>"$FAKE/old-env.maturad"
  stops "a stack with ${refuse%|*}" "${refuse#*|}" adopt "${names[@]}" --tls internal; is "  is not touched" only_looked
done
fresh; stops "no development stack" "has no development stack" adopt "${names[@]}" --tls internal
develop; stops "another name" "called 'other'" adopt --from other
echo exited >"$FAKE/old/postgres"; stops "one that is stopped" "does not run" adopt --check
fresh; develop; echo changed >"$FAKE/old-admin"
stops "Keycloak's administrator has another password" "MATURA_OLD_KEYCLOAK_PASSWORD" adopt "${names[@]}" --tls internal; is "  nothing was touched" only_looked
MATURA_OLD_KEYCLOAK_PASSWORD=changed works "  which can be given" adopt --check
fresh; develop; run init "${names[@]}" --tls internal; change MATURA_KEYCLOAK_CLIENT_SECRET matura-admin-development-secret-0001
stops "settings with a published value" "is published" adopt; is "  nothing was touched" only_looked
fresh; develop; git clone -q "$origin" "$work/newer"; (cd "$work/newer" && echo x >x && git add x && git commit -qm newer)
echo "$work/newer/deploy/compose/compose.yaml" >"$FAKE/old-file"
stops "a development stack that is newer than this checkout" "does not move to an older version" adopt "${names[@]}" --tls internal; rm -rf "$work/newer"
fresh; develop; echo 5 >"$FAKE/old-tuples"; run init "${names[@]}" --tls internal
stops "permissions in OpenFGA, which the new set-up has off" "--openfga on" adopt

fresh; develop; adopt; first=$out; is "adopt" test $status = 0
[ $status = 0 ] || sed 's/^/        /' <<<"$out" | tail -n 30
is "takes the mail server and languages over" test "$(setting MATURA_SMTP_HOST) $(setting MATURA_SMTP_PASSWORD) $(setting MATURA_LANGUAGES)" = "smtp.example.com 'mail pa\$\$' en,ja"
is "and Google, as it was" grep -qxF "MATURA_SOCIAL_GOOGLE_CLIENT_SECRET='goo\$gle secret'" "$work/matura/maturad.env"
is "operators need a second factor from now on" grep -qx "MATURA_OPERATOR_SECOND_FACTOR='required'" "$work/matura/maturad.env"
is "it builds and tests a backup before it stops anything" before 'backup.sh restore-test' '\] stop .*old-maturad'
is "  and builds before that" before ' build$' 'backup.sh backup'
is "the last backup is made after the stop" test "$(grep -n 'backup.sh backup' "$FAKE/calls" | tail -n 1 | cut -d: -f1)" -gt "$(grep -n -m1 'stop .*old-maturad' "$FAKE/calls" | cut -d: -f1)"
is "nobody writes to it: the database is stopped last" before 'stop .*old-maturad' 'stop .*old-postgres'
is "secrets are sealed again before Keycloak starts" before 'keys rewrap' 'up -d --no-build --wait keycloak'
is "with the published key, and checked without it" test "$(cat "$FAKE/rewrap-environment")" = "previous $kek
previous "
is "the realm is made its own before the proxy starts" before 'adopt_realm.py' 'up -d --no-build$'
is "  from the image of the realm update" called 'python:[^ ]*@sha256:[0-9a-f]{64} python3 -I -B /keycloak/adopt_realm.py'
is "operators are asked for a second factor, in a realm that is up to date" before 'keycloak-realm-update$' 'require_operator_second_factor.py .*--apply'
is "it gets the old and the new password" grep -qx "OLD_ADMIN_PASSWORD=admin" "$FAKE/realm-environment"
is "the development stack is stopped" old_is exited
is "its app's container is not" test "$(cat "$FAKE/old/agentcanvas")" = running
is "nothing of it is removed" nothing_removed
is "no secret is on a command line" shows_no_secret "$FAKE/calls"
is "  nor a published one" test -z "$(grep -F -e "$kek" -e postgres-dev -e matura-admin-development "$FAKE/calls")"
printf %s "$first" >"$work/out"
is "or printed" shows_no_secret "$work/out" "$work/matura/log/adopt.log"
is "  nor a published one, nor the mail password" test -z "$(grep -F -e "$kek" -e matura-admin-development -e 'mail pa' -e 'gle secret' "$work/out")"
is "it says what is left to do" test "$(grep -c "the realm's own remark\|adopt --back\|https://login.matura.test/realms/matura" <<<"$first")" -ge 3
is "the backup says whose it is" grep -qx ADOPTED_FROM=olddev "$work"/matura/backups/adopt-*/matura.info
stops "restore does not take it" "only adopt can" restore "$work"/matura/backups/adopt-* --yes-replace-the-data
: >"$FAKE/calls"; works "adopt again" adopt; is "copies nothing again" not_called 'backup.sh|RENAME'
works "up works" up; works "backup works" backup

: >"$FAKE/new-data"; : >"$FAKE/calls"; works "adopt --back" adopt --back
is "starts the development stack" old_is running
is "  its database first" before 'start old-postgres' 'start old-maturad'
is "  after the new one stopped" before ' down$' 'start old-postgres'
is "  and not what had ended by itself" not_called 'start old-(keycloak-dev-setup|sign-in-mode-check|agentcanvas)'
is "removes no volume" nothing_removed
is "touches no data" not_called 'DROP|RENAME|backup.sh'
works "adopt --back again" adopt --back
stops "to move again is asked for, now that there is data" "--yes-replace-the-data" adopt
is "  and stops nothing" old_is running
sleep 1; : >"$FAKE/calls"; works "moving again" adopt --yes-replace-the-data
is "  backs up what is replaced" test "$(ls -d "$work"/matura/backups/2* | wc -l)" = 2
rm "$FAKE/old/maturad"; : >"$FAKE/calls"
stops "back to a stack that was removed" "was removed" adopt --back; is "  stops nothing" not_called ' down| start '
fresh; run init "${names[@]}" --tls internal; stops "back without a move" "nothing to go back to" adopt --back
develop; run up; : >"$FAKE/new-data"
stops "an installation with data is not overwritten" "fills an empty one" adopt; is "  the development stack goes on" old_is running

fresh; develop; echo "canvas" >"$FAKE/old-databases"; adopt
is "a database of an app: its server keeps running" test "$status $(cat "$FAKE/old/postgres") $(cat "$FAKE/old/maturad")" = "0 running exited"
is "  which is said" grep -q "databases of your apps: canvas" <<<"$out"

for step in build backup restore-test old-stop load copied swap rewrap keys realm up; do
  fresh; develop; kill_at $step TERM; adopt
  is "adopt ended in $step does not succeed" test $status != 0
  case $step in build | backup | restore-test) is "  the development stack still runs" old_is running ;;
  *) is "  it says how to go on and back" grep -q "adopt --back" <<<"$out"
    if [ $step != up ]; then is "  the proxy was not started" not_called 'up -d --no-build$'; stops "  up does not start half a move" "is not finished" up; fi ;; esac
  is "  nothing of the development stack is removed" nothing_removed
  rm "$FAKE/hook.$step"; sleep 1
  if [ $step = rewrap ]; then works "  back works" adopt --back; is "  it runs again" old_is running; sleep 1; fi
  works "  the same command goes on" adopt; is "  to the end" stage_is moved
  works "  and back works" adopt --back; is "  all of it runs" old_is running
done
fresh; develop; printf '#!/bin/sh\nexit 1\n' >"$FAKE/hook.realm"; chmod +x "$FAKE/hook.realm"
adopt; is "a realm that keeps a published password is not opened to anyone" test "$status $(grep -c 'up -d --no-build$' "$FAKE/calls")" = "1 0"
fresh; develop; printf '#!/bin/sh\nexit 1\n' >"$FAKE/hook.keys"; chmod +x "$FAKE/hook.keys"
adopt; is "nor is Keycloak started while a secret needs the published key" test "$status $(grep -c 'wait keycloak' "$FAKE/calls")" = "1 0"
fresh; develop; printf '#!/bin/sh\necho "public.matura 6"; exit 1\n' >"$FAKE/hook.copied"; chmod +x "$FAKE/hook.copied"
adopt; is "a copy that lacks rows does not take the place" test "$status $(grep -c RENAME "$FAKE/calls")" = "1 0"
is "  which is said" grep -q "does not have the rows" <<<"$out"

fresh; develop; run init "${names[@]}" --tls internal; run up; run backup; b=$(newest); : >"$FAKE/new-data"; kill_at load TERM
sleep 1; run adopt --yes-replace-the-data; rm "$FAKE/hook.load"; sleep 1
works "a move given up: the data that was here before comes back with restore" restore "$b" --yes-replace-the-data; works "  and up works again" up

echo "# never"
is "the script holds no command that deletes a volume" test -z "$(grep -nE 'volume (rm|prune)|--volumes|down +-v|system prune' "$src/scripts/matura-compose")"
[ $failed = 0 ] && echo "all checks passed" || echo "some checks failed"
exit $failed
