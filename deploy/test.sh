#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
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

# the "Minimal install" example at the top of values.yaml, rendered exactly as written, with no other values
example=$(sed -n '/^# Matura on Kubernetes. Minimal install:/,/^# See /{//!s/^#//p}' $chart/values.yaml)
if grep -qE '^ +helm install matura deploy/helm/matura \\$' <<<"$example" &&
  out=$(bash -c "${example/helm install/helm template}" 2>&1); then pass "the minimal install example renders as written"
else fail "the minimal install example renders as written: $(grep -m1 '^Error' <<<"${out:-Error: no example found}")"; fi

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

# S14: outside development the public URL and the issuer are https and not this machine
refuses "S14 publicURL is required" "set publicURL" --set publicURL=
refuses "S14 keycloak.hostname is required" "set keycloak.hostname" --set keycloak.hostname=
for url in http://id.example.com https://localhost https://localhost:6001 https://127.0.0.1 'https://[::1]:6001' \
  https://app.localhost https://0.0.0.0 id.example.com; do
  refuses "S14 publicURL $url is refused in production" "publicURL must be an https URL" --set-string "publicURL=$url"
done
refuses "S14 publicURL is checked in staging too" "publicURL must be an https URL" --set env=staging --set publicURL=http://x.test
refuses "S14 a localhost Keycloak hostname is refused" "must be an https URL" --set keycloak.hostname=http://localhost:6002
refuses "S14 a localhost issuer is refused" "issuer must be an https URL" --set keycloak.issuer=https://127.0.0.1/realms/matura
refuses "S14 drop-in mode needs an issuer" "set keycloak.issuer" --set keycloak.enabled=false --set keycloak.hostname=
has "S14 drop-in mode renders with an issuer" 'MATURA_ISSUER, value: "https://kc.example.com/realms/x"' \
  --set keycloak.enabled=false --set keycloak.hostname= --set keycloak.issuer=https://kc.example.com/realms/x
has "S14 development may use localhost" 'MATURA_PUBLIC_URL, value: "http://localhost:6001"' \
  --set env=development --set publicURL=http://localhost:6001 --set keycloak.hostname=http://localhost:6002

# S15: only the migration job holds the database owner's credential
only() { local what=$1 file=$2 mode=$3 pattern=$4 out; shift 4
  if ! out=$(render "$@" --show-only "templates/$file"); then fail "$what: $(tail -n1 <<<"$out")"
  elif grep -qE -- "$pattern" <<<"$out"; then [ "$mode" = has ] && pass "$what" || fail "$what"
  else [ "$mode" = lacks ] && pass "$what" || fail "$what"; fi; }
db=(--set database.existingSecret= --set database.url=postgres://app@db/matura --set database.migrateUrl=postgres://owner@db/matura)
only "S15 the serving pods have no owner URL" maturad.yaml lacks 'MIGRATE_DATABASE_URL|key: migrateUrl'
only "S15 a job runs maturad migrate" migrate.yaml has 'args: \["migrate"\]'
only "S15 the job runs before install and upgrade" migrate.yaml has 'helm.sh/hook: pre-install,pre-upgrade'
only "S15 the job has the owner URL" migrate.yaml has 'MATURA_MIGRATE_DATABASE_URL'
only "S15 the job grants the runtime role" migrate.yaml has 'MATURA_RUNTIME_ROLE, value: "matura_app"'
only "S15 the job holds no other secret" migrate.yaml lacks 'MATURA_KEK|INTERNAL_TOKEN|key: url$'
only "S15 the job's pods are not behind maturad's service" migrate.yaml lacks 'component: maturad'
only "S15 the owner URL may have a Secret of its own" migrate.yaml has 'name: owner-db, key: migrateUrl' --set database.migrateSecret=owner-db
only "S15 a chart-made owner Secret exists before the job" migrate.yaml has 'helm.sh/hook-weight: "-5"' "${db[@]}"
only "S15 the runtime Secret holds no owner URL" secrets.yaml lacks 'postgres://owner@db' "${db[@]}" "${own[@]}"
only "S15 the workers' direct connection is offered" maturad.yaml has 'MATURA_WORKER_DATABASE_URL'
only "S15 a chart-made Secret carries the workers' URL" secrets.yaml has 'workerUrl: "postgres://app@direct/matura"' \
  "${db[@]}" "${own[@]}" --set database.workerUrl=postgres://app@direct/matura

# earlier key-service keys, for switching provider or key (technical specification §9.1)
old=(--set 'keys.previous[0].provider=azurekv' --set 'keys.previous[0].azure.keyUrl=https://v.vault.azure.net/keys/k/1'
  --set 'keys.previous[1].provider=transit' --set 'keys.previous[1].transit.addr=https://bao.example.com'
  --set 'keys.previous[1].transit.tokenSecret=old-bao')
only "an earlier Azure key version" maturad.yaml has 'MATURA_KEK_PREVIOUS_1_AZURE_KEY_URL, value: "https://v.vault.azure.net/keys/k/1"' "${old[@]}"
only "an earlier transit key's token comes from its Secret" maturad.yaml has 'name: old-bao, key: token' "${old[@]}"
only "earlier keys are numbered" maturad.yaml has 'MATURA_KEK_PREVIOUS_2_PROVIDER, value: "transit"' "${old[@]}"
only "no earlier key by default" maturad.yaml lacks 'MATURA_KEK_PREVIOUS'
refuses "an earlier key needs its settings" "keys.previous[0].aws is required" --set 'keys.previous[0].provider=awskms'
refuses "an earlier key's provider is checked" "keys.previous[0].provider must be" --set 'keys.previous[0].provider=local'

# R10: pods stop receiving requests before they stop serving them
only "R10 a preStop wait" maturad.yaml has 'sleep: \{ seconds: 5 \}'
only "R10 the shutdown delay is set" maturad.yaml has 'MATURA_SHUTDOWN_DELAY, value: "5s"'
only "R10 the grace period covers the wait, the delay and the 20 s drain" maturad.yaml has 'terminationGracePeriodSeconds: 45'
only "R10 the preStop wait can be turned off" maturad.yaml lacks 'preStop' --set maturad.preStopSeconds=0
refuses "R10 a grace period that is too short is refused" "terminationGracePeriodSeconds must be more than" \
  --set maturad.terminationGracePeriodSeconds=30
refuses "R10 the delay is in whole seconds" "whole seconds" --set maturad.shutdownDelay=1m
refuses "R10 a cluster without the sleep hook is told what to do" "maturad.preStopSeconds=0" --kube-version 1.29.0

# R14: behind an ingress, the proxies whose X-Forwarded-For is believed
tp=(--set 'trustedProxies={10.0.0.0/8,192.168.1.5}')
only "R14 maturad gets the trusted proxies" maturad.yaml has 'MATURA_TRUSTED_PROXIES, value: "10.0.0.0/8,192.168.1.5"' "${tp[@]}"
only "R14 so does Keycloak" keycloak.yaml has 'KC_PROXY_TRUSTED_ADDRESSES, value: "10.0.0.0/8,192.168.1.5"' "${tp[@]}"
lacks "R14 unset by default" 'TRUSTED_PROXIES|PROXY_TRUSTED'

# R15: Keycloak and OpenFGA are held to maturad's standard; metrics and plain HTTP are not open to all
fga=(--set openfga.enabled=true --set openfga.datastore.existingSecret=openfga-db --set openfga.presharedKeySecret=openfga-key)
only "R15 Keycloak has a read-only root filesystem" keycloak.yaml has 'readOnlyRootFilesystem: true'
only "R15 Keycloak has a liveness probe" keycloak.yaml has 'livenessProbe'
for t in keycloak openfga; do
  only "R15 $t has a disruption budget" $t.yaml has 'kind: PodDisruptionBudget' "${fga[@]}"
  only "R15 $t spreads across nodes" $t.yaml has 'topologySpreadConstraints' "${fga[@]}"
done
only "R15 metrics are open to the monitoring namespace only" networkpolicy.yaml has 'kubernetes.io/metadata.name: monitoring'
check "R15 port 6006 is not open to every namespace" bash -c "! helm template matura $chart ${base[*]} --show-only templates/networkpolicy.yaml | grep -qE 'ports: \[\{ port: 6001 \}, \{ port: 6006 \}\]'"
only "R15 the metrics namespace is configurable" networkpolicy.yaml has 'team: observability' \
  --set networkPolicy.metricsFrom[0].namespaceSelector.matchLabels.team=observability
only "R15 metrics can be closed" networkpolicy.yaml lacks '6006' --set networkPolicy.metricsFrom=null
ing=(--set ingress.enabled=true)
refuses "R15 an ingress without TLS is refused in production" "ingress.tls" "${ing[@]}"
refuses "R15 every ingress host needs TLS" "login.example.com" "${ing[@]}" --set 'ingress.tls[0].hosts={id.example.com}'
has "R15 TLS hosts satisfy it" 'secretName: tls' "${ing[@]}" --set 'ingress.tls[0].hosts={id.example.com,login.example.com}' --set 'ingress.tls[0].secretName=tls'
has "R15 a wildcard host satisfies it" 'secretName: tls' "${ing[@]}" --set 'ingress.tls[0].hosts={*.example.com}' --set 'ingress.tls[0].secretName=tls'
has "R15 development may skip TLS" 'kind: Ingress' "${ing[@]}" --set env=development
check "R15 the maturad image names its user by number (runAsNonRoot needs it)" grep -qE '^USER [0-9]+(:[0-9]+)?$' Dockerfile

# manifests against the API schemas, and kube-score
full=("${fga[@]}" "${ing[@]}" --set 'ingress.tls[0].hosts={id.example.com,login.example.com}' --set 'ingress.tls[0].secretName=tls'
  --set autoscaling.enabled=true --set metrics.serviceMonitor.enabled=false)
if command -v docker >/dev/null; then
  check "R15 kubeconform: manifests match the Kubernetes schemas" bash -c "set -o pipefail; helm template matura $chart $(printf '%q ' "${base[@]}" "${full[@]}") | docker run --rm -i ghcr.io/yannh/kubeconform:v0.7.0 -strict -summary -kubernetes-version 1.32.0"
  # ignored: a pull policy of Always, ephemeral-storage and CPU limits, UIDs above 10000 (the images set their own
  # non-root user), egress rules (databases, mail and identity providers are installation-specific), host anti-affinity
  # (topology spread is used) and the migration Job's TTL (Helm deletes it)
  score=(score --output-format ci --exit-one-on-warning
    --ignore-test container-image-pull-policy --ignore-test container-ephemeral-storage-request-and-limit
    --ignore-test container-resources --ignore-test container-security-context-user-group-id
    --ignore-test pod-networkpolicy --ignore-test deployment-has-host-podantiaffinity --ignore-test job-has-ttlsecondsafterfinished
    --kubernetes-version v1.32 -)
  check "R15 kube-score" bash -c "set -o pipefail; helm template matura $chart $(printf '%q ' "${base[@]}" "${full[@]}") | docker run --rm -i zegl/kube-score:v1.20.0 $(printf '%q ' "${score[@]}")"
fi

# review-operations-1: maturad calls Keycloak's admin API inside the cluster (the chart's ingress does not publish
# it); sign-in, the issuer and every link keep the public address
only "RO1 maturad calls the bundled Keycloak in the cluster" maturad.yaml has \
  '\{ name: MATURA_KEYCLOAK_URL, value: "http://matura-keycloak:6002" \}'
only "RO1 other extraEnv entries leave it" maturad.yaml has 'MATURA_KEYCLOAK_URL, value: "http://matura-keycloak:6002"' \
  --set 'maturad.extraEnv[0].name=X' --set 'maturad.extraEnv[0].value=y'
check "RO1 another release name" bash -c "set -o pipefail; helm template prod $chart ${base[*]} | grep -F 'MATURA_KEYCLOAK_URL, value: \"http://prod-matura-keycloak:6002\"'"
only "RO1 the issuer stays public" maturad.yaml has 'MATURA_ISSUER, value: "https://login.example.com/realms/matura"'
only "RO1 Keycloak's hostname stays public" keycloak.yaml has 'KC_HOSTNAME, value: "https://login.example.com"'
dropin=(--set keycloak.enabled=false --set keycloak.hostname= --set keycloak.issuer=https://kc.example.com/realms/x)
only "RO1 drop-in mode takes the address from the issuer" maturad.yaml lacks 'MATURA_KEYCLOAK_URL|MATURA_JWKS_URL' "${dropin[@]}"
only "RO1 drop-in mode may name another address" maturad.yaml has \
  'MATURA_KEYCLOAK_URL, value: "http://kc.identity.svc:8080"' "${dropin[@]}" --set keycloak.adminURL=http://kc.identity.svc:8080
only "RO1 the bundled address can be replaced" maturad.yaml has 'MATURA_KEYCLOAK_URL, value: "https://kc.internal"' \
  --set keycloak.adminURL=https://kc.internal
check "RO1 an address in extraEnv is the only one" bash -c "set -o pipefail; helm template matura $chart ${base[*]} --set 'maturad.extraEnv[0].name=MATURA_KEYCLOAK_URL' --set 'maturad.extraEnv[0].value=http://mine' --show-only templates/maturad.yaml | { [ \$(grep -c MATURA_KEYCLOAK_URL) = 1 ]; }"

# review-operations-1: every setting the Compose file gives a component the chart deploys, the chart gives it too.
# A new setting in Compose fails here until the chart has it, or it is listed below with the reason it does not.
if command -v docker >/dev/null; then
  everything=(--set openfga.enabled=true --set openfga.datastore.existingSecret=openfga-db
    --set openfga.presharedKeySecret=openfga-key --set smtp.addr=smtp.example.com:587)
  rendered=$(mktemp -d)
  for t in maturad migrate keycloak openfga; do
    render "${everything[@]}" --show-only "templates/$t.yaml" > "$rendered/$t"
  done
  if out=$(docker compose -f deploy/compose/compose.yaml config --format json | python3 -I -c '
import json, re, sys
# compose service: the chart templates that run it
runs = {"maturad": ["maturad", "migrate"], "keycloak": ["keycloak"], "openfga": ["openfga"],
        "openfga-migrate": ["openfga"]}
# services that only a development stack has: the chart ships neither a database, a mail server nor Valkey
development = {"postgres", "mailpit", "valkey", "keycloak-dev-setup", "sign-in-mode-check"}
exempt = {("keycloak", "KC_HTTP_HOST"): "only start-dev listens on localhost by default",
          ("keycloak", "KC_DB"): "fixed in the image (keycloak/Dockerfile)"}
services = json.load(sys.stdin)["services"]
bad = [f"compose service {n}: say which chart template runs it" for n in services if n not in runs and n not in development]
for name, templates in runs.items():
    text = "".join(open(f"{sys.argv[1]}/{t}").read() for t in templates)
    given = set(re.findall(r"\bname: ([A-Z][A-Z0-9_]+)\b", text))
    for key in services.get(name, {}).get("environment", {}):
        if key not in given and (name, key) not in exempt:
            bad.append(f"{name}: {key}")
sys.exit("\n".join(bad) if bad else 0)' "$rendered" 2>&1); then pass "RO1 the chart has every setting of the Compose file"
  else fail "RO1 the chart lacks settings of the Compose file: $(tr '\n' ' ' <<<"$out")"; fi
  rm -rf "$rendered"
fi

# review-operations-3: every pod that connects to a database is given the private authority's certificate
ca=(--set trustedCA.existingSecret=my-ca --set openfga.enabled=true --set openfga.datastore.existingSecret=openfga-db)
count() { local what=$1 file=$2 n=$3 pattern=$4 out got; shift 4
  if ! out=$(render "$@" --show-only "templates/$file"); then fail "$what: $(tail -n1 <<<"$out")"; return; fi
  got=$(grep -cE -- "$pattern" <<<"$out"); [ "$got" = "$n" ] && pass "$what" || fail "$what: $got, want $n"; }
for t in maturad:1 migrate:1 openfga:2; do          # openfga: the migrate init container and the server
  count "RO3 ${t%:*} reads the trusted CA" ${t%:*}.yaml ${t#*:} 'name: SSL_CERT_DIR, value: /etc/matura/ca' "${ca[@]}"
  count "RO3 ${t%:*} mounts it" ${t%:*}.yaml ${t#*:} 'mountPath: /etc/matura/ca, readOnly: true' "${ca[@]}"
  count "RO3 ${t%:*} has the volume" ${t%:*}.yaml 1 'secretName: "my-ca"' "${ca[@]}"
done
count "RO3 Keycloak has the file for its JDBC URL" keycloak.yaml 1 'mountPath: /etc/matura/ca, readOnly: true' "${ca[@]}"
count "RO3 Keycloak has the volume" keycloak.yaml 1 'secretName: "my-ca"' "${ca[@]}"
lacks "RO3 nothing without a trusted CA" 'SSL_CERT_DIR|trusted-ca' --set openfga.enabled=true \
  --set openfga.datastore.existingSecret=openfga-db

# review-operations-7: the internal API has a listener and a Service of its own, which no ingress reaches
only "RO7 maturad serves the internal API on its own listener" maturad.yaml has 'MATURA_INTERNAL_ADDR, value: ":6007"'
only "RO7 and not on the public one" maturad.yaml lacks 'MATURA_INTERNAL_ON_PUBLIC'
only "RO7 an upgrade may keep it there for a while" maturad.yaml has 'MATURA_INTERNAL_ON_PUBLIC, value: "on"' \
  --set internalAPI.onPublicPort=true
only "RO7 Keycloak calls the internal Service" keycloak.yaml has \
  '\{ name: MATURA_URL, value: "http://matura-internal:6007" \}'
only "RO7 a new Keycloak pod waits until a maturad serves it" keycloak.yaml has '/dev/tcp/matura-internal/6007'
everything=(--set openfga.enabled=true --set openfga.datastore.existingSecret=x --set ingress.enabled=true
  --set 'ingress.tls[0].hosts={id.example.com,login.example.com}' --set 'ingress.tls[0].secretName=tls')
# objects <what> <python expression over the rendered Services, Ingress and NetworkPolicy> <helm args…>: read as
# objects (kubectl-free: helm renders, the system's Python parses the parts it needs)
exposure() { local what=$1; shift
  if render "$@" | python3 -I -c '
import re, sys
docs = re.split(r"(?m)^---\s*$", sys.stdin.read())
kind = lambda d: (re.search(r"(?m)^kind: (\S+)", d) or [None, None])[1]
name = lambda d: re.search(r"(?m)^  name: (\S+)", d)[1]
services = {name(d): d.split("\nspec:", 1)[1] for d in docs if kind(d) == "Service"}
public, internal = services["matura"], services["matura-internal"]
assert "6007" not in public and "internal" not in public, "the public Service carries the internal port"
assert re.findall(r"port: (\d+)", internal) == ["6007"] and "targetPort: internal" in internal, internal
assert "type: ClusterIP" in internal, "the internal Service is not ClusterIP"
for d in docs:
    if kind(d) == "Ingress":
        assert "matura-internal" not in d and "6007" not in d and "name: internal" not in d, d
policy = [d for d in docs if kind(d) == "NetworkPolicy" and name(d) == "matura"][0]
rules = re.split(r"(?m)^    - ", policy.split("\n  ingress:\n", 1)[1])
for rule in rules:
    if "6007" in rule:
        assert rule.startswith("from:") and "component: keycloak" in rule, "6007 is open to others: " + rule
    elif rule.strip():
        assert "port:" in rule, "a rule without ports opens every port: " + rule
assert sum("6007" in r for r in rules) == 1
'; then pass "$what"; else fail "$what"; fi; }
exposure "RO7 only Keycloak's pods reach the internal API"
exposure "RO7 also with an ingress, a LoadBalancer Service and the upgrade setting" "${everything[@]}" \
  --set service.type=LoadBalancer --set internalAPI.onPublicPort=true
only "RO7 drop-in: closed until its callers are named" networkpolicy.yaml lacks '6007' "${dropin[@]}"
only "RO7 drop-in: the callers named may reach it" networkpolicy.yaml has 'cidr: 10.9.0.0/24' "${dropin[@]}" \
  --set 'internalAPI.allowFrom[0].ipBlock.cidr=10.9.0.0/24'
only "RO7 drop-in: and no others" networkpolicy.yaml has 'ports: \[\{ port: 6007 \}\]' "${dropin[@]}" \
  --set 'internalAPI.allowFrom[0].ipBlock.cidr=10.9.0.0/24'
only "RO7 drop-in: a private load balancer for a Keycloak outside" maturad.yaml has 'service.beta.kubernetes.io/internal: "true"' \
  --set internalAPI.service.type=LoadBalancer --set-string 'internalAPI.service.annotations.service\.beta\.kubernetes\.io/internal=true'

# the ingress publishes of Keycloak only what signing in needs
pub=(--set ingress.enabled=true --set 'ingress.tls[0].hosts={id.example.com,login.example.com}')
published() {     # published <what> <realm> <helm args…>
  local what=$1 realm=$2 out; shift 2
  if render "${pub[@]}" "$@" --show-only templates/ingress.yaml 2>/dev/null |
    python3 -I deploy/test_ingress.py /dev/stdin "$realm"; then pass "$what"; else fail "$what"; fi; }
published "KC1 sign-in paths are published, the master realm and /admin are not" matura
published "KC1 a realm of another name, from the issuer" acme --set keycloak.issuer=https://login.example.com/realms/acme
published "KC1 an issuer written with a trailing slash" acme --set keycloak.issuer=https://login.example.com/realms/acme/
only "KC1 maturad reads that realm's keys" maturad.yaml has 'keycloak:6002/realms/acme/protocol/openid-connect/certs' \
  --set keycloak.issuer=https://login.example.com/realms/acme
only "KC1 more is published only when asked" ingress.yaml has 'path: "/realms/other/"' "${pub[@]}" \
  --set 'ingress.keycloak.extraPaths={/realms/other/}'
count "KC1 three rules otherwise, besides maturad's" ingress.yaml 4 'pathType:' "${pub[@]}"
count "KC1 the rules carry no controller's annotation" ingress.yaml 0 'annotations:' "${pub[@]}"
refuses "KC1 the master realm is not a sign-in realm" "administrator realm" "${pub[@]}" \
  --set keycloak.issuer=https://login.example.com/realms/master
refuses "KC1 an issuer without a realm is refused" "must end in /realms/<name>" "${pub[@]}" \
  --set keycloak.issuer=https://login.example.com
refuses "KC1 an extra path is a path" "extraPaths" "${pub[@]}" --set 'ingress.keycloak.extraPaths={admin}'
has "KC1 drop-in mode publishes no Keycloak" 'host: "id.example.com"' "${pub[@]}" "${dropin[@]}"
only "KC1 drop-in mode: no Keycloak rule" ingress.yaml lacks '/realms|/resources' "${pub[@]}" "${dropin[@]}"

echo "# realm"
realm=keycloak/realm/matura-realm.json
check "S11 the realm holds no default secret" bash -c "! grep -E '\"secret\"[^,]*:[^\"]*\"[^\"]*:' $realm && ! grep -q development-secret $realm"
check "S11 placeholders use the form Keycloak resolves (\${VAR}, not \${env.VAR})" bash -c "! grep -qF '\${env.' $realm"

check "S13 no localhost in the production realm" bash -c "! grep -qE 'localhost|127\.0\.0\.1' $realm"
check "S13 no demo client and no unconfigured provider" bash -c "! grep -qE 'agentcanvas|set-me' $realm"
check "S13 the portal's redirect URIs come from the public URL" grep -qF '"${MATURA_PUBLIC_URL}/portal/*"' $realm
has "S13 the chart gives Keycloak the public URL" 'MATURA_PUBLIC_URL, value: "https://id.example.com"' --set publicURL=https://id.example.com/
lacks "S13 no social provider unless configured" 'identityProviders'
has "D4 operators need a second factor under the configured role" '"second_factor_role": "platform-ops"' --set maturad.operatorRole=platform-ops
lacks "D4 a renamed operator role leaves no step naming the default" '"second_factor_role": "matura-operator"' --set maturad.operatorRole=platform-ops
# outgoing email: none unless configured, the login from an existing Secret only, TLS as asked
mail=(--set smtp.addr=smtp.example.com:587 --set smtp.existingSecret=mail-login)
lacks "SMTP no mail server unless configured, never a test one" 'MATURA_(KEYCLOAK_)?SMTP|smtpServer|mailpit'
only "SMTP Keycloak gets the server and port" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_PORT, value: "587"' "${mail[@]}"
only "SMTP STARTTLS by default" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_STARTTLS, value: "true"' "${mail[@]}"
only "SMTP TLS on request" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_SSL, value: "true"' "${mail[@]}" \
  --set smtp.security=tls --set smtp.maturadAddr=smtp.example.com:587
only "SMTP maturad uses its STARTTLS address then" maturad.yaml has 'MATURA_SMTP_ADDR, value: "smtp.example.com:587"' \
  --set smtp.addr=smtp.example.com:465 --set smtp.security=tls --set smtp.maturadAddr=smtp.example.com:587
only "SMTP a login turns authentication on" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_AUTH, value: "true"' "${mail[@]}"
only "SMTP no login, no authentication" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_AUTH, value: "false"' --set smtp.addr=relay:25
for key in user password; do
  VAR=$([ $key = user ] && echo USER || echo PASSWORD)
  count "SMTP Keycloak's $key comes from the Secret" keycloak.yaml 1 "name: mail-login, key: $key \}" "${mail[@]}"
  has "SMTP the realm holds a placeholder for the $key" "\"$key\": \"\\\$\{MATURA_KEYCLOAK_SMTP_$VAR:\}\"" "${mail[@]}"
done
has "SMTP values kept from an earlier chart still render" 'MATURA_KEYCLOAK_SMTP_STARTTLS, value: "true"' \
  "${mail[@]}" --set smtp.security=null
refuses "SMTP an address without a port is refused" "smtp.addr must be host:port" --set smtp.addr=smtp.example.com
refuses "SMTP an unknown security is refused" "starttls, tls or none" --set smtp.security=ssl
refuses "SMTP tls needs maturad's STARTTLS address" "smtp.maturadAddr" "${mail[@]}" --set smtp.security=tls
refuses "SMTP no password in the clear outside development" "unencrypted" "${mail[@]}" --set smtp.security=none
refuses "SMTP a login without a server is refused" "smtp.addr is not" --set smtp.existingSecret=mail-login
only "SMTP development may log in without TLS" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_STARTTLS, value: "false"' \
  "${mail[@]}" --set smtp.security=none --set env=development
only "SMTP Keycloak trusts the private authority" keycloak.yaml has 'KC_TRUSTSTORE_PATHS, value: /etc/matura/ca' \
  --set trustedCA.existingSecret=my-ca

has "S13 a configured provider is added to the realm" '"alias": "google"' --set keycloak.socialProviders.google.existingSecret=g
has "S13 its credentials come from the secret" 'name: MATURA_GOOGLE_CLIENT_SECRET' --set keycloak.socialProviders.google.existingSecret=g

echo "# compose"
compose=deploy/compose/compose.yaml
check "compose file is valid" docker compose -f $compose config -q
check "S16 every published port is bound to 127.0.0.1" bash -c "docker compose -f $compose config --format json | python3 -I -c '
import json,sys
ports=[(n,p) for n,s in json.load(sys.stdin)[\"services\"].items() for p in s.get(\"ports\",[])]
assert ports and all(p.get(\"host_ip\")==\"127.0.0.1\" for _,p in ports), ports'"

# the sign-in mode is kept: only an explicit choice turns real sign-in into development mode
mode=$(mktemp -d)
signin() { CHOSEN=$1 STATE=$mode sh deploy/compose/sign-in-mode.sh 2>&1; }
starts() { local out; if out=$(signin "$2") && grep -qF "sign-in mode: $3" <<<"$out"; then pass "$1"; else fail "$1"; fi; }
stops() { local out; if out=$(signin "$2"); then fail "$1: started"; elif grep -qF -- "$3" <<<"$out"; then pass "$1"; else fail "$1"; fi; }
starts "CM1 a first start needs no choice" "" dev
starts "CM1 development mode stays without a choice" "" dev
starts "CM1 real sign-in on request" oidc oidc
stops "CM1 real sign-in is not dropped for lack of the choice" "" "NOT STARTING maturad"
stops "CM1 nor on the next try" "" "echo MATURA_COMPOSE_AUTH=oidc > deploy/compose/.env"
starts "CM1 real sign-in again" oidc oidc
starts "CM1 development mode when asked for" dev dev
starts "CM1 and then it is the remembered mode" "" dev
stops "CM1 a mistyped mode is refused" OIDC "must be oidc"
rm -f "$mode/mode"; rmdir "$mode"
check "CM1 maturad waits for the check" bash -c "docker compose -f $compose config --format json | python3 -I -c '
import json,sys; s=json.load(sys.stdin)[\"services\"]
assert s[\"maturad\"][\"depends_on\"][\"sign-in-mode-check\"][\"condition\"]==\"service_completed_successfully\"'"
check "CM1 scripts/e2e.sh keeps its mode for later commands" grep -qE '^  export MATURA_COMPOSE_AUTH=\$1$' scripts/e2e.sh

echo "# images"
check "C5 every base and third-party image is pinned by digest" bash -c "! {
  grep -hE '^FROM ' Dockerfile keycloak/Dockerfile; grep -hE '^ +image: ' $compose;
  helm template matura $chart ${base[*]} --set openfga.enabled=true --set openfga.datastore.existingSecret=x |
    grep -E 'image: .*openfga'; } | grep -vE '@sha256:[0-9a-f]{64}'"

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
  refused "SMTP a password the import cannot take is refused" MATURA_KEYCLOAK_SMTP_PASSWORD \
    -e MATURA_KEYCLOAK_CLIENT_SECRET=$long -e MATURA_PUBLIC_URL=https://id.example.com \
    -e 'MATURA_KEYCLOAK_SMTP_PASSWORD=with"quote' $img start-dev --import-realm

  docker rm -f $name >/dev/null 2>&1
  docker create --name $name "${env[@]}" -e MATURA_KEYCLOAK_CLIENT_SECRET=$long \
    -e MATURA_PUBLIC_URL=https://id.example.com \
    -e MATURA_GOOGLE_CLIENT_ID=google-id -e MATURA_GOOGLE_CLIENT_SECRET=google-secret \
    -p 127.0.0.1::8080 $img start-dev --import-realm --http-host=0.0.0.0 >/dev/null
  # the realm exactly as the chart renders it with Google configured
  tmp=$(mktemp -d "$PWD/deploy/.realm.XXXXXX"); trap 'rm -rf "$tmp"' EXIT
  helm template matura $chart "${base[@]}" --set keycloak.socialProviders.google.existingSecret=g \
    --show-only templates/keycloak.yaml | python3 -I -c '
import sys, textwrap
doc = sys.stdin.read().split("matura-realm.json: |-\n", 1)[1].split("\n---", 1)[0]
sys.stdout.write(textwrap.dedent(doc))' > "$tmp/matura-realm.json"
  # and, as someone with a Keycloak of their own would, the repository's file itself, with no mail settings given
  sed '0,/"realm": "matura"/s//"realm": "dropin"/' keycloak/realm/matura-realm.json > "$tmp/dropin-realm.json"
  chmod 755 "$tmp"; chmod 644 "$tmp"/*-realm.json
  docker cp "$tmp/." $name:/opt/keycloak/data/import
  docker start $name >/dev/null
  kcadm() { docker exec $name /opt/keycloak/bin/kcadm.sh "$@" --config /tmp/kcadm.config; }
  for _ in $(seq 90); do
    kcadm config credentials --server http://localhost:8080 --realm master --user admin --password admin >/dev/null 2>&1 && break
    docker inspect -f '{{.State.Running}}' $name | grep -q true || break
    read -t 2 <> <(:)
  done
  clients=$(kcadm get clients -r matura 2>/dev/null)
  realmjson=$(kcadm get realms/matura 2>/dev/null)
  idps=$(kcadm get identity-provider/instances -r matura 2>/dev/null)
  live() { local what=$1; shift; if python3 -I -c "$1" "$clients" "$realmjson" "$idps" >/dev/null 2>&1; then pass "$what"; else fail "$what"; fi; }
  live "S11 matura-admin has the secret from the environment" "
import json,sys; c={x['clientId']:x for x in json.loads(sys.argv[1])}; assert c['matura-admin']['secret']=='$long'"
  check "SMTP the shipped realm file without mail settings has no mail server" bash -c "set -o pipefail
    docker exec $name /opt/keycloak/bin/kcadm.sh get realms/dropin --config /tmp/kcadm.config | python3 -I -c '
import json,sys; s=json.load(sys.stdin)[\"smtpServer\"]; assert s[\"host\"]==\"\" and s[\"user\"]==\"\", s'"
  live "SMTP without a mail server the chart's realm has none" "
import json,sys; assert not json.loads(sys.argv[2]).get('smtpServer')"
  live "S13 the portal's redirect URIs follow the public URL" "
import json,sys; c={x['clientId']:x for x in json.loads(sys.argv[1])}
assert sorted(c['matura-console']['redirectUris'])==['https://id.example.com/invitations/accept','https://id.example.com/portal/*']
assert c['matura-console']['attributes']['post.logout.redirect.uris']=='https://id.example.com/portal/*'
assert 'agentcanvas' not in c"
  check "S13 a portal sign-in request on the public URL is accepted" bash -c "docker exec $name bash -c 'exec 3<>/dev/tcp/127.0.0.1/8080; printf \"GET /realms/matura/protocol/openid-connect/auth?client_id=matura-console&response_type=code&scope=openid&code_challenge_method=S256&code_challenge=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU&redirect_uri=https%%3A%%2F%%2Fid.example.com%%2Fportal%%2Fcallback HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n\" >&3; head -n1 <&3' | grep -q ' 200 '"
  live "S13 the configured social provider imports with its credentials" "
import json,sys; p={x['alias']:x for x in json.loads(sys.argv[3])}
assert list(p)==['google'] and p['google']['config']['clientId']=='google-id'"
  check "the token mapper is loaded" bash -c "docker logs $name 2>&1 | grep -q 'matura-token-mapper'"
  port=$(docker port $name 8080/tcp | sed -n 's/.*://p' | head -n1)
  render "${pub[@]}" --show-only templates/ingress.yaml > "$tmp/ingress.yaml" 2>/dev/null
  if python3 -I deploy/test_ingress.py "$tmp/ingress.yaml" matura "http://127.0.0.1:$port"; then
    pass "KC1 sign-in works through the published paths, and disguised paths do not reach the master realm"
  else fail "KC1 the published paths against Keycloak"; fi
  [ $failed -eq 0 ] || docker logs $name 2>&1 | grep -E 'ERROR' | head
  docker rm -f $name >/dev/null

  . deploy/test-mail.sh
fi

[ $failed -eq 0 ] && echo "all checks passed" || echo "some checks failed"
exit $failed
