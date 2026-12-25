#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Runs the whole product end to end against its own copy of the Compose stack (docs/guide/end-to-end-tests.md):
#   scripts/e2e.sh                       everything
#   scripts/e2e.sh portal [playwright arguments…]   only the portal's browser tests
#   scripts/e2e.sh scripts               only the onboarding, identity and Python SDK scripts
#   scripts/e2e.sh jobs                only the sample FastAPI and Celery app on the Valkey profile
#   scripts/e2e.sh quickstart            only the quick start (make quickstart), as a stack of its own; not in "everything"
#   scripts/e2e.sh examples [playwright arguments…]   only the apps of examples/, as a stack of its own; not in "everything"
#   scripts/e2e.sh conformance           only matura-conformance against the Python SDK sample app (no stack)
# Needs Docker with Compose, Node 24, uv, curl; Linux (the conformance checker built in Docker runs on this machine).
#
#   E2E_PORT_BASE   first of the ports used, default 27000: maturad +1, Keycloak +2, Mailpit +3, OpenFGA +4, the mock
#                   identity providers +5 (OpenID Connect) and +6 (SAML), the sample app +7 (browser tests) and +8
#                   (conformance), the conformance issuer +9, the sample FastAPI and Celery app +10, conformance's Valkey
#                   +11 and the address the checker gives its sample as that instance +12, the apps of examples/ +20
#                   (FastAPI), +21 (Go), +22 (MCP), +23 (Next.js) and +24 (Express)
#   E2E_PROJECT     Compose project name, default matura-e2e (quickstart and examples: matura-e2e-<mode>). Its containers and VOLUMES are removed before and after.
#   E2E_KEEP=1      leave the stack running afterwards (and reuse its data on the next run)
#   E2E_INSTALL_DEPS=1  also install the browser's system packages (CI; needs root)
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

what=${1:-all}
[ $# -eq 0 ] || shift
case $what in all | portal | scripts | jobs | conformance | quickstart | examples) ;; *)
  echo "usage: $0 [all|portal|scripts|jobs|conformance|quickstart|examples]" >&2; exit 2 ;; esac

overlay=e2e/compose.yaml project=${E2E_PROJECT:-matura-e2e}
[ "$what" != quickstart ] || overlay=deploy/compose/quickstart.yaml project=${E2E_PROJECT:-matura-e2e-quickstart}
[ "$what" != examples ] || overlay=e2e/examples.yaml project=${E2E_PROJECT:-matura-e2e-examples}
[ "$project" != matura ] || { echo "E2E_PROJECT=matura is the development stack; this script deletes its volumes" >&2; exit 2; }
[ "$project" != matura-quickstart ] || { echo "E2E_PROJECT=matura-quickstart is make quickstart's; this script deletes its volumes" >&2; exit 2; }
base=${E2E_PORT_BASE:-27000}
export MATURA_COMPOSE_PORT=$((base + 1)) MATURA_COMPOSE_KEYCLOAK_PORT=$((base + 2))
export MATURA_COMPOSE_MAILPIT_PORT=$((base + 3)) MATURA_COMPOSE_OPENFGA_PORT=$((base + 4))
export MATURA_E2E_IDP_PORT=$((base + 5))
export MATURA_E2E_MATURAD=http://localhost:$MATURA_COMPOSE_PORT
export MATURA_E2E_KEYCLOAK=http://localhost:$MATURA_COMPOSE_KEYCLOAK_PORT
export MATURA_E2E_MAILPIT=http://localhost:$MATURA_COMPOSE_MAILPIT_PORT
export MATURA_E2E_MOCKIDP=http://localhost:$MATURA_E2E_IDP_PORT
export MATURA_E2E_SAMLIDP_PORT=$((base + 6))
export MATURA_E2E_SAMLIDP=http://localhost:$MATURA_E2E_SAMLIDP_PORT
export MATURA_E2E_NOTES=http://localhost:$((base + 7))
export MATURA_E2E_JOBS_PORT=$((base + 10))
export MATURA_E2E_JOBS=http://localhost:$MATURA_E2E_JOBS_PORT
export MATURA_E2E_PSQL="docker exec -i $project-postgres-1 psql -U postgres -d matura"
export PLAYWRIGHT_BROWSERS_PATH=${PLAYWRIGHT_BROWSERS_PATH:-$root/e2e/.browsers}

compose() { docker compose -p "$project" -f deploy/compose/compose.yaml -f "$overlay" "$@"; }
# the services of the Compose profiles: Valkey and the sample app that uses it
profiles=(--profile valkey --profile jobs)
case $what in quickstart | examples) profiles=(--profile valkey) ;; esac
remove_stack() { compose "${profiles[@]}" down -v --remove-orphans >/dev/null 2>&1 || true; }
step() { printf '\n== %s\n' "$*"; }
# wait_for <url>: up to three minutes
wait_for() {
  local i
  for i in $(seq 180); do
    curl -fsS -m 2 -o /dev/null "$1" 2>/dev/null && return
    sleep 1
  done
  echo "no answer from $1" >&2
  return 1
}

# tool <name>: a command of e2e/tools.Dockerfile, copied to e2e/.cache/<name>
tool() {
  local image=$project-tools tools
  mkdir -p e2e/.cache
  docker build -q -f e2e/tools.Dockerfile -t "$image" . >/dev/null
  tools=$(docker create "$image")
  docker cp "$tools:/$1" "e2e/.cache/$1"
  docker rm "$tools" >/dev/null
}

app_pid=
notes_pid=
worker_pid=
valkey_name=
stack=
cleanup() {
  status=$?
  if [ -n "$worker_pid" ]; then
    kill "$worker_pid" 2>/dev/null || true
    wait "$worker_pid" 2>/dev/null || true
  fi
  [ -z "$valkey_name" ] || docker rm -f -v "$valkey_name" >/dev/null 2>&1 || true
  if [ -n "$app_pid" ]; then
    kill "$app_pid" 2>/dev/null || true
    wait "$app_pid" 2>/dev/null || true
  fi
  if [ -n "$notes_pid" ]; then
    kill "$notes_pid" 2>/dev/null || true
    wait "$notes_pid" 2>/dev/null || true
  fi
  if [ -n "$stack" ]; then
    if [ $status -ne 0 ]; then
      if [ "$what" = examples ]; then
        for service in example-fastapi example-go example-mcp example-nextjs example-express; do
          printf '\n--- the end of the log of %s\n' "$service"
          compose logs --no-color --no-log-prefix --tail 60 "$service" 2>&1 || true
        done
        compose ps -a || true
      fi
      mkdir -p e2e/test-results
      compose "${profiles[@]}" logs --no-color >e2e/test-results/compose.log 2>&1 || true
      echo "the stack's logs are in e2e/test-results/compose.log; the last warnings and errors in them:" >&2
      grep -E '^(maturad|keycloak)-1 .*(WARN|ERROR|Matura:)' e2e/test-results/compose.log | tail -n 25 | cut -c1-500 >&2 || true
    fi
    if [ -n "${E2E_KEEP:-}" ]; then
      echo "the stack is still running: docker compose -p $project down -v removes it" >&2
    else
      remove_stack
    fi
  fi
  exit $status
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# start_stack <dev|oidc>: how maturad authenticates
start_stack() {
  stack=1
  # exported: every later compose command here keeps this mode, whatever deploy/compose/.env says
  export MATURA_COMPOSE_AUTH=$1
  # both languages, for e2e/tests/language.spec.ts; the other tests' browsers ask for English
  export MATURA_COMPOSE_LANGUAGES=en,ja
  compose up -d --build --quiet-pull
  wait_for "$MATURA_E2E_MATURAD/healthz/ready"
  # docker wait and not "compose wait": some Compose releases find no container once the service has exited
  local setup
  setup=$(compose ps -a -q keycloak-dev-setup)
  [ -n "$setup" ] && [ "$(docker wait "$setup")" = 0 ] || { compose logs keycloak-dev-setup >&2; return 1; }
  # the realm's languages, among others, come from here
  setup=$(compose ps -a -q keycloak-realm-update)
  [ -n "$setup" ] && [ "$(docker wait "$setup")" = 0 ] || { compose logs keycloak-realm-update >&2; return 1; }
  [ "$what" != examples ] || return 0 # its overlay has no other identity providers
  wait_for "$MATURA_E2E_MOCKIDP/.well-known/openid-configuration"
  wait_for "$MATURA_E2E_SAMLIDP/saml/metadata"
}

if [ "$what" != conformance ]; then
  if [ "$what" != jobs ]; then
    step "browser"
    (cd e2e && npm ci --no-audit --no-fund && npx playwright install ${E2E_INSTALL_DEPS:+--with-deps} chromium)
  fi
  if [ "$what" = examples ]; then
    export MATURA_E2E_FASTAPI_PORT=$((base + 20)) MATURA_E2E_GO_PORT=$((base + 21)) MATURA_E2E_MCP_PORT=$((base + 22))
    export MATURA_E2E_NEXTJS_PORT=$((base + 23)) MATURA_E2E_EXPRESS_PORT=$((base + 24))
    MATURA_E2E_SESSION_SECRET=$(head -c 32 /dev/urandom | base64)
    export MATURA_E2E_SESSION_SECRET
  fi
  step "stack ($project, maturad on $MATURA_E2E_MATURAD)"
  [ -n "${E2E_KEEP:-}" ] || remove_stack
  case $what in jobs) start_stack dev ;; quickstart) ;; *) start_stack oidc ;; esac
fi

if [ "$what" = quickstart ]; then
  # as make quickstart starts it, with other ports: the seed file names the sample app's
  export MATURA_QUICKSTART_APP_PORT=$((base + 7)) MATURA_QUICKSTART_SEED=$root/e2e/.cache/quickstart-seed.json
  mkdir -p e2e/.cache
  sed "s|http://localhost:6010/|http://localhost:$MATURA_QUICKSTART_APP_PORT/|g" deploy/compose/quickstart-seed.json \
    >"$MATURA_QUICKSTART_SEED"
  stack=1
  compose up -d --build --quiet-pull --wait
  step "the quick start's people sign in"
  # results of its own: Playwright empties the folder it writes to
  quickstart_tests() { (cd e2e && MATURA_E2E_QUICKSTART=1 npx playwright test --output test-results/quickstart "$@"); }
  quickstart_tests
  step "a restart leaves everything as it is"
  compose restart maturad
  for _ in $(seq 60); do
    ! compose logs --no-color maturad | grep 'not seeding: this installation already has people' >/dev/null || break
    sleep 1
  done
  compose logs --no-color maturad | grep 'not seeding: this installation already has people'
  wait_for "$MATURA_E2E_MATURAD/healthz/ready"
  quickstart_tests --grep operator
fi

if [ "$what" = examples ]; then
  # each app's own manifest, with the port it has here
  mkdir -p e2e/.cache/examples
  for app in fastapi:6010 go:6011 mcp:6012 nextjs:6013 express:6014; do
    port=MATURA_E2E_$(tr '[:lower:]' '[:upper:]' <<<"${app%:*}")_PORT
    sed "s|http://localhost:${app#*:}/|http://localhost:${!port}/|g" "examples/${app%:*}/matura.yaml" \
      >"e2e/.cache/examples/${app%:*}.yaml"
    wait_for "http://localhost:${!port}/healthz"
  done
  tool matura
  step "every example signs in"
  (cd e2e && MATURA_E2E_EXAMPLES=1 MATURA_E2E_CLI=$root/e2e/.cache/matura \
    MATURA_E2E_AGENT="docker exec -i -e AGENT_CLIENT_ID -e AGENT_CLIENT_SECRET $project-example-mcp-1 python agent.py" \
    npx playwright test "$@") || {
    code=$?
    find e2e/test-results -name error-context.md -exec sh -c 'echo "--- $1"; head -c 6000 "$1"' _ {} \; || true
    exit "$code"
  }
fi

if [ "$what" = all ] || [ "$what" = portal ]; then
  step "the sample app, for the browser tests of choosing an organisation ($MATURA_E2E_NOTES)"
  MATURA_ISSUER=$MATURA_E2E_KEYCLOAK/realms/matura MATURA_AUDIENCE=notes MATURA_WEBHOOK_SECRET=whsec_e2e_notes \
    MATURA_URL=$MATURA_E2E_MATURAD NOTES_URL=$MATURA_E2E_NOTES \
    uv run --project sdk/python --frozen --extra fastapi --extra sqlalchemy --with uvicorn --with authlib==1.9.5 \
    uvicorn --app-dir e2e/fixtures notes_app:app --port $((base + 7)) --log-level warning &
  notes_pid=$!
  wait_for "$MATURA_E2E_NOTES/openapi.json"
  step "portal browser tests"
  (cd e2e && npx playwright test "$@") || {
    code=$?
    # what each failed page showed; the uploaded results hold the rest
    find e2e/test-results -name error-context.md -exec sh -c 'echo "--- $1"; head -c 6000 "$1"' _ {} \; || true
    exit "$code"
  }
  kill "$notes_pid" && { wait "$notes_pid" 2>/dev/null || true; }
  notes_pid=
fi

if [ "$what" = all ] || [ "$what" = scripts ]; then
  step "onboarding: sign-up, invitation, token claims"
  PLAYWRIGHT_MODULE="$root/e2e/node_modules/playwright/index.mjs" node scripts/e2e_invite_signup.mjs
  step "identity: second factors, sessions, single sign-on, matura login"
  tool matura
  MATURA_E2E_CLI=$root/e2e/.cache/matura uv run --no-project --with requests --with beautifulsoup4 python scripts/e2e_identity.py
  step "organisations: which one a token is for, the chooser, switching"
  uv run --no-project --with requests --with beautifulsoup4 python scripts/e2e_organisations.py
  step "Python SDK: bootstrap and change feed (maturad in development authentication)"
  start_stack dev
  uv run --project sdk/python --frozen python scripts/e2e_python_sdk.py "$MATURA_E2E_MATURAD"
fi

if [ "$what" = all ] || [ "$what" = jobs ]; then
  step "linked services: the sample FastAPI and Celery app for two organisations (maturad in development authentication)"
  start_stack dev
  compose --profile valkey up -d --quiet-pull --wait valkey
  MATURA_E2E_COMPOSE="docker compose -p $project -f deploy/compose/compose.yaml -f e2e/compose.yaml ${profiles[*]}" \
    uv run --no-project --with requests python scripts/e2e_jobs.py
fi

if [ "$what" = all ] || [ "$what" = conformance ]; then
  step "conformance: the Python SDK's sample app"
  tool matura-conformance
  export MATURA_ISSUER=http://127.0.0.1:$((base + 9))/realms/conformance MATURA_AUDIENCE=notes
  export MATURA_WEBHOOK_SECRET=whsec_e2e_conformance
  uv run --project sdk/python --frozen --extra fastapi --extra sqlalchemy --with uvicorn \
    uvicorn --app-dir e2e/fixtures notes_app:app --port $((base + 8)) --log-level warning &
  app_pid=$!
  e2e/.cache/matura-conformance --app "http://127.0.0.1:$((base + 8))" --manifest e2e/fixtures/notes-manifest.json \
    --webhook-secret "$MATURA_WEBHOOK_SECRET" --issuer-addr "127.0.0.1:$((base + 9))" --wait 60s
  kill "$app_pid" && { wait "$app_pid" 2>/dev/null || true; }
  app_pid=

  step "conformance, level 3: cache keys and tasks of the Python SDK's sample app, honest and leaky"
  valkey_name=$project-conformance-valkey
  docker rm -f -v "$valkey_name" >/dev/null 2>&1 || true
  docker run -d --name "$valkey_name" -p "127.0.0.1:$((base + 11)):6379" \
    valkey/valkey:9-alpine@sha256:ae04a5023e8dcdcf6aee74542ca38e1e55769bad888e7b2fb99c232b6a63b21a \
    valkey-server --save "" --requirepass conformance-admin >/dev/null
  until docker exec "$valkey_name" valkey-cli -a conformance-admin --no-auth-warning ping 2>/dev/null | grep -q PONG; do
    sleep 0.2
  done
  export MATURA_AUDIENCE=linked MATURA_URL=http://127.0.0.1:$((base + 9)) MATURA_APP=linked MATURA_CLIENT_ID=linked
  export MATURA_CLIENT_SECRET=conformance-secret
  run_sample=(uv run --project sdk/python --frozen --extra fastapi --extra cache --extra celery --with uvicorn)
  # level3 <leak> <report>: the app and its worker, then the checker; fails when a check does
  level3() {
    local status=0
    docker exec "$valkey_name" valkey-cli -a conformance-admin --no-auth-warning flushall >/dev/null
    NOTES_LEAK=$1 "${run_sample[@]}" uvicorn --app-dir e2e/fixtures conformance_jobs_app:app --port $((base + 8)) \
      --log-level warning &
    app_pid=$!
    NOTES_LEAK=$1 PYTHONPATH=$root/e2e/fixtures "${run_sample[@]}" celery -A conformance_jobs_app:jobs worker \
      -c 2 -l warning --without-gossip --without-mingle &
    worker_pid=$!
    e2e/.cache/matura-conformance --app "http://127.0.0.1:$((base + 8))" --manifest e2e/fixtures/linked-manifest.json \
      --issuer-addr "127.0.0.1:$((base + 9))" --wait 60s --valkey-listen "127.0.0.1:$((base + 12))" \
      --valkey "redis://default:conformance-admin@127.0.0.1:$((base + 11))" --json >"$2" || status=$?
    kill "$app_pid" "$worker_pid" 2>/dev/null || true
    wait "$app_pid" "$worker_pid" 2>/dev/null || true
    app_pid= worker_pid=
    return $status
  }
  level3 "" e2e/.cache/level3.json || { cat e2e/.cache/level3.json; exit 1; }
  uv run --no-project python -I scripts/e2e_level3.py e2e/.cache/level3.json
  if level3 cache,tasks e2e/.cache/level3-leaky.json; then
    echo "the leaky sample passed" >&2
    exit 1
  fi
  uv run --no-project python -I scripts/e2e_level3.py e2e/.cache/level3-leaky.json cache/keys-a cache/keys-b \
    cache/read-other-a tasks/keys-a tasks/keys-b tasks/result-other-a tasks/result-other-b
fi

step "end to end: passed"
