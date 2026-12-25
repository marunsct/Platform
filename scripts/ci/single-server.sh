#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Runs scripts/matura-compose for real, as docs/guide/single-server.md says, on a machine that has nothing else on ports
# 80 and 443 (the CI job single-server): init, up, an operator's sign-in, what the proxy publishes, backups, an upgrade,
# both ways back, a certificate of one's own. It makes the Docker project matura-prod and deletes it with its data: never run
# it where Matura is in use. Needs docker, git, openssl, gpg, curl and python3.
#
#   scripts/ci/single-server.sh
#
# When a step fails, the end of the output has the state of every container and the last lines of every log.
set -euo pipefail
cd "$(dirname "$0")/../.."
for name in id.matura.test login.matura.test; do
  [ "$(getent hosts "$name" | cut -d" " -f1)" = 127.0.0.1 ] || { echo "$name must lead to 127.0.0.1: add it to /etc/hosts" >&2; exit 2; }
done
if [ -n "$(docker ps -aq --filter label=com.docker.compose.project=matura-prod)" ] || docker volume inspect matura-prod_prod_pgdata >/dev/null 2>&1; then
  echo "this machine has a Docker project matura-prod: nothing was done" >&2; exit 2
fi
work=$(mktemp -d)
export MATURA_HOME=$work/matura
repo=$work/checkout mc=$work/checkout/scripts/matura-compose host=id.matura.test login=login.matura.test
root=$MATURA_HOME/matura-root.crt who=operator@matura.test
summary=${GITHUB_STEP_SUMMARY:-/dev/null}
step="before the first step"

dc() { # Compose as the script calls it, to look at the stack
  MATURA_IMAGE_TAG=$(cut -c1-12 "$MATURA_HOME/state/deployed") docker compose -p matura-prod --env-file "$MATURA_HOME/prod.env" \
    -f "$repo/deploy/compose/compose.prod.yaml" --profile openfga "$@"
}
step() { step=$1; printf '\n######## %s   (%s)\n' "$1" "$(date +%T)"; }
fail() { echo "FAILED: $*" >&2; exit 1; }
finish() {
  local status=$? s id
  trap - EXIT
  set +e
  if [ "$status" != 0 ]; then
    printf '\n######## FAILED in the step: %s (status %s)\n' "$step" "$status"
    echo "Single server: failed in the step **$step**" >>"$summary"
    df -h / | tail -n 1; free -m | sed -n 2p
    docker ps -a --format '{{.Names}}\t{{.Status}}\t{{.Image}}'
    for id in $(docker ps -aq --filter label=com.docker.compose.project=matura-prod); do
      docker inspect -f '{{.Name}} exit {{.State.ExitCode}}, out of memory {{.State.OOMKilled}}, restarts {{.RestartCount}} {{.State.Error}}{{with .State.Health}}, {{.Status}}: {{range .Log}}[{{.ExitCode}} {{.Output}}]{{end}}{{end}}' "$id" | cut -c1-600
    done
    for s in postgres migrate keycloak keycloak-realm-update maturad openfga-migrate openfga caddy; do
      printf '\n======== the last lines of %s\n' "$s"; dc logs --no-log-prefix --tail 60 "$s" 2>&1 | cut -c1-600
    done
    printf '\n######## that was: %s\n' "$step"
  fi
  [ ! -f "$MATURA_HOME/state/deployed" ] || dc down --volumes --timeout 5 >/dev/null 2>&1
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT
refused() { # refused <what it must say> <arguments…>
  local want=$1 out; shift
  if out=$("$mc" "$@" 2>&1); then echo "$out"; fail "matura-compose $* went on"; fi
  grep -qF -- "$want" <<<"$out" || { echo "$out"; fail "matura-compose $* did not say: $want"; }
  echo "ok    matura-compose $* stops: $want"
}
signs_in() { python3 -I scripts/ci/single_server_signin.py "$root" "$host" "$login" "$work/operator.json" "$@"; }
sql() { dc exec -T postgres psql -X -At -v ON_ERROR_STOP=1 -U postgres -d matura -c "$1"; }
memory() { # memory <when>: what each container uses, for the guide's figures
  { printf '\n**Memory %s**\n\n| Container | Now | Highest |\n|---|---|---|\n' "$1"
    for id in $(dc ps -q); do
      cgroup=$(docker inspect -f '/sys/fs/cgroup/system.slice/docker-{{.Id}}.scope/memory.peak' "$id")
      printf '| %s | %s MB |\n' "$(docker stats --no-stream --format '{{.Name}} | {{.MemUsage}}' "$id")" \
        "$(($(cat "$cgroup" 2>/dev/null || echo 0) / 1048576))"
    done; } | tee -a "$summary"
  for id in $(dc ps -q); do
    [ "$(docker inspect -f '{{.State.OOMKilled}} {{.RestartCount}}' "$id")" = "false 0" ] || fail "$(docker inspect -f '{{.Name}}' "$id") was restarted or ran out of memory"
  done
}

step "a checkout with three versions"
# this commit; one with a further table; one with a change that older versions cannot work beside
mkdir "$work/origin"
git archive HEAD | tar xf - -C "$work/origin"
commit() { git -C "$work/origin" add -A; git -C "$work/origin" -c user.name=ci -c user.email=ci@matura.test commit -qm "$1"; git -C "$work/origin" rev-parse HEAD; }
git -C "$work/origin" init -q -b main
one=$(commit one)
git clone -q "$work/origin" "$repo"
[ ! -d keycloak/extensions/.maven-repo ] || cp -a keycloak/extensions/.maven-repo "$repo/keycloak/extensions/"
echo "one ${one:0:12}"

step "init"
"$mc" init --host "$host" --login-host "$login" --tls internal --openfga on
[ "$(stat -c %a "$MATURA_HOME/prod.env")" = 600 ] || fail "prod.env can be read by others"

step "a first start that is interrupted"
setsid "$mc" up >"$work/first.log" 2>&1 &
first=$!
until grep -q '^== Starting' "$work/first.log"; do kill -0 "$first" 2>/dev/null || { cat "$work/first.log"; fail "it ended by itself"; }; sleep 1; done
sleep 4; kill -TERM -- "-$first"; wait "$first" || true
tail -n 5 "$work/first.log"

step "up"
"$mc" up
echo "The proxy's image, to pin: $(docker image inspect -f '{{join .RepoDigests " "}}' caddy:2 2>/dev/null || echo pinned)"
"$mc" ca | head -n 1

step "the realm, as a production start made it"
# shellcheck disable=SC2016 # Python's
# read with the realm update's own container: the proxy does not publish Keycloak's admin API
dc run --rm --no-deps -T keycloak-realm-update python3 -I -B -c '
import sys; sys.path.insert(0, "/keycloak")
from require_operator_second_factor import Keycloak, admin_token
k = Keycloak("http://keycloak:6002", "matura", admin_token("http://keycloak:6002")); r = k.call("GET", "")
print("sslRequired", r["sslRequired"], "| mail server", {f: v for f, v in r["smtpServer"].items() if f != "password"})
for c in k.call("GET", "/clients"): print(" ", c["clientId"], c.get("redirectUris"))
assert not r["smtpServer"].get("host"), "without a mail server the realm has one"
assert "${" not in str(r["smtpServer"]), "a placeholder was kept as it is"'

step "an operator signs in"
"$mc" operator add "$who" --name "Cora Operator" >"$work/operator.txt" || { sed 's/Password .*/Password …/' "$work/operator.txt"; fail "operator add"; }
password=$(sed -n 's/^ *Password  *\([^ ]*\).*/\1/p' "$work/operator.txt")
[ -n "$password" ] || fail "operator add printed no password"
signs_in "$who" "$password"
memory "after a sign-in"

step "what the proxy publishes"
python3 -I deploy/test_caddy.py "$root" "$host" "$login"
published=$(docker ps --filter label=com.docker.compose.project=matura-prod --format '{{.Names}} {{.Ports}}' | grep -- '->' || true)
echo "$published"
[[ $published = *caddy* && $published != *$'\n'* ]] || fail "something else than the proxy publishes a port"

step "backup and restore-test"
"$mc" backup
"$mc" restore-test
gpg --homedir "$(mkdir -m 700 "$work/gpg"; echo "$work/gpg")" --batch --quiet --passphrase '' --quick-generate-key backup@matura.test future-default default never
gpg --homedir "$work/gpg" --armor --export >"$work/backup.pub"
gpg --homedir "$work/gpg" --batch --armor --export-secret-keys >"$work/backup.sec"
sed -i "s#^MATURA_BACKUP_RECIPIENT=.*#MATURA_BACKUP_RECIPIENT=$work/backup.pub#" "$MATURA_HOME/prod.env"
"$mc" backup
MATURA_BACKUP_IDENTITY=$work/backup.sec "$mc" restore-test
newest=$(scripts/backup.sh latest "$MATURA_HOME/backups")
gpg --homedir "$work/gpg" --batch --quiet --decrypt "$newest/prod.env.gpg" 2>/dev/null | cmp - "$MATURA_HOME/prod.env" || fail "prod.env is not in the encrypted backup"
[ -s "$newest/maturad.env.gpg" ] || fail "maturad.env is not in the encrypted backup"
sed -i "s#^MATURA_BACKUP_RECIPIENT=.*#MATURA_BACKUP_RECIPIENT=#" "$MATURA_HOME/prod.env"

step "upgrade"
echo 'CREATE TABLE ci_two (id int);' >"$work/origin/internal/store/migrations/9998_ci_two.sql"
two=$(commit two); echo "two ${two:0:12}"
"$mc" upgrade --check
"$mc" upgrade | tee "$work/upgrade.txt"
grep -q "all as before" "$work/upgrade.txt" || fail "the counts differ"
[ "$(sql "select to_regclass('ci_two')")" = ci_two ] || fail "the new version did not migrate"
signs_in
memory "after an upgrade"

step "rollback, with the data as it is"
"$mc" rollback
[ "$(git -C "$repo" rev-parse HEAD)" = "$one" ] || fail "the checkout is not at the version before"
"$mc" status
signs_in

step "upgrade that needs the backup to go back"
printf -- '-- matura:breaks-older-binaries\nCREATE TABLE ci_three (id int);\n' >"$work/origin/internal/store/migrations/9999_ci_three.sql"
three=$(commit three); echo "three ${three:0:12}"
"$mc" upgrade
refused "needs the data from before the upgrade" rollback
"$mc" rollback --yes-replace-the-data
[ -z "$(sql "select to_regclass('ci_three')")" ] || fail "the data is not that of the backup"
"$mc" status
signs_in

step "other settings: a mail server, addresses for operators, a certificate of one's own"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj "/CN=$host" \
  -addext "subjectAltName=DNS:$host,DNS:$login" -keyout "$work/own.key" -out "$work/own.pem" 2>/dev/null
chmod 600 "$work/own.key"
"$mc" init --force --tls files --cert "$work/own.pem" --key "$work/own.key" --operator-addresses 203.0.113.0/24 \
  --smtp-host smtp.matura.test --smtp-from no-reply@matura.test >/dev/null
"$mc" up
python3 -I deploy/test_caddy.py "$work/own.pem" "$host" "$login" --operators-fenced
dc logs --no-log-prefix keycloak-realm-update | grep -F "The realm sends mail through smtp.matura.test." || fail "the realm did not get the mail server"

step "no secret in any log or output"
dc logs >"$work/services.log" 2>&1
while IFS='=' read -r name value; do
  case "$name" in *PASSWORD | *TOKEN | *SECRET | *KEK | MATURA_OPENFGA_KEY) ;; *) continue ;; esac
  [ "${#value}" -lt 20 ] || ! grep -rqF -- "$value" "$work/services.log" "$MATURA_HOME/log" "$MATURA_HOME/state" || fail "$name is in a log"
done <"$MATURA_HOME/prod.env"
! grep -rqF -- "$password" "$MATURA_HOME/log" || fail "the operator's first password is in a log"
echo "ok"

step "down"
"$mc" down
docker volume inspect matura-prod_prod_pgdata >/dev/null || fail "down took the data"
[ -z "$(docker ps -aq --filter label=com.docker.compose.project=matura-prod)" ] || fail "down left containers"
echo "The proxy's image, to pin: $(docker image inspect -f '{{join .RepoDigests " "}}' caddy:2 2>/dev/null || echo 'pinned')" | tee -a "$summary"
echo "all steps passed" | tee -a "$summary"
