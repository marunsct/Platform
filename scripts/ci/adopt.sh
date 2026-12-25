#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Moves a development stack with real sign-in and data to the production set-up with scripts/matura-compose adopt, for
# real (the CI job single-server-adopt; docs/guide/single-server.md, "Move a development stack here"): the move is
# interrupted and goes on, people sign in with the passwords and authenticator apps they had, an app gets its token, a
# stored secret opens; then back, and once more with the data of then. It makes the Docker projects matura-e2e-adopt and
# matura-prod and deletes them with their data: never run it where Matura is in use. Needs docker, git, openssl, curl, python3.
#
#   scripts/ci/adopt.sh
#
# When a step fails, the end of the output has the state of every container and the last lines of every log.
set -euo pipefail
cd "$(dirname "$0")/../.."
for name in id.matura.test login.matura.test; do
  [ "$(getent hosts "$name" | cut -d" " -f1)" = 127.0.0.1 ] || { echo "$name must lead to 127.0.0.1: add it to /etc/hosts" >&2; exit 2; }
done
for project in matura matura-prod matura-e2e-adopt; do
  [ -z "$(docker ps -aq --filter "label=com.docker.compose.project=$project")" ] || { echo "this machine has a Docker project $project: nothing was done" >&2; exit 2; }
done
work=$(mktemp -d)
export MATURA_HOME=$work/matura
dev=$work/development repo=$work/server mc=$work/server/scripts/matura-compose
host=id.matura.test login=login.matura.test root=$MATURA_HOME/matura-root.crt
old=http://localhost:6001 old_login=http://localhost:6002
summary=${GITHUB_STEP_SUMMARY:-/dev/null}
step="before the first step" receiver=""

dc() { # the development stack, as its owner starts it
  MATURA_COMPOSE_AUTH=oidc docker compose -p matura-e2e-adopt -f "$dev/deploy/compose/compose.yaml" "$@"
}
new() { # Compose as matura-compose calls it, to look at the stack
  MATURA_IMAGE_TAG=$(git -C "$repo" rev-parse HEAD | cut -c1-12) docker compose -p matura-prod --env-file "$MATURA_HOME/prod.env" \
    -f "$repo/deploy/compose/compose.prod.yaml" --profile openfga "$@"
}
step() { step=$1; printf '\n######## %s   (%s)\n' "$1" "$(date +%T)"; }
fail() { echo "FAILED: $*" >&2; exit 1; }
finish() {
  local status=$? id
  trap - EXIT
  set +e
  if [ "$status" != 0 ]; then
    printf '\n######## FAILED in the step: %s (status %s)\n' "$step" "$status"
    echo "Moving a development stack: failed in the step **$step**" >>"$summary"
    df -h / | tail -n 1; free -m | sed -n 2p
    docker ps -a --format '{{.Names}}\t{{.Status}}\t{{.Image}}'
    for id in $(docker ps -aq --filter label=com.docker.compose.service); do
      printf '\n======== %s\n' "$(docker inspect -f '{{.Name}} exit {{.State.ExitCode}}, out of memory {{.State.OOMKilled}}, restarts {{.RestartCount}} {{.State.Error}}' "$id")"
      docker logs --tail 60 "$id" 2>&1 | cut -c1-600
    done
    [ ! -f "$MATURA_HOME/state/adopt" ] || cat "$MATURA_HOME/state/adopt"
    [ ! -f "$MATURA_HOME/state/adopt-realm.txt" ] || cat "$MATURA_HOME/state/adopt-realm.txt"
    printf '\n######## that was: %s\n' "$step"
  fi
  [ -z "$receiver" ] || kill "$receiver" 2>/dev/null
  [ ! -f "$MATURA_HOME/prod.env" ] || new down --volumes --timeout 5 >/dev/null 2>&1
  dc down --volumes --timeout 5 >/dev/null 2>&1
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT
old_signin() { python3 -I scripts/ci/single_server_signin.py - "$old" "$old_login" "$@"; }
new_signin() { python3 -I scripts/ci/single_server_signin.py "$root" "$host" "$login" "$@"; }
old_sql() { dc exec -T postgres psql -X -At -v ON_ERROR_STOP=1 -U postgres "$@"; }
volumes() { docker volume ls -q --filter label=com.docker.compose.project=matura-e2e-adopt | sort | xargs docker volume inspect -f '{{.Name}} {{.CreatedAt}}'; }
containers() { docker ps -aq --no-trunc --filter label=com.docker.compose.project=matura-e2e-adopt | sort; }
says() { grep -qF -- "$1" "$2" || { cat "$2"; fail "the output does not say: $1"; }; }

step "a checkout for each stack"
mkdir "$work/origin"
git archive HEAD | tar xf - -C "$work/origin"
git -C "$work/origin" init -q -b main
git -C "$work/origin" add -A
git -C "$work/origin" -c user.name=ci -c user.email=ci@matura.test commit -qm one
for folder in "$dev" "$repo"; do
  git clone -q "$work/origin" "$folder"
  [ ! -d keycloak/extensions/.maven-repo ] || cp -a keycloak/extensions/.maven-repo "$folder/keycloak/extensions/"
done

step "a development stack with real sign-in"
dc up -d --build --quiet-pull
for _ in $(seq 120); do curl -fs -m 2 -o /dev/null "$old/healthz/ready" && break; sleep 1; done
curl -fsS -m 5 -o /dev/null "$old/healthz/ready"
for service in keycloak-dev-setup keycloak-realm-update; do
  [ "$(timeout 300 docker wait "$(dc ps -aq "$service")")" = 0 ] || fail "$service"
done

step "two people, two organisations, an app and a webhook"
for who in cora ben; do
  dc exec -T maturad /maturad operator add "$who@matura.test" --name "$who Example" >"$work/$who.txt"
  old_signin "$work/$who.json" "$who@matura.test" "$(sed -n 's/^ *Password  *\([^ ]*\).*/\1/p' "$work/$who.txt")"
done
hook=$(python3 -I scripts/ci/adopt_seed.py "$old" e2e/fixtures/agentcanvas-manifest.json "$work/cora.json" "$work/ben.json")
echo "webhook $hook"
# Ben's only second factor becomes a security key of the old address, which can never work at the new one
old_sql -d keycloak >/dev/null <<'SQL'
DELETE FROM credential WHERE type <> 'password' AND user_id = (SELECT id FROM user_entity WHERE username = 'ben@matura.test');
INSERT INTO credential (id, type, user_id, created_date, user_label, secret_data, credential_data, priority)
  SELECT 'c1000000-0000-4000-8000-000000000001', 'webauthn', id, 0, 'key', '{}',
    '{"aaguid":"00000000-0000-0000-0000-000000000000","credentialId":"AQID","counter":0,"attestationStatementFormat":"none","credentialPublicKey":"AQID","transports":[]}', 30
  FROM user_entity WHERE username = 'ben@matura.test';
SQL
volumes >"$work/volumes"; containers >"$work/containers"

step "adopt --check"
"$mc" adopt --check | tee "$work/check.txt"
says "http://localhost:7777/*" "$work/check.txt"
says "with MATURA_OUTBOUND_ALLOW=172.17.0.1" "$work/check.txt"
[ ! -e "$MATURA_HOME/prod.env" ] || fail "--check wrote settings"
curl -fsS -m 5 -o /dev/null "$old/healthz/ready"

step "adopt, interrupted while Keycloak still has its published passwords"
setsid "$mc" adopt --host "$host" --login-host "$login" --tls internal --openfga on >"$work/first.log" 2>&1 &
first=$!
until grep -q '^== Giving Keycloak' "$work/first.log"; do kill -0 "$first" 2>/dev/null || { cat "$work/first.log"; fail "it ended by itself"; }; sleep 0.5; done
sleep 2; kill -TERM -- "-$first"; wait "$first" || true
cat "$work/first.log"
if "$mc" up >"$work/up.txt" 2>&1; then cat "$work/up.txt"; fail "up started half a move"; fi
says "is not finished" "$work/up.txt"
[ -z "$(docker ps -q --filter label=com.docker.compose.project=matura-prod --filter label=com.docker.compose.service=caddy)" ] || fail "the proxy runs"

step "adopt goes on"
"$mc" adopt | tee "$work/adopt.txt"
says "all as before" "$work/adopt.txt"
says "proven: the old administrator's password is refused" "$work/adopt.txt"
says "proven: the old client secret is refused" "$work/adopt.txt"
says "ben@matura.test: 1 passkeys or security keys" "$work/adopt.txt"
[ -z "$(docker ps -q --filter label=com.docker.compose.project=matura-e2e-adopt)" ] || fail "a container of the development stack still runs"
"$mc" ca | head -n 1

step "people sign in as before, at the new address"
cp "$work/cora.json" "$work/cora-old.json"
new_signin "$work/cora.json"
new_signin "$work/ben.json"

step "the app gets a token from the new issuer"
SIGNIN_CLIENT=agentcanvas SIGNIN_CALLBACK=http://localhost:7777/callback new_signin "$work/cora.json"

step "a secret sealed in the development stack opens"
cat >"$work/receiver.py" <<'PY'
import http.server
class Hook(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"])); print(self.headers.get("Matura-Signature"), flush=True)
        self.send_response(204); self.end_headers()
http.server.HTTPServer(("0.0.0.0", 7777), Hook).serve_forever()
PY
python3 -I "$work/receiver.py" >"$work/received.txt" 2>&1 & receiver=$!
echo MATURA_OUTBOUND_ALLOW=172.17.0.1 >>"$MATURA_HOME/maturad.env"
"$mc" up
new_signin "$work/cora.json"
token=$(python3 -I -c 'import json, sys; print(json.load(open(sys.argv[1]))["token"])' "$work/cora.json")
curl -fsS --cacert "$root" -X POST -H "Authorization: Bearer $token" "https://$host/admin/v1/apps/agentcanvas/webhooks/$hook/test" | tee "$work/hook.json"
grep -q '"ok": *true' "$work/hook.json" || fail "the test event did not arrive"
grep -q 'v1=' "$work/received.txt" || fail "it was not signed"

step "what the proxy publishes, a backup, and the state"
python3 -I deploy/test_caddy.py "$root" "$host" "$login"
"$mc" backup
"$mc" restore-test
"$mc" status

step "back"
"$mc" adopt --back | tee "$work/back.txt"
says "all as before the move" "$work/back.txt"
[ "$(volumes)" = "$(cat "$work/volumes")" ] || fail "a volume of the development stack is another one"
[ "$(containers)" = "$(cat "$work/containers")" ] || fail "a container of the development stack is another one"
old_signin "$work/cora-old.json"
[ -z "$(docker ps -q --filter label=com.docker.compose.project=matura-prod)" ] || fail "the new stack still runs"

step "and once more, with the data of now"
old_sql -d matura -c "UPDATE tenant SET name = 'Changed after going back' WHERE slug = 'beta'" >/dev/null
if "$mc" adopt >"$work/again.txt" 2>&1; then cat "$work/again.txt"; fail "adopt replaced data unasked"; fi
says "fills an empty one" "$work/again.txt"
"$mc" adopt --yes-replace-the-data
[ "$(new exec -T postgres psql -X -At -U postgres -d matura -c "select name from tenant where slug = 'beta'")" = "Changed after going back" ] || fail "the data is not that of now"
new_signin "$work/cora-old.json"

step "no secret in any log or output"
new logs >"$work/services.log" 2>&1
while IFS='=' read -r name value; do
  case "$name" in *PASSWORD | *TOKEN | *SECRET | *KEK | MATURA_OPENFGA_KEY) ;; *) continue ;; esac
  [ "${#value}" -lt 20 ] || ! grep -rqF -- "$value" "$work/services.log" "$MATURA_HOME/log" "$MATURA_HOME/state" "$work"/*.txt "$work"/*.log || fail "$name is in a log"
done <"$MATURA_HOME/prod.env"
echo ok
echo "a development stack moved, went back and moved again" | tee -a "$summary"
