#!/usr/bin/env bash
# Checks the deployment files: the Helm chart, the realm and the Compose file.
#   deploy/test.sh          static checks (needs helm, docker compose and python3)
#   deploy/test.sh --live   also builds the Keycloak image and imports the realm into a throwaway container
set -uo pipefail
cd "$(dirname "$0")/.."
chart=deploy/helm/matura
base=(-f "$chart/ci/values.yaml")
failed=0
pass() { echo "ok    $1"; }
fail() { echo "FAIL  $1"; failed=1; }
check() { local what=$1; shift; if "$@" >/dev/null 2>&1; then pass "$what"; else fail "$what"; fi; }
render() { helm template matura "$chart" "${base[@]}" "$@" 2>&1; }
# refuses <what> <expected message> <helm args…>: rendering must fail and say why
refuses() {
  local what=$1 want=$2 out; shift 2
  if out=$(render "$@"); then fail "$what: rendered"; elif grep -qF -- "$want" <<<"$out"; then pass "$what"
  else fail "$what: wrong message: $(tail -n1 <<<"$out")"; fi
}
has() { local what=$1 pattern=$2; shift 2; if render "$@" | grep -qE -- "$pattern"; then pass "$what"; else fail "$what"; fi; }
lacks() {
  local what=$1 pattern=$2 out; shift 2
  if ! out=$(render "$@"); then fail "$what: does not render: $(tail -n1 <<<"$out")"
  elif grep -qE -- "$pattern" <<<"$out"; then fail "$what"; else pass "$what"; fi
}
long=0123456789abcdef0123456789abcdef

echo "# chart"
check "helm lint" helm lint "$chart" "${base[@]}"
check "helm template" helm template matura "$chart" "${base[@]}"

# S11: no known Keycloak admin secret
refuses "S11 chart-made secrets need keycloakClientSecret" "secrets.keycloakClientSecret" \
  --set secrets.existingSecret= --set secrets.kek=a2Vr --set secrets.internalToken=$long
refuses "S11 a short keycloakClientSecret is refused" "at least 32 characters" \
  --set secrets.existingSecret= --set secrets.kek=a2Vr --set secrets.internalToken=$long --set secrets.keycloakClientSecret=short
lacks "S11 the client secret is not an optional key" 'key: keycloakClientSecret, optional: true'

# S12: nothing in the chart changes between two renders; secrets come from values or the installed release
own=(--set secrets.existingSecret= --set secrets.kek=a2Vr --set secrets.internalToken=$long --set secrets.keycloakClientSecret=$long)
check "S12 two renders are identical" bash -c "diff <(helm template matura $chart ${base[*]} ${own[*]}) <(helm template matura $chart ${base[*]} ${own[*]})"
check "S12 no template generates random values" bash -c "! grep -rnE 'rand(AlphaNum|Alpha|Numeric|Ascii|Bytes)|uuidv4' $chart/templates"
refuses "S12 chart-made secrets need internalToken" "secrets.internalToken" \
  --set secrets.existingSecret= --set secrets.kek=a2Vr --set secrets.keycloakClientSecret=$long
refuses "S12 a short internalToken is refused" "at least 32 characters" "${own[@]}" --set secrets.internalToken=short
has "S12 pods restart when the secrets change" 'checksum/secrets: [0-9a-f]{16}' "${own[@]}"
check "S12 the checksum follows the secrets" bash -c "! diff <(helm template matura $chart ${base[*]} ${own[*]} | grep checksum/secrets) <(helm template matura $chart ${base[*]} ${own[*]} --set secrets.internalToken=${long}x | grep checksum/secrets)"

echo "# realm"
realm=keycloak/realm/matura-realm.json
check "S11 the realm holds no default secret" bash -c "! grep -E '\"secret\"[^,]*:[^\"]*\"[^\"]*:' $realm && ! grep -q development-secret $realm"
check "S11 placeholders use the form Keycloak resolves (\${VAR}, not \${env.VAR})" bash -c "! grep -qF '\${env.' $realm"

if [ "${1:-}" = --live ]; then
  echo "# keycloak image (live)"
  img=matura-deploytest-keycloak:check name=matura-deploytest-realm
  check "image builds" docker build -q -f keycloak/Dockerfile -t $img .
  env=(-e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin -e MATURA_INTERNAL_TOKEN=$long)
  # refused <what> <message> <docker args…>: the container must stop before importing anything
  refused() {
    local what=$1 want=$2 out; shift 2
    docker rm -f $name >/dev/null 2>&1
    if out=$(timeout 60 docker run --rm --name $name "${env[@]}" "$@" 2>&1); then fail "$what: started"
    elif grep -qF -- "$want" <<<"$out"; then pass "$what"; else fail "$what: $(tail -n1 <<<"$out")"; fi
    docker rm -f $name >/dev/null 2>&1
  }
  refused "S11 import without the secret is refused" MATURA_KEYCLOAK_CLIENT_SECRET $img start-dev --import-realm
  refused "S11 import with an empty secret is refused" MATURA_KEYCLOAK_CLIENT_SECRET \
    -e MATURA_KEYCLOAK_CLIENT_SECRET= $img start-dev --import-realm
  refused "S11 production refuses the published development secret" "development secret" \
    -e MATURA_KEYCLOAK_CLIENT_SECRET=matura-admin-development-secret-0001 $img start --import-realm

  docker rm -f $name >/dev/null 2>&1
  docker create --name $name "${env[@]}" -e MATURA_KEYCLOAK_CLIENT_SECRET=$long \
    -e MATURA_PUBLIC_URL=https://id.example.com -e MATURA_KEYCLOAK_SMTP_HOST=smtp.example.com \
    $img start-dev --import-realm --http-host=0.0.0.0 >/dev/null
  docker cp keycloak/realm/. $name:/opt/keycloak/data/import
  docker start $name >/dev/null
  kcadm() { docker exec $name /opt/keycloak/bin/kcadm.sh "$@" --config /tmp/kcadm.config; }
  for _ in $(seq 90); do
    kcadm config credentials --server http://localhost:8080 --realm master --user admin --password admin >/dev/null 2>&1 && break
    docker inspect -f '{{.State.Running}}' $name | grep -q true || break
    read -t 2 <> <(:)
  done
  clients=$(kcadm get clients -r matura 2>/dev/null)
  smtp=$(kcadm get realms/matura 2>/dev/null)
  live() { local what=$1; shift; if python3 -I -c "$1" "$clients" "$smtp" >/dev/null 2>&1; then pass "$what"; else fail "$what"; fi; }
  live "S11 matura-admin has the secret from the environment" "
import json,sys; c={x['clientId']:x for x in json.loads(sys.argv[1])}; assert c['matura-admin']['secret']=='$long'"
  live "S11 SMTP settings come from the environment" "
import json,sys; assert json.loads(sys.argv[2])['smtpServer']['host']=='smtp.example.com'"
  check "the token mapper is loaded" bash -c "docker logs $name 2>&1 | grep -q 'matura-token-mapper'"
  [ $failed -eq 0 ] || docker logs $name 2>&1 | grep -E 'ERROR' | head
  docker rm -f $name >/dev/null
fi

[ $failed -eq 0 ] && echo "all checks passed" || echo "some checks failed"
exit $failed
