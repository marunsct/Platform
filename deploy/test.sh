#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Checks the deployment files: the Helm chart, the realm and the Compose files, and scripts/matura-compose.
#   deploy/test.sh          static checks (needs helm, docker compose and python3)
#   deploy/test.sh --live   also builds the Keycloak image and imports the realm into a throwaway container, and
#                           updates the previous release's realm (deploy/testdata/realm-1.0.json) with
#                           keycloak/update_realm.py. DEPLOYTEST_SUFFIX is added to its image, container and network
#                           names; DEPLOYTEST_SKIP_MAIL=1 leaves out the mail checks (deploy/test-mail.sh).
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
has() { # not through a pipe: grep -q leaves at the first match, and helm would fail on writing the rest
  local what=$1 pattern=$2 out; shift 2
  if out=$(render "$@") && grep -qE -- "$pattern" <<<"$out"; then pass "$what"; else fail "$what"; fi
}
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

# the install commands of the README and the Kubernetes guide, rendered as written
written() { local what=$1 file=$2 block out
  block=$(sed -n '/^helm install matura deploy\/helm\/matura \\$/,/^```$/{/^```$/d;p}' "$file")
  if [ -n "$block" ] && out=$(REGISTRY=registry.example.com TAG=dev bash -euc "${block/helm install/helm template}" 2>&1)
  then pass "$what"; else fail "$what: $(grep -m1 '^Error' <<<"${out:-Error: no install command found}")"; fi; }
written "S25 the README's install command renders as written" README.md
written "S25 so does the Kubernetes guide's" docs/guide/kubernetes.md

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
only "E6 maturad gets the region" maturad.yaml has 'MATURA_REGION, value: "Tokyo \(ap-northeast-1\)"' --set 'maturad.region=Tokyo (ap-northeast-1)'
lacks "E6 no region unless one is given" 'MATURA_REGION'
only "E10 maturad gets the languages" maturad.yaml has 'MATURA_LANGUAGES, value: "en,ja"' --set 'maturad.languages={en,ja}'
only "E10 so does the realm update" realm-update.yaml has '"--languages=en,ja"' --set 'maturad.languages={en,ja}'
lacks "E10 English only unless asked for" 'MATURA_LANGUAGES, value|"--languages='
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
ing=(--set ingress.enabled=true --set 'trustedProxies={10.0.0.0/8}')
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
  # and with what the ServiceAccount, Transit Kubernetes auth, private registries and limited traffic add
  more=("${full[@]}" --set keys.provider=transit --set keys.transit.addr=https://bao.example.com
    --set keys.transit.kubernetes.role=matura --set keys.transit.kubernetes.audience=vault
    --set 'imagePullSecrets[0].name=regcred' --set priorityClassName=critical --set maturad.podLabels.a=b
    --set serviceAccount.annotations.a=b --set trustedCA.existingSecret=ca --set networkPolicy.egress.enabled=true
    --set 'networkPolicy.ingressFrom[0].namespaceSelector.matchLabels.team=edge'
    --set 'networkPolicy.egress.maturadTo[0].ipBlock.cidr=10.20.0.0/24'
    --set 'networkPolicy.egress.keycloakTo[0].ipBlock.cidr=10.30.0.0/24')
  check "E1 E9 kubeconform: the optional manifests too" bash -c "set -o pipefail; helm template matura $chart $(printf '%q ' "${base[@]}" "${more[@]}") | docker run --rm -i ghcr.io/yannh/kubeconform:v0.7.0 -strict -summary -kubernetes-version 1.32.0"
  check "RU kubeconform: a realm the chart does not make" bash -c "set -o pipefail; helm template matura $chart $(printf '%q ' "${base[@]}") --is-upgrade --set keycloak.importRealm=false | docker run --rm -i ghcr.io/yannh/kubeconform:v0.7.0 -strict -summary -kubernetes-version 1.32.0"
  check "S27 kubeconform: after a restore" bash -c "set -o pipefail; helm template matura $chart $(printf '%q ' "${base[@]}" "${more[@]}" --set restore.reconcile.enabled=true) | docker run --rm -i ghcr.io/yannh/kubeconform:v0.7.0 -strict -summary -kubernetes-version 1.32.0"
  check "E1 E9 kube-score: the optional manifests too" bash -c "set -o pipefail; helm template matura $chart $(printf '%q ' "${base[@]}" "${more[@]}") | docker run --rm -i zegl/kube-score:v1.20.0 $(printf '%q ' "${score[@]}")"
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
    --set openfga.presharedKeySecret=openfga-key --set smtp.addr=smtp.example.com:587
    --set smtp.existingSecret=mail-login --set maturad.operatorSecondFactor=off
    --set keycloak.socialProviders.google.existingSecret=g --set keycloak.socialProviders.github.existingSecret=gh
    --set 'maturad.mcpClientHosts={claude.ai}' --set 'maturad.languages={en,ja}' --set assistant.enabled=false)
  rendered=$(mktemp -d)
  for t in maturad migrate keycloak openfga realm-update; do
    render "${everything[@]}" --show-only "templates/$t.yaml" > "$rendered/$t"
  done
  if out=$(docker compose --env-file /dev/null -f deploy/compose/compose.yaml config --format json | python3 -I -c '
import json, re, sys
# compose service: the chart templates that run it
runs = {"maturad": ["maturad", "migrate"], "keycloak": ["keycloak"], "openfga": ["openfga"],
        "openfga-migrate": ["openfga"], "keycloak-realm-update": ["realm-update"]}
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
ca=(--set trustedCA.existingSecret=my-ca --set openfga.enabled=true --set openfga.datastore.existingSecret=openfga-db --set openfga.presharedKeySecret=openfga-key)
count() { local what=$1 file=$2 n=$3 pattern=$4 out got; shift 4
  if ! out=$(render "$@" --show-only "templates/$file"); then fail "$what: $(tail -n1 <<<"$out")"; return; fi
  got=$(grep -cE -- "$pattern" <<<"$out"); [ "$got" = "$n" ] && pass "$what" || fail "$what: $got, want $n"; }
for t in maturad:1 migrate:2 openfga:2; do          # migrate: its check too; openfga: the migrate init container too
  count "RO3 ${t%:*} reads the trusted CA" ${t%:*}.yaml ${t#*:} 'name: SSL_CERT_DIR, value: /etc/matura/ca' "${ca[@]}"
  count "RO3 ${t%:*} mounts it" ${t%:*}.yaml ${t#*:} 'mountPath: /etc/matura/ca, readOnly: true' "${ca[@]}"
  count "RO3 ${t%:*} has the volume" ${t%:*}.yaml 1 'secretName: "my-ca"' "${ca[@]}"
done
count "RO3 Keycloak has the file for its JDBC URL" keycloak.yaml 1 'mountPath: /etc/matura/ca, readOnly: true' "${ca[@]}"
count "RO3 Keycloak has the volume" keycloak.yaml 1 'secretName: "my-ca"' "${ca[@]}"
lacks "RO3 nothing without a trusted CA" 'SSL_CERT_DIR|trusted-ca' --set openfga.enabled=true \
  --set openfga.datastore.existingSecret=openfga-db --set openfga.presharedKeySecret=openfga-key

# review-operations-7: the internal API has a listener and a Service of its own, which no ingress reaches
only "RO7 maturad serves the internal API on its own listener" maturad.yaml has 'MATURA_INTERNAL_ADDR, value: ":6007"'
only "RO7 and not on the public one" maturad.yaml lacks 'MATURA_INTERNAL_ON_PUBLIC'
only "RO7 an upgrade may keep it there for a while" maturad.yaml has 'MATURA_INTERNAL_ON_PUBLIC, value: "on"' \
  --set internalAPI.onPublicPort=true
only "RO7 Keycloak calls the internal Service" keycloak.yaml has \
  '\{ name: MATURA_URL, value: "http://matura-internal:6007" \}'
only "RO7 a new Keycloak pod waits until a maturad serves it" keycloak.yaml has '/dev/tcp/matura-internal/6007'
everything=(--set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=openfga-key "${ing[@]}"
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
pub=("${ing[@]}" --set 'ingress.tls[0].hosts={id.example.com,login.example.com}')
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

# E1: maturad has a ServiceAccount of its own, which a cloud identity or OpenBao's Kubernetes auth binds a role to
only "E1 a ServiceAccount for maturad" serviceaccount.yaml has '^  name: matura$'
only "E1 maturad's pods name it" maturad.yaml has '^      serviceAccountName: "matura"$'
only "E1 and mount no API token" maturad.yaml has 'automountServiceAccountToken: false'
only "E1 which can be asked for" maturad.yaml has 'automountServiceAccountToken: true' --set serviceAccount.automount=true
for t in migrate keycloak openfga; do
  only "E1 $t does not use it" $t.yaml lacks 'serviceAccountName|automountServiceAccountToken: true' \
    --set serviceAccount.automount=true --set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=openfga-key
done
irsa=(--set-string 'serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::123:role/matura')
only "E1 its annotations bind a cloud role" serviceaccount.yaml has 'eks.amazonaws.com/role-arn: arn:aws:iam::123:role/matura' "${irsa[@]}"
check "E1 a changed ServiceAccount restarts the pods" bash -c "! diff <(helm template matura $chart ${base[*]} | grep checksum/serviceaccount) <(helm template matura $chart ${base[*]} $(printf '%q ' "${irsa[@]}") | grep checksum/serviceaccount)"
only "E1 one of your own may be used" maturad.yaml has 'serviceAccountName: "mine"' \
  --set serviceAccount.create=false --set serviceAccount.name=mine
lacks "E1 none is made then" '^kind: ServiceAccount' --set serviceAccount.create=false --set serviceAccount.name=mine
only "E1 or the namespace's default" maturad.yaml lacks 'serviceAccountName' --set serviceAccount.create=false
lacks "E1 values kept from an earlier chart still render, without one" 'serviceAccountName|^kind: ServiceAccount' \
  --set serviceAccount=null
wi=(--set-string 'maturad.podLabels.azure\.workload\.identity/use=true' --set maturad.podAnnotations.team=id)
only "E1 pod labels for Azure Workload Identity" maturad.yaml has '^        azure.workload.identity/use: "true"$' "${wi[@]}"
only "E1 pod annotations" maturad.yaml has '^        team: id$' "${wi[@]}"
for t in migrate keycloak; do only "E1 $t does not get maturad's" $t.yaml lacks 'workload.identity|team: id' "${wi[@]}"; done
only "E1 extra labels cannot replace the selector's" maturad.yaml lacks 'component: other' \
  --set-string 'maturad.podLabels.app\.kubernetes\.io/component=other'
bao=(--set keys.provider=transit --set keys.transit.addr=https://bao.example.com)
k8s=("${bao[@]}" --set keys.transit.kubernetes.role=matura)
only "E1 Transit Kubernetes auth: the role" maturad.yaml has 'MATURA_TRANSIT_K8S_ROLE, value: "matura"' "${k8s[@]}"
only "E1 its mount" maturad.yaml has 'MATURA_TRANSIT_K8S_MOUNT, value: "kubernetes"' "${k8s[@]}"
only "E1 another mount" maturad.yaml has 'MATURA_TRANSIT_K8S_MOUNT, value: "k8s-eu"' "${k8s[@]}" --set keys.transit.kubernetes.mount=k8s-eu
only "E1 the token file maturad reads" maturad.yaml has \
  'MATURA_TRANSIT_K8S_TOKEN_FILE, value: "/var/run/secrets/matura/transit/token"' "${k8s[@]}"
only "E1 is a projected service account token" maturad.yaml has 'serviceAccountToken:' "${k8s[@]}"
only "E1 mounted there" maturad.yaml has 'name: transit-token, mountPath: /var/run/secrets/matura/transit, readOnly: true' "${k8s[@]}"
only "E1 with no stored token" maturad.yaml lacks 'MATURA_TRANSIT_TOKEN|audience:' "${k8s[@]}"
only "E1 an audience on request" maturad.yaml has 'audience: "vault"' "${k8s[@]}" --set keys.transit.kubernetes.audience=vault
only "E1 beside a private authority's certificate" maturad.yaml has 'name: trusted-ca, mountPath' "${k8s[@]}" \
  --set trustedCA.existingSecret=my-ca
only "E1 no token volume otherwise" maturad.yaml lacks 'transit-token|TRANSIT_K8S' "${bao[@]}" --set keys.transit.tokenSecret=t
only "E1 a stored token still works" maturad.yaml has 'MATURA_TRANSIT_TOKEN$' "${bao[@]}" --set keys.transit.tokenSecret=t
refuses "E1 a role and a stored token are one too many" "unset keys.transit.tokenSecret" "${k8s[@]}" --set keys.transit.tokenSecret=t
refuses "E1 one of the two is needed" "keys.transit.kubernetes.role" "${bao[@]}"
prev=(--set 'keys.previous[0].provider=transit' --set 'keys.previous[0].transit.addr=https://old.example.com'
  --set 'keys.previous[0].transit.kubernetes.role=old')
only "E1 an earlier key may log in the same way" maturad.yaml has \
  'MATURA_KEK_PREVIOUS_1_TRANSIT_K8S_TOKEN_FILE, value: "/var/run/secrets/matura/transit/previous-1"' "${prev[@]}"
only "E1 with a token of its own" maturad.yaml has 'path: previous-1' "${prev[@]}"
only "E1 and no stored one" maturad.yaml lacks 'TRANSIT_TOKEN$' "${prev[@]}"
refuses "E1 an earlier key's role and token are one too many" "unset keys.previous[0].transit.tokenSecret" "${prev[@]}" \
  --set 'keys.previous[0].transit.tokenSecret=t'

# E3 and the provisioner's statement timeout
only "E3 the migration gives way to the serving pods" migrate.yaml has 'MATURA_MIGRATE_LOCK_TIMEOUT, value: "10s"'
only "E3 another wait" migrate.yaml has 'MATURA_MIGRATE_LOCK_TIMEOUT, value: "1m"' --set database.migrate.lockTimeout=1m
only "E3 0 waits for ever" migrate.yaml has 'MATURA_MIGRATE_LOCK_TIMEOUT, value: "0"' --set database.migrate.lockTimeout=0
only "E3 empty leaves maturad's default" migrate.yaml lacks 'LOCK_TIMEOUT' --set database.migrate.lockTimeout=
only "E3 values kept from an earlier chart too" migrate.yaml lacks 'LOCK_TIMEOUT' --set database.migrate.lockTimeout=null
only "the provisioner's statement timeout is maturad's own by default" maturad.yaml lacks 'STATEMENT_TIMEOUT'
only "the provisioner's statement timeout can be set" maturad.yaml has 'MATURA_PROVISIONER_STATEMENT_TIMEOUT, value: "10m"' \
  --set maturad.provisionerStatementTimeout=10m
only "the isolation check's period is maturad's own by default" maturad.yaml lacks 'ISOLATION_CHECK_EVERY'
only "the isolation check's period can be set" maturad.yaml has 'MATURA_ISOLATION_CHECK_EVERY, value: "48h"' \
  --set maturad.isolationCheckEvery=48h
only "the grace period for legacy bindings is maturad's own by default" maturad.yaml lacks 'APP_READY_GRACE'
only "the grace period for legacy bindings can be turned off" maturad.yaml has 'MATURA_APP_READY_GRACE, value: "off"' \
  --set maturad.appReadyGrace=off

# E10: the metrics port is on a headless Service of its own, which a load balancer never publishes
metrics() { local what=$1; shift
  if render "$@" --set metrics.serviceMonitor.enabled=true | python3 -I -c '
import re, sys
docs = re.split(r"(?m)^---\s*$", sys.stdin.read())
kind = lambda d: (re.search(r"(?m)^kind: (\S+)", d) or [None, None])[1]
name = lambda d: re.search(r"(?m)^  name: (\S+)", d)[1]
services = {name(d): d for d in docs if kind(d) == "Service"}
public = services["matura"].split("\nspec:", 1)[1]
assert "6006" not in public and "metrics" not in public, "the public Service carries the metrics port"
own = services["matura-metrics"]
assert "clusterIP: None" in own and "type: ClusterIP" in own and re.findall(r"port: (\d+)", own) == ["6006"], own
assert "component: metrics" in own and "matura.dev/job: matura" in own, own
assert [n for n, d in services.items() if "6006" in d.split("\nspec:", 1)[1]] == ["matura-metrics"]
monitor = [d for d in docs if kind(d) == "ServiceMonitor"][0]
assert "jobLabel: matura.dev/job" in monitor and "component: metrics" in monitor, monitor
'; then pass "$what"; else fail "$what"; fi; }
metrics "E10 only the metrics Service has port 6006, and Prometheus finds it under the same job"
metrics "E10 also with a LoadBalancer Service" --set service.type=LoadBalancer

# E9: who reaches the HTTP ports, and what maturad and Keycloak reach
# policy <what> <python over ingress(name) and egress(name): each a list of rules as text> <helm args…>
policy() { local what=$1 code=$2; shift 2
  if render "$@" --show-only templates/networkpolicy.yaml | python3 -I -c '
import re, sys
docs = {re.search(r"(?m)^  name: (\S+)", d)[1]: d for d in re.split(r"(?m)^---\s*$", sys.stdin.read())
        if "kind: NetworkPolicy" in d}
def rules(name, direction):
    d = docs[name]
    if f"\n  {direction}:\n" not in d: return []
    body = re.split(r"(?m)^  (?=\S)", d.split(f"\n  {direction}:\n", 1)[1])[0]
    return [r for r in re.split(r"(?m)^    - ", body) if r.strip()]
ingress = lambda n: rules(n, "ingress")
egress = lambda n: rules(n, "egress")
port = lambda rs, p: [r for r in rs if re.search(rf"port: {p} ", r)]
peers = lambda r: re.findall(r"component: ([\w-]+)", r)
exec(sys.argv[1])
' "$code"; then pass "$what"; else fail "$what"; fi; }
policy "E9 by default every pod reaches 6001 and 6002, and nothing limits egress" '
assert not port(ingress("matura"), 6001)[0].startswith("from:") and not port(ingress("matura-keycloak"), 6002)[0].startswith("from:")
assert not any("Egress" in d or "egress:" in d.split("\nspec:")[1] for d in docs.values())'
from=(--set 'networkPolicy.ingressFrom[0].namespaceSelector.matchLabels.team=edge')
policy "E9 ingressFrom limits maturad, which Keycloak still reaches" '
[r] = port(ingress("matura"), 6001)
assert r.startswith("from:") and "team: edge" in r and peers(r) == ["keycloak"], r' "${from[@]}"
policy "E9 and Keycloak, which maturad and Keycloak still reach" '
[r] = port(ingress("matura-keycloak"), 6002)
assert r.startswith("from:") and "team: edge" in r and sorted(peers(r)) == ["keycloak", "maturad", "realm-update"], r' "${from[@]}"
policy "E9 drop-in: only the peers named reach maturad" '
[r] = port(ingress("matura"), 6001)
assert "team: edge" in r and peers(r) == [], r' "${from[@]}" "${dropin[@]}"
out=(--set networkPolicy.egress.enabled=true --set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=openfga-key)
policy "E9 egress: DNS, each other, OpenFGA and public addresses only" '
for name in ("matura", "matura-keycloak"):
    d = docs[name]; assert "policyTypes: [Ingress, Egress]" in d
    for r in egress(name):
        assert "port: 53" in r or r.startswith("to:"), "a rule to everywhere: " + r
    [public] = [r for r in egress(name) if "0.0.0.0/0" in r]
    for cidr in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10"):
        assert cidr in public, cidr
    assert public.index("::/0") < public.index("fc00::/7"), "an IPv6 range excepted from IPv4"
    assert len(egress(name)) == 4, egress(name)
m, k = egress("matura"), egress("matura-keycloak")
assert peers(port(m, 6002)[0]) == ["keycloak"] and peers(port(m, 6004)[0]) == ["openfga"]
assert peers(port(k, 6007)[0]) == ["maturad"] and not port(k, 6001)
assert peers(port(k, 7800)[0]) == ["keycloak"]' "${out[@]}"
policy "E9 egress: the peers named, each to its own component" '
m, k = "".join(egress("matura")), "".join(egress("matura-keycloak"))
assert "10.20.0.0/24" in m and "10.30.0.0/24" not in m and "10.30.0.0/24" in k and "10.20.0.0/24" not in k
assert "10.42.0.0/16" in m and "10.42.0.0/16" in k' "${out[@]}" \
  --set 'networkPolicy.egress.maturadTo[0].ipBlock.cidr=10.20.0.0/24' \
  --set 'networkPolicy.egress.keycloakTo[0].ipBlock.cidr=10.30.0.0/24' \
  --set 'networkPolicy.egress.privateCIDRs={10.42.0.0/16}'
policy "E9 egress: Keycloak on the public port during that upgrade" '
assert port(egress("matura-keycloak"), 6001)' "${out[@]}" --set internalAPI.onPublicPort=true

# E12: private registries, zones, Keycloak settings and drains
all=(--set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=openfga-key)
pull=("${all[@]}" --set 'imagePullSecrets[0].name=regcred' --set priorityClassName=critical)
for t in maturad:1 migrate:1 keycloak:1 openfga:1; do
  count "E12 ${t%:*} has the pull secret" ${t%:*}.yaml 1 '^        - name: regcred$' "${pull[@]}"
  count "E12 ${t%:*} has the priority class" ${t%:*}.yaml 1 '^      priorityClassName: "critical"$' "${pull[@]}"
done
check "E12 a mirror replaces the registry of every image" bash -c "set -o pipefail
  images=\$(helm template matura $chart ${base[*]} ${all[*]} --set global.imageRegistry=mirror.example.com:5000/ | grep -E '^ +image: ')
  [ \$(wc -l <<<\"\$images\") = 9 ] && ! grep -vE 'image: \"mirror.example.com:5000/(marunsct/matura|openfga/openfga:|python:)' <<<\"\$images\""
for t in maturad keycloak openfga; do
  count "E12 $t spreads across zones" $t.yaml 1 'topologyKey: topology.kubernetes.io/zone' "${all[@]}"
  only "E12 a drain may take one $t pod" $t.yaml has '^  maxUnavailable: 1$' "${all[@]}" --set replicaCount=1
done
only "E12 minAvailable when asked for" maturad.yaml has '^  minAvailable: 1$' --set podDisruptionBudget.minAvailable=1
kc=(--set 'keycloak.extraEnv[0].name=KC_LOG_LEVEL' --set 'keycloak.extraEnv[0].value=debug'
  --set 'keycloak.extraArgs={--spi-authenticator--matura-second-factor--enrol-action=webauthn-register}'
  --set keycloak.affinity.nodeAffinity.x=y --set keycloak.podAnnotations.a=b)
only "E12 Keycloak takes more environment" keycloak.yaml has 'name: KC_LOG_LEVEL' "${kc[@]}"
only "E12 and more arguments" keycloak.yaml has \
  'args: \["start","--optimized","--import-realm","--spi-authenticator--matura-second-factor--enrol-action=webauthn-register"\]' "${kc[@]}"
only "E12 and an affinity" keycloak.yaml has '^        nodeAffinity:' "${kc[@]}"
only "E12 and annotations" keycloak.yaml has '^        a: b$' "${kc[@]}"
count "E12 OpenFGA takes more environment, its migration too" openfga.yaml 2 'name: OPENFGA_LOG_LEVEL' "${all[@]}" \
  --set 'openfga.extraEnv[0].name=OPENFGA_LOG_LEVEL' --set 'openfga.extraEnv[0].value=debug'

# E15: behind the chart's ingress, client addresses are the ingress's unless it is told whom to believe
noproxy=(--set ingress.enabled=true --set 'ingress.tls[0].hosts={id.example.com,login.example.com}')
refuses "E15 an ingress without trustedProxies is refused in production" "set trustedProxies" "${noproxy[@]}"
refuses "E15 in staging too" "set trustedProxies" "${noproxy[@]}" --set env=staging
has "E15 unless the ingress passes client addresses through" 'kind: Ingress' "${noproxy[@]}" \
  --set ingress.directClientAddresses=true
has "E15 development may leave it empty" 'kind: Ingress' "${noproxy[@]}" --set env=development

# E8: scheduled backups, when asked for
bk=(--set backup.enabled=true --set backup.database.existingSecret=backup-db
  --set backup.encryption.recipientSecret=backup-pub --set backup.encryption.identitySecret=backup-key
  --set backup.restoreTest.tokenSecret=backup-token)
lacks "E8 no backup jobs unless enabled" 'kind: CronJob'
count "E8 a backup job and a restore test" backup-cronjob.yaml 2 '^kind: CronJob$' "${bk[@]}"
for p in 'runAsNonRoot: true' 'runAsUser: 999' 'readOnlyRootFilesystem: true' 'allowPrivilegeEscalation: false' \
  'type: RuntimeDefault' 'automountServiceAccountToken: false'; do
  count "E8 both with $p" backup-cronjob.yaml 2 "$p" "${bk[@]}"
done
count "E8 only the restore test has the identity" backup-cronjob.yaml 1 'secretName: backup-key' "${bk[@]}"
only "E8 the result is reported to maturad" backup-cronjob.yaml has 'value: "http://matura:6001"' "${bk[@]}"
only "E8 old backups are pruned" backup-cronjob.yaml has 'prune /backups 35$' "${bk[@]}"
count "S27 before a backup too, so that a full volume frees itself" backup-cronjob.yaml 2 'prune /backups 35( |$)' "${bk[@]}"
only "S27 and a prune that fails does not stop the backup" backup-cronjob.yaml has 'prune /backups 35 [|][|] true$' "${bk[@]}"
count "S27 no pruning when backups are kept for ever" backup-cronjob.yaml 0 'prune /backups [0-9]' "${bk[@]}" --set backup.retentionDays=0
only "E8 the volume outlives the release" backup-cronjob.yaml has 'helm.sh/resource-policy: keep' "${bk[@]}"
only "E8 closed ingress still takes the report" backup-cronjob.yaml has 'name: matura-backup-report' "${bk[@]}" \
  --set 'networkPolicy.ingressFrom[0].namespaceSelector.matchLabels.team=edge'
only "E8 a copy runs after the backup" backup-cronjob.yaml has '^          initContainers:' "${bk[@]}" \
  --set backup.copy.image.repository=rclone/rclone --set backup.copy.image.tag=1
check "E8 CronJob names fit in 52 characters" bash -c "set -o pipefail
  helm template $(printf 'r%.0s' {1..50}) $chart ${base[*]} ${bk[*]} --show-only templates/backup-cronjob.yaml |
    awk '/^kind: CronJob/ { c = 1 } c && /^  name: / { if (length(\$2) > 52) bad = 1; n++; c = 0 } END { exit bad || n != 2 }'"
check "E8 the jobs run scripts/backup.sh as it is" bash -c "set -o pipefail
  helm template matura $chart ${base[*]} ${bk[*]} --show-only templates/backup-cronjob.yaml |
    awk '/^  backup.sh: [|]-/ { s = 1; next } /^---/ { s = 0 } s' | sed 's/^    //' | diff -B - scripts/backup.sh"
refuses "E8 the jobs need the database's Secret" "backup.database.existingSecret" --set backup.enabled=true
refuses "E8 unencrypted backups are asked for by name" "allowUnencrypted" --set backup.enabled=true \
  --set backup.database.existingSecret=d
refuses "E8 a restore test of encrypted backups needs the identity" "identitySecret" "${bk[@]}" \
  --set backup.encryption.identitySecret=

# S27: mistakes the chart refuses, before anything is installed
nokey=(--set openfga.enabled=true --set openfga.datastore.existingSecret=x)
refuses "S27 OpenFGA without a key is refused in production" "openfga.presharedKeySecret" "${nokey[@]}"
refuses "S27 in staging too" "openfga.presharedKeySecret" "${nokey[@]}" --set env=staging
only "S27 development may leave the key out" openfga.yaml lacks 'OPENFGA_AUTHN' "${nokey[@]}" --set env=development

only "S27 the migration Job first asks whether it would break the pods that serve" migrate.yaml has 'args: \["migrate","--check"\]'
only "S27 before it migrates" migrate.yaml has '^      initContainers:$'
only "S27 and does not ask again when the answer is yes" migrate.yaml has 'podFailurePolicy:'
only "S27 unless told that it may" migrate.yaml lacks 'check|initContainers|podFailurePolicy' --set database.migrate.allowBreaking=true
only "S27 then it only migrates" migrate.yaml has 'args: \["migrate"\]' --set database.migrate.allowBreaking=true
count "S27 the check is given the owner's URL too" migrate.yaml 2 'name: MATURA_MIGRATE_DATABASE_URL'

only "S27 Keycloak rolls by default" keycloak.yaml has '^  strategy: \{ type: RollingUpdate \}$'
only "S27 or stops before the new version starts" keycloak.yaml has '^  strategy: \{ type: Recreate \}$' --set keycloak.updateStrategy=Recreate
only "S27 values kept from an earlier chart roll too" keycloak.yaml has '^  strategy: \{ type: RollingUpdate \}$' \
  --set keycloak.updateStrategy=null
for t in keycloak openfga; do
  count "S27 the pull policy of $t" $t.yaml 2 'imagePullPolicy: Always' "${fga[@]}" --set $t.image.pullPolicy=Always
  count "S27 none kept from an earlier chart, for $t" $t.yaml 0 'imagePullPolicy' "${fga[@]}" --set $t.image.pullPolicy=null
done

# misspelt <key> <helm args…>: the key is refused by its name
misspelt() { local key=$1; shift; refuses "S27 the misspelt $key is refused" "'${key##*.}'" "$@" ; }
for key in trustedProxy backup.retentionDay podDisruptionBudget.enable networkPolicy.egress.enable maturad.selfSignUp \
  keycloak.replicas keycloak.image.policy keycloak.socialProviders.google.domain openfga.presharedKey secrets.keK \
  database.migrate.allowBreakin ingress.maturad.hosts smtp.address keys.transit.kubernetes.Role \
  backup.restoreTest.maxAge metrics.prometheusRule.thresholds.errorRate restore.enabled; do
  misspelt $key --set $key=1
done
refuses "S27 an unknown env is refused" "env" --set env=prod
refuses "S27 an unknown key provider is refused" "keys/provider" --set keys.provider=vault
refuses "S27 an unknown OpenFGA datastore is refused" "openfga/datastore/engine" "${fga[@]}" --set openfga.datastore.engine=mysql
refuses "S27 the text false is not a switch" "backup/enabled" --set-string backup.enabled=false
refuses "S27 a number with a unit is not a number of days" "backup/retentionDays" "${bk[@]}" --set backup.retentionDays=35d
unquoted=$(mktemp); echo 'maturad: { operatorSecondFactor: off }' > "$unquoted"    # YAML reads false, not "off"
refuses "S27 an unquoted off is not taken for unset" "operatorSecondFactor" -f "$unquoted"
rm -f "$unquoted"
free=(--set keycloak.resources.limits.cpu=2 --set podSecurityContext.runAsUser=1000 --set securityContext.privileged=false
  --set ingress.annotations.a=b --set nodeSelector.disk=ssd --set 'tolerations[0].key=a' --set affinity.podAffinity.x=y
  --set 'maturad.extraEnv[0].name=A' --set 'maturad.extraEnv[0].valueFrom.fieldRef.fieldPath=metadata.name'
  --set 'networkPolicy.ingressFrom[0].podSelector.matchLabels.a=b' --set 'networkPolicy.metricsFrom[0].ipBlock.cidr=10.0.0.0/8'
  --set metrics.prometheusRule.labels.release=x --set global.other=1 --set enabled=true)
has "S27 what goes to Kubernetes as it is, and a parent chart's values, stay free" 'runAsUser: 1000' "${free[@]}"
has "S27 null means unset everywhere" 'kind: Deployment' --set serviceAccount=null --set smtp.security=null \
  --set database.migrate.lockTimeout=null --set networkPolicy.metricsFrom=null --set podDisruptionBudget.minAvailable=null \
  --set image.tag=null --set backup.podSecurityContext.runAsUser=null --set networkPolicy.egress=null --set trustedProxies=null
# helm reads values.yaml; minAvailable has no default, and enabled is for a parent chart's condition
values=$(mktemp -d); mkdir "$values/templates"; cp $chart/values.yaml "$values"
printf 'apiVersion: v2\nname: values\nversion: 0.0.0\n' > "$values/Chart.yaml"
echo 'json: {{ .Values | toJson }}' > "$values/templates/values.yaml"
if helm template x "$values" | sed -n 's/^json: //p' | python3 -I -c '
import json, sys
bad = []
def compare(value, schema, at):
    if "properties" not in schema or not isinstance(value, dict): return    # free, or a leaf
    for k in value.keys() ^ schema["properties"].keys():
        if at + k not in ("enabled", "podDisruptionBudget.minAvailable"): bad.append(at + k)
    for k in value.keys() & schema["properties"].keys(): compare(value[k], schema["properties"][k], f"{at}{k}.")
compare(json.load(sys.stdin), json.load(open(sys.argv[1])), "")
sys.exit(", ".join(bad) if bad else 0)' $chart/values.schema.json
then pass "S27 the schema names every value of values.yaml, and no other"
else fail "S27 the schema names every value of values.yaml, and no other"; fi
rm -rf "$values"

# RU: after an install or upgrade a Job brings the realm up to date with keycloak/update_realm.py
ru=realm-update.yaml
only "RU a Job runs after install and upgrade" $ru has '^    helm.sh/hook: post-install,post-upgrade$'
only "RU a finished Job stays for its log until the next one" $ru has '^    helm.sh/hook-delete-policy: before-hook-creation$'
only "RU at most a week" $ru has '^  ttlSecondsAfterFinished: 604800$'
only "RU the Job applies what is missing" $ru has '^            - --apply$'
only "RU in the sign-in realm" $ru has '^            - "--realm=matura"$'
only "RU also one of another name" $ru has '^            - "--realm=acme"$' --set keycloak.issuer=https://login.example.com/realms/acme
only "RU with the operator role" $ru has '^            - "--role=ops"$' --set maturad.operatorRole=ops
only "RU signs in as Keycloak's administrator" $ru has 'name: KC_ADMIN_PASSWORD, valueFrom: \{ secretKeyRef: \{ name: "keycloak-admin", key: password \} \}'
count "RU or as another one" $ru 2 'secretKeyRef: \{ name: "realm-admin", key: (username|password) \}' --set keycloak.realmUpdate.adminSecret=realm-admin
count "RU and has no other secret" $ru 2 'secretKeyRef|secretName'
only "RU compares with the chart's realm file" $ru has 'configMap: \{ name: matura-realm \}'
for p in 'runAsNonRoot: true' 'runAsUser: 65534' 'type: RuntimeDefault' 'automountServiceAccountToken: false'; do
  count "RU the pod: $p" $ru 1 "$p"
done
count "RU both containers have a read-only root filesystem" $ru 2 'readOnlyRootFilesystem: true'
count "RU no fixed user when asked for (OpenShift)" $ru 0 'runAsUser' \
  --set keycloak.realmUpdate.podSecurityContext=null
for f in update_realm.py require_operator_second_factor.py; do
  check "RU the Job runs keycloak/$f as it is" bash -c "set -o pipefail
    helm template matura $chart ${base[*]} --show-only templates/$ru |
      awk '/^  $f: [|]\$/ { s = 1; next } /^(  [^ ]|[^ ])/ { s = 0 } s' | sed 's/^    //' | cmp - keycloak/$f"
done
check "RU its image is the Compose file's" bash -c "set -o pipefail
  want=\$(sed -n 's/^    image: \(python:.*\)/\1/p' deploy/compose/compose.yaml); [ -n \"\$want\" ] &&
  helm template matura $chart ${base[*]} --show-only templates/$ru | grep -F \"image: \\\"\$want\\\"\""
# the script needs Keycloak pods of this release: a Service of its own finds only those with the new image
check "RU it talks to pods with the release's Keycloak image only" bash -c "set -o pipefail
  label() { helm template matura $chart ${base[*]} --set keycloak.image.tag=\$1 --show-only templates/\$2 | sed -n 's/^ *\(matura.dev\/keycloak-image: .*\)/\1/p'; }
  a=\$(label one keycloak.yaml) && [ \$(wc -l <<<\"\$a\") = 1 ] && [ -n \"\$a\" ] && [ \"\$a\" = \"\$(label one $ru)\" ] && [ \"\$a\" != \"\$(label two keycloak.yaml)\" ]"
only "RU waits for them" $ru has '/dev/tcp/matura-keycloak-update/6002'
only "RU and calls them" $ru has '^            - "--url=http://matura-keycloak-update:6002"$'
count "RU a pod label cannot replace the image's" keycloak.yaml 1 'matura.dev/keycloak-image: [^x]' --set 'keycloak.podLabels.matura\.dev/keycloak-image=x'
# a realm the chart's import does not make may not be there yet at an install
for other in keycloak.importRealm=false keycloak.issuer=https://login.example.com/realms/acme; do
  only "RU after upgrades only with $other" $ru has '^    helm.sh/hook: post-upgrade$' --set $other
done
has "RU which still has the realm file to compare with" '^  matura-realm.json: ' --set keycloak.importRealm=false
only "RU while Keycloak does not import it" keycloak.yaml lacks 'import-realm|data/import' --set keycloak.importRealm=false
off='component: realm-update|scripts/update_realm|keycloak-update'
only "MCP no outside client by itself" $ru has '^ +- "--mcp-hosts="$'
only "MCP nor in maturad" maturad.yaml lacks MATURA_MCP_CLIENT_HOSTS
hosts=(--set 'maturad.mcpClientHosts={claude.ai,*.example.com}')
only "MCP the hosts reach the realm update" $ru has '^ +- "--mcp-hosts=claude\.ai,\*\.example\.com"$' "${hosts[@]}"
only "MCP and maturad" maturad.yaml has 'MATURA_MCP_CLIENT_HOSTS, value: "claude\.ai,\*\.example\.com"' "${hosts[@]}"
refuses "MCP a host is a name" "mcpClientHosts" --set 'maturad.mcpClientHosts={localhost}'
lacks "RU not when turned off" "$off" --set keycloak.realmUpdate.enabled=false
lacks "RU nor in drop-in mode" "$off" "${dropin[@]}" --set networkPolicy.egress.enabled=true
lacks "RU nor while a restore is compared" "$off" --set restore.reconcile.enabled=true
lacks "RU nothing of the realm file without either" '^  matura-realm.json' --set keycloak.importRealm=false --set keycloak.realmUpdate.enabled=false
refuses "RU never the administrator realm" "administrator realm" --set keycloak.issuer=https://login.example.com/realms/master
check "RU names fit in 63 characters" bash -c "set -o pipefail
  helm template $(printf 'r%.0s' {1..53}) $chart ${base[*]} --show-only templates/$ru |
    awk '/^  name: / { n++; if (length(\$2) > 63) bad = 1 } END { exit bad || n != 3 }'"
policy "RU a limited Keycloak lets the Job in" '
[r] = port(ingress("matura-keycloak"), 6002)
assert "component: realm-update" in r, r
assert "realm-update" not in "".join(ingress("matura")), "maturad too"' "${from[@]}"
policy "RU limited egress leaves the Job DNS and Keycloak" '
d = docs["matura-realm-update"]; assert "policyTypes: [Ingress, Egress]" in d and not ingress("matura-realm-update")
[dns, kc] = egress("matura-realm-update")
assert "port: 53" in dns and peers(kc) == ["keycloak"] and re.findall(r"port: (\d+)", kc) == ["6002"]' "${out[@]}"
for t in 'nodeSelector.disk=ssd' 'tolerations[0].key=ssd' 'imagePullSecrets[0].name=ssd' 'priorityClassName=ssd'; do
  only "RU the pod takes $t" $ru has 'ssd' --set "$t"
done
misspelt keycloak.realmUpdate.enable --set keycloak.realmUpdate.enable=1
misspelt keycloak.realmUpdate.image.digest --set keycloak.realmUpdate.image.digest=1

# S27: after a restore, the chart starts everything but maturad and compares the restored databases
restore=(--set restore.reconcile.enabled=true)
lacks "S27 no restore Job unless asked for" 'component: restore'
only "S27 the restore Job compares and repairs" restore-job.yaml has 'args: \["reconcile","--after-restore","--repair"\]' "${restore[@]}"
only "S27 and is not repeated" restore-job.yaml has 'backoffLimit: 0' "${restore[@]}"
only "S27 it waits for Keycloak" restore-job.yaml has '/dev/tcp/matura-keycloak/6002' "${restore[@]}"
only "S27 with a Keycloak of your own it does not" restore-job.yaml lacks 'initContainers|/dev/tcp' "${restore[@]}" "${dropin[@]}"
only "S27 no maturad serves meanwhile" maturad.yaml has '^  replicas: 0$' "${restore[@]}"
only "S27 nor with autoscaling" maturad.yaml has '^  replicas: 0$' "${restore[@]}" --set autoscaling.enabled=true
only "S27 so Keycloak does not wait for one" keycloak.yaml lacks 'wait-for-maturad' "${restore[@]}"
only "S27 nor does the migration ask whom it would break" migrate.yaml lacks '"--check"' "${restore[@]}"
only "S27 Keycloak lets the Job in" networkpolicy.yaml has 'component: restore' "${restore[@]}" "${from[@]}"
only "S27 and nothing of the kind otherwise" networkpolicy.yaml lacks 'component: restore' "${from[@]}"
only "S27 it is not behind maturad's Services" restore-job.yaml lacks 'component: maturad' "${restore[@]}"
# the Job's container has the image, environment, mounts, volumes, placement and account of the Deployment's
same() { local what=$1 maturad job out; shift
  maturad=$(render "$@" "${restore[@]}" --show-only templates/maturad.yaml)
  job=$(render "$@" "${restore[@]}" --show-only templates/restore-job.yaml)
  if out=$(python3 -I - "$maturad" "$job" 2>&1 <<'PY'
import re, sys
def settings(text, kind, container):
    [doc] = [d for d in re.split(r"(?m)^---\s*$", text) if re.search(rf"(?m)^kind: {kind}$", d)]
    parts = [re.search(p, doc)[0] for p in (r"serviceAccountName: .*", r"automountServiceAccountToken: .*")]
    after = "\n" + doc.split(f"        - name: {container}\n", 1)[1]
    # the container's own keys, then the pod's that follow it
    keys = {k.split(":")[0]: k for _, k in
            re.findall(r"(?m)^( {6}| {10})(?=[a-zA-Z])((?:.*\n?)(?:^(?:\1[ -].*|\s*#.*)\n?)*)", after)}
    for own in ("args", "ports", "lifecycle", "readinessProbe", "livenessProbe", "startupProbe"): keys.pop(own, None)
    return parts, {k: v.rstrip() for k, v in keys.items()}
a, b = settings(sys.argv[1], "Deployment", "maturad"), settings(sys.argv[2], "Job", "reconcile")
assert "MATURA_KEK" in a[1]["env"] and "image" in a[1], a
assert a == b, [k for k in a[1].keys() | b[1].keys() if a[1].get(k) != b[1].get(k)] or (a[0], b[0])
PY
  ); then pass "$what"; else fail "$what: $(tail -n1 <<<"$out")"; fi; }
same "S27 the restore Job has maturad's settings"
same "S27 all of them" "${k8s[@]}" "${irsa[@]}" "${ca[@]}" "${tp[@]}" --set smtp.addr=s:587 --set smtp.existingSecret=m \
  --set 'maturad.extraEnv[0].name=X' --set 'maturad.extraEnv[0].value=y' --set nodeSelector.disk=ssd \
  --set affinity.x=y --set maturad.maxTokenLifetime=8m

echo "# Keycloak's entry script"
# kcstart <NAME=value…> -- <arguments>: runs keycloak/matura-kc.sh as far as kc.sh, which only prints what it was given
kcstart() {
  local set=(); while [ "$1" != -- ]; do set+=("$1"); shift; done; shift
  env -i PATH="$PATH" "${set[@]}" bash -c 'exec() { echo "started: $*"; env; }; script=$1; shift; . "$script"' bash \
    keycloak/matura-kc.sh "$@" 2>&1
}
kcruns() { local what=$1 want=$2 out; shift 2    # it must start, with this line in what kc.sh gets
  if ! out=$(kcstart "$@"); then fail "$what: $(tail -n1 <<<"$out")"
  elif grep -qxF -- "$want" <<<"$out"; then pass "$what"; else fail "$what: not given $want"; fi; }
kcrefuses() { local what=$1 want=$2 out; shift 2
  if out=$(kcstart "$@"); then fail "$what: started"
  elif grep -qF -- "$want" <<<"$out" && ! grep -qF "started:" <<<"$out"; then pass "$what"
  else fail "$what: $(tail -n1 <<<"$out")"; fi; }
kcenv=(MATURA_INTERNAL_TOKEN=$long MATURA_KEYCLOAK_CLIENT_SECRET=$long)
kcimport=("${kcenv[@]}" MATURA_PUBLIC_URL=https://id.example.com)
kcrefuses "KC2 no start without the internal token" "MATURA_INTERNAL_TOKEN must be" -- start --optimized
kcrefuses "KC2 nor with a short one" "MATURA_INTERNAL_TOKEN must be" MATURA_INTERNAL_TOKEN=short -- start-dev
kcrefuses "KC2 nor with a line break in it" "line break" MATURA_INTERNAL_TOKEN=$long$'\n' -- start --optimized
kcruns "KC2 other commands need none" "started: /opt/keycloak/bin/kc.sh show-config" -- show-config
kcruns "KC2 a start with the token" "started: /opt/keycloak/bin/kc.sh start --optimized" MATURA_INTERNAL_TOKEN=$long -- \
  start --optimized
kcruns "KC2 a replaced maturad is found again at once" "JAVA_OPTS_APPEND=-Dsun.net.inetaddr.ttl=1 -Dx=y" \
  JAVA_OPTS_APPEND=-Dx=y MATURA_INTERNAL_TOKEN=$long -- start --optimized
kcruns "KC2 slashes after the public URL are dropped" "MATURA_PUBLIC_URL=https://id.example.com:8443" "${kcenv[@]}" \
  MATURA_PUBLIC_URL=https://id.example.com:8443// -- start --optimized --import-realm
for url in https://id.example.com/matura 'https://id.example.com?a=b' 'https://id.example.com"' 'https://${HOST}' \
  'https://id.example.com#x' https://user@id.example.com id.example.com 'https://a b' https:// ''; do
  kcrefuses "KC2 the public URL '$url' is refused" "MATURA_PUBLIC_URL" "${kcenv[@]}" "MATURA_PUBLIC_URL=$url" -- \
    start-dev --import-realm
done
kcrefuses "KC2 a public URL over http is refused" "must start with https://" "${kcenv[@]}" \
  MATURA_PUBLIC_URL=http://id.example.com -- start --optimized --import-realm
for dev in MATURA_ENV=development KC_HOSTNAME=http://localhost:6002; do
  kcruns "KC2 but not in a development installation ($dev)" "MATURA_PUBLIC_URL=http://localhost:6001" "${kcenv[@]}" \
    MATURA_PUBLIC_URL=http://localhost:6001 "$dev" -- start --optimized --import-realm
done
kcruns "KC2 nor in Keycloak's development mode" "MATURA_PUBLIC_URL=http://localhost:6001" "${kcenv[@]}" \
  MATURA_PUBLIC_URL=http://localhost:6001 -- start-dev --import-realm
smtp=MATURA_KEYCLOAK_SMTP
kcruns "KC2 mail goes over STARTTLS unless told otherwise" "${smtp}_STARTTLS=true" "${kcimport[@]}" \
  ${smtp}_HOST=mail.example.com -- start --import-realm
kcruns "KC2 or over TLS from the first byte" "${smtp}_STARTTLS=false" "${kcimport[@]}" ${smtp}_HOST=mail.example.com \
  ${smtp}_SSL=true -- start --import-realm
for off in false ''; do
  kcrefuses "KC2 mail in clear is refused (STARTTLS '$off')" "in clear" "${kcimport[@]}" ${smtp}_HOST=mail.example.com \
    "${smtp}_STARTTLS=$off" -- start --import-realm
done
kcrefuses "KC2 also to a name that only starts like this machine" "in clear" "${kcimport[@]}" \
  ${smtp}_HOST=127.0.0.1.example.com ${smtp}_STARTTLS=false -- start --import-realm
for host in localhost 127.0.0.1 ::1; do
  kcruns "KC2 but not to $host" "${smtp}_STARTTLS=false" "${kcimport[@]}" ${smtp}_HOST=$host ${smtp}_STARTTLS=false -- \
    start --import-realm
done
kcruns "KC2 the Compose stack's test mail server gets no STARTTLS" "${smtp}_STARTTLS=false" "${kcimport[@]}" \
  ${smtp}_HOST=mailpit ${smtp}_STARTTLS= -- start-dev --import-realm

echo "# realm"
realm=keycloak/realm/matura-realm.json
check "S11 the realm holds no default secret" bash -c "! grep -E '\"secret\"[^,]*:[^\"]*\"[^\"]*:' $realm && ! grep -q development-secret $realm"
check "S11 placeholders use the form Keycloak resolves (\${VAR}, not \${env.VAR})" bash -c "! grep -qF '\${env.' $realm"

check "U2 a realm update that stops anywhere in the operators' condition is finished by the next" \
  python3 -I deploy/test_realm_swap.py keycloak/update_realm.py
check "E10 the realm update offers the languages asked for and takes none away" \
  python3 -I deploy/test_realm_languages.py keycloak/update_realm.py
check "S13 no localhost in the production realm but the redirect of matura login" python3 -I -c "
import json; r=json.load(open('$realm')); c={x['clientId']:x for x in r['clients']}
assert c['matura-cli'].pop('redirectUris')==['http://127.0.0.1/*']
assert not [w for w in ('localhost','127.0.0.1') if w in json.dumps(r)]"
check "S13 no demo client and no unconfigured provider" bash -c "! grep -qE 'agentcanvas|set-me' $realm"
check "S13 the portal's redirect URIs come from the public URL" grep -qF '"${MATURA_PUBLIC_URL}/portal/*"' $realm
has "S13 the chart gives Keycloak the public URL" 'MATURA_PUBLIC_URL, value: "https://id.example.com"' --set publicURL=https://id.example.com/
lacks "S13 no social provider unless configured" 'identityProviders'
for set in "" "--set smtp.addr=relay.example.com:25"; do      # the chart rewrites the realm's JSON without mail
  has "B6 the chart's realm records sign-in events${set:+ (with mail)}" '"eventsEnabled": ?true' $set
  has "B6 keeps them 90 days${set:+ (with mail)}" '"eventsExpiration": ?7776000,' $set
  has "B6 and admin events without representations${set:+ (with mail)}" '"adminEventsDetailsEnabled": ?false' $set
done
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
only "SMTP maturad requires STARTTLS by default" maturad.yaml has 'MATURA_SMTP_SECURITY, value: "starttls"' "${mail[@]}"
only "SMTP maturad speaks TLS from the first byte" maturad.yaml has 'MATURA_SMTP_SECURITY, value: "tls"' \
  --set smtp.addr=smtp.example.com:465 --set smtp.security=tls
only "SMTP to the server's address" maturad.yaml has 'MATURA_SMTP_ADDR, value: "smtp.example.com:465"' \
  --set smtp.addr=smtp.example.com:465 --set smtp.security=tls
only "SMTP maturad uses STARTTLS on its STARTTLS address" maturad.yaml has 'MATURA_SMTP_SECURITY, value: "starttls"' \
  --set smtp.addr=smtp.example.com:465 --set smtp.security=tls --set smtp.maturadAddr=smtp.example.com:587
only "SMTP maturad is told none in development" maturad.yaml has 'MATURA_SMTP_SECURITY, value: "none"' \
  --set smtp.addr=relay:25 --set smtp.security=none --set env=development
only "SMTP a relay without TLS on this machine" maturad.yaml has 'MATURA_SMTP_SECURITY, value: "none"' \
  --set smtp.addr=127.0.0.1:25 --set smtp.security=none
only "SMTP no mail server, no security setting" maturad.yaml lacks 'MATURA_SMTP_SECURITY'
check "SMTP a security given in extraEnv is the only one" bash -c "set -o pipefail; helm template matura $chart ${base[*]} --set smtp.addr=relay:25 --set 'maturad.extraEnv[0].name=MATURA_SMTP_SECURITY' --set 'maturad.extraEnv[0].value=starttls' --show-only templates/maturad.yaml | { [ \$(grep -c MATURA_SMTP_SECURITY) = 1 ]; }"
refuses "SMTP no password in the clear outside development" "unencrypted" "${mail[@]}" --set smtp.security=none
refuses "SMTP no mail in the clear outside development" "in clear" --set smtp.addr=relay.example.com:25 --set smtp.security=none
refuses "SMTP nor in staging" "in clear" --set smtp.addr=10.0.0.5:25 --set smtp.security=none --set env=staging
refuses "SMTP a name that only starts like this machine" "in clear" --set smtp.addr=localhost.example.com:25 \
  --set smtp.security=none
refuses "SMTP a login without a server is refused" "smtp.addr is not" --set smtp.existingSecret=mail-login
only "SMTP development may log in without TLS" keycloak.yaml has 'MATURA_KEYCLOAK_SMTP_STARTTLS, value: "false"' \
  "${mail[@]}" --set smtp.security=none --set env=development
only "SMTP Keycloak trusts the private authority" keycloak.yaml has 'KC_TRUSTSTORE_PATHS, value: /etc/matura/ca' \
  --set trustedCA.existingSecret=my-ca

# social sign-in: maturad makes the providers in Keycloak (access features §2.3); the realm import never holds them
google=(--set keycloak.socialProviders.google.existingSecret=g)
lacks "S13 a configured provider is not pasted into the realm" '"identityProviders"|MATURA_GOOGLE_CLIENT' "${google[@]}"
only "S13 maturad takes the provider's id from the secret" maturad.yaml has 'name: MATURA_SOCIAL_GOOGLE_CLIENT_ID' "${google[@]}"
only "S13 and its secret" maturad.yaml has 'name: MATURA_SOCIAL_GOOGLE_CLIENT_SECRET' "${google[@]}"
only "S13 Keycloak is not given it" keycloak.yaml lacks 'CLIENT_SECRET.*key: clientSecret' "${google[@]}"
only "S13 no provider, no setting" maturad.yaml lacks 'MATURA_SOCIAL_' --set keycloak.socialProviders.google.hostedDomain=acme.com
only "S13 a hosted domain goes with its provider" maturad.yaml has 'MATURA_SOCIAL_GOOGLE_HOSTED_DOMAIN, value: "acme.com"' \
  "${google[@]}" --set keycloak.socialProviders.google.hostedDomain=acme.com

# E11: changing the internal token without a sign-in outage, and restarts for changed Secrets
only "E11 maturad takes the earlier internal tokens" maturad.yaml has \
  'secretKeyRef: \{ name: matura-secrets, key: internalTokenPrevious, optional: true \}'
only "E11 Keycloak does not" keycloak.yaml lacks 'internalTokenPrevious|INTERNAL_TOKEN_PREVIOUS'
only "E11 a chart-made Secret carries them" secrets.yaml has "internalTokenPrevious: \"${long}y\"" "${own[@]}" \
  --set secrets.internalTokenPrevious=${long}y
only "E11 and is emptied when they are left out" secrets.yaml has 'internalTokenPrevious: ""' "${own[@]}"
refuses "E11 a short earlier token is refused" "internalTokenPrevious must be at least 32" "${own[@]}" \
  --set secrets.internalTokenPrevious=short
sum() { local file=$1 key=$2; shift 2; render "$@" --show-only "templates/$file" | grep -F "$key:"; }
changes() { local what=$1 file=$2 key=$3 want=$4 a b; shift 4
  a=$(sum "$file" "$key" "${own[@]}"); b=$(sum "$file" "$key" "${own[@]}" "$@")
  if [ -z "$a" ] || [ -z "$b" ]; then fail "$what: no $key"
  elif { [ "$a" != "$b" ] && [ "$want" = changes ]; } || { [ "$a" = "$b" ] && [ "$want" = stays ]; }; then pass "$what"
  else fail "$what"; fi; }
prev=(--set secrets.internalTokenPrevious=${long}y)
changes "E11 an earlier token restarts maturad" maturad.yaml checksum/secrets changes "${prev[@]}"
changes "E11 and leaves Keycloak running" keycloak.yaml checksum/secrets stays "${prev[@]}"
changes "E11 another database Secret restarts maturad" maturad.yaml checksum/refs changes --set database.existingSecret=other
changes "E11 another mail Secret restarts maturad" maturad.yaml checksum/refs changes \
  --set smtp.addr=smtp.example.com:587 --set smtp.existingSecret=mail-login
changes "E11 another database Secret restarts Keycloak" keycloak.yaml checksum/refs changes \
  --set keycloak.database.existingSecret=other
changes "E11 another trusted CA restarts maturad" maturad.yaml checksum/refs changes --set trustedCA.existingSecret=my-ca
changes "E11 a changed chart-made database URL restarts maturad" maturad.yaml checksum/refs changes \
  --set database.existingSecret= --set database.url=postgres://app@db/matura --set database.migrateUrl=postgres://o@db/matura
check "E11 another OpenFGA key Secret restarts OpenFGA" bash -c "! diff <(helm template matura $chart ${base[*]} --set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=openfga-key --show-only templates/openfga.yaml | grep checksum/refs) <(helm template matura $chart ${base[*]} --set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=y --show-only templates/openfga.yaml | grep checksum/refs)"
only "E11 a pod annotation cannot replace the checksum" maturad.yaml lacks 'checksum/refs: mine' \
  --set-string 'maturad.podAnnotations.checksum/refs=mine'
only "A11 the token lifetime is maturad's default" maturad.yaml lacks 'MATURA_MAX_TOKEN_LIFETIME'
only "A11 the token lifetime is passed on" maturad.yaml has 'MATURA_MAX_TOKEN_LIFETIME, value: "8m"' \
  --set maturad.maxTokenLifetime=8m

# E7: Keycloak's metrics
kcm=(--set keycloak.metrics.serviceMonitor.enabled=true)
lacks "E7 Keycloak's metrics are off by default" 'keycloak-metrics|port: 9000'
only "E7 a headless Service for the management port" keycloak.yaml has 'name: matura-keycloak-metrics' "${kcm[@]}"
only "E7 a ServiceMonitor for it" servicemonitor.yaml has 'port: management' "${kcm[@]}"
only "E7 its series are called after Keycloak" keycloak.yaml has 'matura.dev/job: matura-keycloak' "${kcm[@]}"
only "E7 the port is open to the monitoring namespace" networkpolicy.yaml has 'ports: \[\{ port: 9000 \}\]' "${kcm[@]}"
only "E7 and to nobody when metrics are closed" networkpolicy.yaml lacks '9000' "${kcm[@]}" \
  --set networkPolicy.metricsFrom=null
check "E7 Keycloak's alerts come with its metrics" bash -c "set -o pipefail; helm template matura $chart ${base[*]} ${kcm[*]} --set metrics.prometheusRule.enabled=true --show-only templates/prometheusrule.yaml | grep -q MaturaKeycloakDown"
lacks "E7 not without them" 'MaturaKeycloakDown' --set metrics.prometheusRule.enabled=true
check "E7 the Keycloak image counts sign-ins" grep -q 'KC_EVENT_METRICS_USER_ENABLED=true' keycloak/Dockerfile

echo "# compose"
# --env-file: a developer's deploy/compose/.env changes nothing here
compose="--env-file /dev/null -f deploy/compose/compose.yaml"
check "compose file is valid" docker compose $compose config -q
check "S16 every published port is bound to this computer only (127.0.0.1 or ::1)" bash -c "docker compose $compose config --format json | python3 -I -c '
import json,sys
ports=[(n,p) for n,s in json.load(sys.stdin)[\"services\"].items() for p in s.get(\"ports\",[])]
assert ports and all(p.get(\"host_ip\") in (\"127.0.0.1\",\"::1\") for _,p in ports) and {p[\"published\"] for _,p in ports if p.get(\"host_ip\")==\"::1\"}=={p[\"published\"] for _,p in ports if p.get(\"host_ip\")==\"127.0.0.1\"}, ports'"

health=$(mktemp -d); cp deploy/examples/data-agent/compose.yaml "$health"; touch "$health/agent.env"
for f in deploy/compose/compose.yaml "$health/compose.yaml"; do
  check "S25 ${f/$health/deploy\/examples\/data-agent}: what is waited for until healthy has a health check" bash -c "set -o pipefail
    docker compose --env-file /dev/null -f '$f' config --format json | python3 -I -c '
import json,sys; s=json.load(sys.stdin)[\"services\"]
bad=[(n,d) for n,v in s.items() for d,c in v.get(\"depends_on\",{}).items() if c[\"condition\"]==\"service_healthy\" and not s[d].get(\"healthcheck\")]
sys.exit(str(bad) if bad else 0)'"
done
rm -rf "$health"

# the sign-in mode is kept: only an explicit choice turns real sign-in into development mode
mode=$(mktemp -d)
signin() { CHOSEN=$1 STATE=$mode sh deploy/compose/sign-in-mode.sh 2>&1; }
starts() { local out; if out=$(signin "$2") && grep -qF "sign-in mode: $3" <<<"$out"; then pass "$1"; else fail "$1"; fi; }
stops() { local out; if out=$(signin "$2"); then fail "$1: started"; elif grep -qF -- "$3" <<<"$out"; then pass "$1"; else fail "$1"; fi; }
starts "CM1 a first start needs no choice" "" dev
starts "CM1 development mode stays without a choice" "" dev
starts "CM1 real sign-in on request" oidc oidc
stops "CM1 real sign-in is not dropped for lack of the choice" "" "NOT STARTING maturad"
stops "CM1 nor on the next try" "" "echo MATURA_COMPOSE_AUTH=oidc >> deploy/compose/.env"
starts "CM1 real sign-in again" oidc oidc
starts "CM1 development mode when asked for" dev dev
starts "CM1 and then it is the remembered mode" "" dev
stops "CM1 a mistyped mode is refused" OIDC "must be oidc"
rm -f "$mode/mode"; rmdir "$mode"
check "CM1 maturad waits for the check" bash -c "docker compose $compose config --format json | python3 -I -c '
import json,sys; s=json.load(sys.stdin)[\"services\"]
assert s[\"maturad\"][\"depends_on\"][\"sign-in-mode-check\"][\"condition\"]==\"service_completed_successfully\"'"
check "U1 every up brings an existing realm up to date, after the dev setup" bash -c "docker compose $compose config --format json | python3 -I -c '
import json,sys; s=json.load(sys.stdin)[\"services\"][\"keycloak-realm-update\"]
assert s[\"command\"][3].endswith(\"/keycloak/update_realm.py\") and s[\"command\"][-1]==\"--apply\", s[\"command\"]
assert s[\"depends_on\"][\"keycloak-dev-setup\"][\"condition\"]==\"service_completed_successfully\"
assert all(v[\"read_only\"] for v in s[\"volumes\"])'"
check "CM1 scripts/e2e.sh keeps its mode for later commands" grep -qE '^  export MATURA_COMPOSE_AUTH=\$1$' scripts/e2e.sh

# the quick start (quickstart.yaml): its own project and volumes, real sign-in, and a seed nothing else can use
quickstart="$compose -f deploy/compose/quickstart.yaml"
check "Q1 the quick start's file is valid" docker compose $quickstart config -q
# a development stack's settings, which it must not take over
theirs="MATURA_COMPOSE_AUTH=dev MATURA_COMPOSE_SMTP_HOST=smtp.example.com MATURA_COMPOSE_SMTP_USER=u MATURA_COMPOSE_SMTP_PASSWORD=p"
check "Q1 it runs beside a development stack, with real sign-in, for this computer only" bash -c "env $theirs docker compose $quickstart config --format json | python3 -I -c '
import json,sys; d=json.load(sys.stdin); s=d[\"services\"]; env=s[\"maturad\"][\"environment\"]
assert d[\"name\"]==\"matura-quickstart\", d[\"name\"]
assert (env[\"MATURA_ENV\"],env[\"MATURA_AUTH\"],s[\"sign-in-mode-check\"][\"environment\"][\"CHOSEN\"])==(\"development\",\"oidc\",\"oidc\"), env
assert env[\"MATURA_PUBLIC_URL\"].startswith(\"http://localhost:\") and all(v[\"read_only\"] for v in s[\"maturad\"][\"volumes\"])
assert env[\"MATURA_SMTP_ADDR\"]==\"mailpit:1025\" and \"smtp.example.com\" not in json.dumps(d)
ports=[p for v in s.values() for p in v.get(\"ports\",[])]
assert ports and all(p.get(\"host_ip\") in (\"127.0.0.1\",\"::1\") for p in ports), ports'"
check "Q1 up --wait knows every service that ends by itself" bash -c "docker compose $quickstart config --format json | python3 -I -c '
import json,sys; s=json.load(sys.stdin)[\"services\"]
waited={d for v in s.values() for d,c in v.get(\"depends_on\",{}).items() if c[\"condition\"]==\"service_completed_successfully\"}
assert waited=={\"sign-in-mode-check\",\"openfga-migrate\",\"keycloak-dev-setup\",\"keycloak-realm-update\"}, waited'"
volumes() { docker compose $compose --profile '*' "$@" config --format json | python3 -I -c '
import json,sys; print("\n".join(sorted(v["name"] for v in json.load(sys.stdin)["volumes"].values())))'; }
if stack=$(volumes -p matura) && own=$(volumes -p matura -f deploy/compose/quickstart.yaml) && [ -n "$stack" ] &&
  [ "$(wc -l <<<"$stack")" = "$(wc -l <<<"$own")" ] && [ -z "$(comm -12 <(echo "$stack") <(echo "$own"))" ]
then pass "Q1 it shares no volume with a development stack, even under its project name"
else fail "Q1 it shares no volume with a development stack, even under its project name: ${stack:-} | ${own:-}"; fi
check "Q1 make starts and deletes the project matura-quickstart only" bash -c "
  for t in quickstart quickstart-down; do make -n \$t | grep -F 'docker compose --env-file /dev/null -p matura-quickstart ' || exit 1; done"
check "Q2 the seed is no setting of the chart or of the development stack" bash -c "! grep -rn 'DEV_SEED\|quickstart' $chart deploy/compose/compose.yaml Dockerfile"

echo "# single server"
prod=deploy/compose/compose.prod.yaml
sample=$(mktemp -d); : >"$sample/maturad.env"
# every value the file insists on, made up; MATURA_HOME and MATURA_IMAGE_TAG come from scripts/matura-compose
{ sed -n 's/#.*//; s/\${\([A-Z_]*\):?/\n\1\n/gp' $prod | grep -E '^[A-Z_]+$' | sort -u | grep -vE '^MATURA_(HOME|IMAGE_TAG|SUBNET_PREFIX)$' | sed 's/$/=sample/'
  echo MATURA_SUBNET_PREFIX=172.30.250; } >"$sample/prod.env"
single() { MATURA_HOME=$sample MATURA_IMAGE_TAG=0123456789ab docker compose --env-file "${settings:-$sample/prod.env}" -f $prod --profile '*' "$@"; }
if out=$(single config --format json 2>&1); then pass "O1 the production file is valid"; else fail "O1 the production file is valid: $(tail -n1 <<<"$out")"; fi
# prod <what> <python over s, the services, and d, the document>
prod() { if err=$(python3 -I -c "import json,sys; d=json.loads(sys.stdin.read()); s=d['services']
$2" <<<"$out" 2>&1); then pass "$1"; else fail "$1: $(tail -n1 <<<"$err")"; fi; }
prod "O1 only the proxy publishes ports, 80 and 443" "
ports={n:sorted(p['published'] for p in v['ports']) for n,v in s.items() if v.get('ports')}; assert ports=={'caddy':['443','80']}, ports"
prod "O1 nothing of a development stack is in it" "
import re; t=json.dumps(d); assert not re.search('start-dev|mailpit|DEV_SEED|\"development\"|MATURA_OPERATOR_SECOND_FACTOR|localhost:60', t), t
assert s['maturad']['environment']['MATURA_ENV']==s['keycloak']['environment']['MATURA_ENV']=='production' and s['maturad']['environment']['MATURA_AUTH']=='oidc'
assert set(s)=={'postgres','keycloak','keycloak-realm-update','migrate','maturad','openfga-migrate','openfga','caddy'}, set(s)"
prod "O1 every service has a memory limit, together under 3 GB" "
m={n:int(v['mem_limit']) for n,v in s.items()}; assert sum(m[n] for n in ('postgres','keycloak','maturad','openfga','caddy')) < 3<<30, m"
prod "O1 long-running services start again, the others do not" "
once={'keycloak-realm-update','migrate','openfga-migrate'}
assert all(v['restart']==('no' if n in once else 'unless-stopped') for n,v in s.items()), s"
prod "O1 the internal API is on a port of its own, which Keycloak uses" "
assert s['maturad']['environment']['MATURA_INTERNAL_ADDR']==':6007' and s['keycloak']['environment']['MATURA_URL']=='http://maturad:6007'"
prod "O1 the server does not hold the owner role of its database" "
assert 'MATURA_MIGRATE_DATABASE_URL' not in s['maturad']['environment'] and 'matura_owner' in s['migrate']['environment']['MATURA_MIGRATE_DATABASE_URL']"
prod "O1 the proxy's address is trusted and given to no other container" "
import ipaddress as i; p=s['caddy']['networks']['default']['ipv4_address']; c=d['networks']['default']['ipam']['config'][0]
assert p==s['maturad']['environment']['MATURA_TRUSTED_PROXIES']==s['keycloak']['environment']['KC_PROXY_TRUSTED_ADDRESSES'], p
assert i.ip_address(p) in i.ip_network(c['subnet']) and i.ip_address(p) not in i.ip_network(c['ip_range']), c"
prod "E6 the region reaches maturad, and is empty unless given" "
assert s['maturad']['environment']['MATURA_REGION']=='', s['maturad']['environment']"
prod "E10 maturad and the realm update get the same languages, English unless given" "
assert s['maturad']['environment']['MATURA_LANGUAGES']=='en' and '--languages \"en\"' in ' '.join(s['keycloak-realm-update']['command']), s['keycloak-realm-update']"
prod "O1 its own images are never looked for in a registry" "
assert all(s[n]['pull_policy']=='never' for n in ('maturad','migrate','keycloak'))"
prod "O1 everything carries the installation's mark" "
assert all(v['labels'].get('dev.matura.installation') for v in [*s.values(), *d['volumes'].values(), *d['networks'].values()])"
if stack=$(volumes -p matura) && own=$(single -p matura config --format json | python3 -I -c '
import json,sys; print("\n".join(sorted(v["name"] for v in json.load(sys.stdin)["volumes"].values())))') && [ -n "$own" ] && [ -z "$(comm -12 <(echo "$stack") <(echo "$own"))" ]
then pass "O1 it shares no volume with a development stack, even under its project name"
else fail "O1 it shares no volume with a development stack, even under its project name: ${own:-}"; fi
for name in $(sed -n 's/=sample$//p' "$sample/prod.env"); do
  grep -v "^$name=" "$sample/prod.env" >"$sample/less.env"
  settings=$sample/less.env; if single config -q 2>/dev/null; then fail "O1 it starts without $name"; fi; unset settings
done
rm -rf "$sample"
check "O1 the file itself holds no password" bash -c "! grep -nE '(PASSWORD|TOKEN|SECRET|KEK|KEYS)(_[A-Z]+)?: +[^\$*&]' $prod"
check "O1 no command of the script deletes a volume" bash -c "! grep -nE 'volume (rm|prune)|--volumes|down +-v|system prune' scripts/matura-compose"
if out=$(scripts/ci/matura-compose-test.sh 2>&1); then pass "O2 scripts/matura-compose, with a stand-in for Docker ($(grep -c '^ok' <<<"$out") checks)"
else fail "O2 scripts/matura-compose, with a stand-in for Docker"; grep -A 25 '^FAIL' <<<"$out"; fi

check "O3 a development realm is made a production installation's own" python3 -I deploy/test_adopt_realm.py keycloak/adopt_realm.py

echo "# images"
check "C5 every base and third-party image is pinned by digest" bash -c "! {
  grep -hE '^FROM ' Dockerfile keycloak/Dockerfile; grep -hE '^ +image: ' deploy/compose/compose.yaml deploy/compose/compose.prod.yaml | grep -vE 'COMPOSE_PROJECT_NAME|image: \*';
  helm template matura $chart ${base[*]} --set openfga.enabled=true --set openfga.datastore.existingSecret=x --set openfga.presharedKeySecret=openfga-key |
    grep -E 'image: .*(openfga|python)'; } | grep -vE '@sha256:[0-9a-f]{64}'"

if [ "${1:-}" = --live ]; then
  echo "# keycloak image (live)"
  img=matura-deploytest-keycloak${DEPLOYTEST_SUFFIX:-}:check name=matura-deploytest-realm${DEPLOYTEST_SUFFIX:-}
  check "image builds" docker build -q -f keycloak/Dockerfile -t $img .
  env=(-e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin -e MATURA_INTERNAL_TOKEN=$long)
  # refused <what> <message> <docker args…>: the container must stop before importing anything
  refused() {
    local what=$1 want=$2 out; shift 2
    docker rm -f $name >/dev/null 2>&1
    if out=$(timeout 60 docker run --rm --memory 1g --name $name "${env[@]}" "$@" 2>&1); then fail "$what: started"
    elif grep -qF -- "$want" <<<"$out"; then pass "$what"; else fail "$what: $(tail -n1 <<<"$out")"; fi
    docker rm -f $name >/dev/null 2>&1
  }
  refused "KC2 a start without the internal token is refused" MATURA_INTERNAL_TOKEN -e MATURA_INTERNAL_TOKEN= $img start-dev
  refused "S11 import without the secret is refused" MATURA_KEYCLOAK_CLIENT_SECRET $img start-dev --import-realm
  refused "S11 import with an empty secret is refused" MATURA_KEYCLOAK_CLIENT_SECRET \
    -e MATURA_KEYCLOAK_CLIENT_SECRET= $img start-dev --import-realm
  refused "S11 production refuses the published development secret" "development secret" \
    -e MATURA_KEYCLOAK_CLIENT_SECRET=matura-admin-development-secret-0001 $img start --import-realm
  refused "SMTP a password the import cannot take is refused" MATURA_KEYCLOAK_SMTP_PASSWORD \
    -e MATURA_KEYCLOAK_CLIENT_SECRET=$long -e MATURA_PUBLIC_URL=https://id.example.com \
    -e 'MATURA_KEYCLOAK_SMTP_PASSWORD=with"quote' $img start-dev --import-realm

  docker rm -f $name >/dev/null 2>&1
  docker create --name $name --memory 1536m "${env[@]}" -e MATURA_KEYCLOAK_CLIENT_SECRET=$long \
    -e MATURA_PUBLIC_URL=https://id.example.com \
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
  # and the previous release's realm, as an installation made then still has it
  sed '0,/"realm": "matura"/s//"realm": "old"/' deploy/testdata/realm-1.0.json > "$tmp/old-realm.json"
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
  live "KC2 no client of the realm takes a password, Keycloak's admin-cli included" "
import json,sys; c={x['clientId']:x for x in json.loads(sys.argv[1])}
assert 'admin-cli' in c and not [n for n,x in c.items() if x.get('directAccessGrantsEnabled') and not x.get('bearerOnly')], c"
  live "S13 the portal's redirect URIs follow the public URL" "
import json,sys; c={x['clientId']:x for x in json.loads(sys.argv[1])}
assert sorted(c['matura-console']['redirectUris'])==['https://id.example.com/agents/consent','https://id.example.com/invitations/accept','https://id.example.com/portal/*']
assert c['matura-console']['attributes']['post.logout.redirect.uris']=='https://id.example.com/portal/*'
assert 'agentcanvas' not in c"
  check "S13 a portal sign-in request on the public URL is accepted" bash -c "docker exec $name bash -c 'exec 3<>/dev/tcp/127.0.0.1/8080; printf \"GET /realms/matura/protocol/openid-connect/auth?client_id=matura-console&response_type=code&scope=openid&code_challenge_method=S256&code_challenge=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU&redirect_uri=https%%3A%%2F%%2Fid.example.com%%2Fportal%%2Fcallback HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n\" >&3; head -n1 <&3' | grep -q ' 200 '"
  check "S13 the agent consent page's sign-in request is accepted" bash -c "docker exec $name bash -c 'exec 3<>/dev/tcp/127.0.0.1/8080; printf \"GET /realms/matura/protocol/openid-connect/auth?client_id=matura-console&response_type=code&scope=openid&code_challenge_method=S256&code_challenge=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU&redirect_uri=https%%3A%%2F%%2Fid.example.com%%2Fagents%%2Fconsent HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n\" >&3; head -n1 <&3' | grep -q ' 200 '"
  # Keycloak takes any port of 127.0.0.1 for the redirect of matura login, and no other address
  for to in 200:http%3A%2F%2F127.0.0.1%3A49152%2Fcallback 400:http%3A%2F%2Flocalhost%3A49152%2Fcallback \
      400:https%3A%2F%2Fid.example.com%2Fcallback; do
    answer=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$(docker port $name 8080/tcp | sed -n 's/.*://p' |
      head -n1)/realms/matura/protocol/openid-connect/auth?client_id=matura-cli&response_type=code&scope=openid&code_challenge_method=S256&code_challenge=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU&redirect_uri=${to#*:}")
    check "S22 the redirect ${to#*:} of matura login answers ${to%%:*}" [ "$answer" = "${to%%:*}" ]
  done
  live "S13 the chart's realm has no social provider, Google configured or not" "
import json,sys; assert json.loads(sys.argv[3] or '[]')==[]"
  # B6: a client that fails to sign in and a change an administrator makes are both kept, the change without what it set
  docker exec $name bash -c 'exec 3<>/dev/tcp/127.0.0.1/8080
    body="grant_type=client_credentials&client_id=matura-admin&client_secret=wrong"
    printf "POST /realms/matura/protocol/openid-connect/token HTTP/1.0\r\nHost: localhost\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: %s\r\n\r\n%s" ${#body} "$body" >&3
    cat <&3' >/dev/null 2>&1
  kcadm update realms/matura -s displayName=checked >/dev/null 2>&1
  events=$(kcadm get events -r matura 2>/dev/null)
  adminevents=$(kcadm get admin-events -r matura 2>/dev/null)
  check "B6 a failed sign-in is stored" python3 -I -c '
import json,sys; assert any(e["type"]=="CLIENT_LOGIN_ERROR" and e["clientId"]=="matura-admin" for e in json.loads(sys.argv[1]))' "$events"
  check "B6 an admin change is stored, without its representation" python3 -I -c '
import json,sys; e=json.loads(sys.argv[1]); assert e and not any(x.get("representation") for x in e)' "$adminevents"
  check "B6 the imported realm keeps both kinds for 90 days" python3 -I -c '
import json,sys; r=json.loads(sys.argv[1]); assert r["eventsExpiration"]==7776000 and r["attributes"]["adminEventsExpiration"]=="7776000" and sorted(r["eventsListeners"])==["jboss-logging","matura-events"] and "LOGIN_ERROR" in r["enabledEventTypes"] and "CODE_TO_TOKEN_ERROR" in r["enabledEventTypes"], r' "$(kcadm get realms/matura 2>/dev/null)"
  # B6: the command the guide gives for a realm imported earlier does what it says
  update=$(sed -n '/^### Sign-in events in an existing realm/,/^## /{/^```sh$/,/^```$/{//!p}}' docs/guide/kubernetes.md)
  kcadm update realms/dropin -s eventsEnabled=false -s adminEventsEnabled=false -s 'enabledEventTypes=[]' \
    -s attributes.adminEventsExpiration=60 >/dev/null 2>&1
  update=${update//'./kcadm.sh'/\/opt\/keycloak\/bin\/kcadm.sh}
  update=${update//'realms/matura $C'/realms\/dropin --config \/tmp\/kcadm.config}
  docker exec $name bash -c "$update" >/dev/null 2>&1
  check "B6 the guide's command turns events on in an existing realm" python3 -I -c '
import json,sys; r,w=json.loads(sys.argv[1]),json.load(open(sys.argv[2]))
for k in ("eventsEnabled","eventsExpiration","adminEventsEnabled","adminEventsDetailsEnabled"):
    assert r[k]==w[k], (k,r[k])
for k in ("eventsListeners","enabledEventTypes"):  # Keycloak keeps them as sets
    assert sorted(r[k])==sorted(w[k]), (k,r[k])
assert r["attributes"]["adminEventsExpiration"]==w["attributes"]["adminEventsExpiration"]' \
    "$(kcadm get realms/dropin 2>/dev/null)" "$realm"
  check "the token mapper is loaded" bash -c "docker logs $name 2>&1 | grep -q 'matura-token-mapper'"
  port=$(docker port $name 8080/tcp | sed -n 's/.*://p' | head -n1)
  # U2: the previous release's realm is brought up to date, once, and then matches a fresh import flow for flow
  if KC_ADMIN_USER=admin KC_ADMIN_PASSWORD=admin python3 -I deploy/test_realm_update.py "http://127.0.0.1:$port" \
    old dropin keycloak/update_realm.py; then pass "U2 keycloak/update_realm.py updates the previous release's realm"
  else fail "U2 keycloak/update_realm.py updates the previous release's realm"; fi
  # a Google provider, as maturad makes it from its settings: the broker's path must reach Keycloak through the ingress
  kcadm create identity-provider/instances -r matura -s alias=google -s providerId=google -s enabled=true \
    -s config.clientId=made-up -s config.clientSecret=made-up >/dev/null 2>&1
  render "${pub[@]}" --show-only templates/ingress.yaml > "$tmp/ingress.yaml" 2>/dev/null
  if python3 -I deploy/test_ingress.py "$tmp/ingress.yaml" matura "http://127.0.0.1:$port"; then
    pass "KC1 sign-in works through the published paths, and disguised paths do not reach the master realm"
  else fail "KC1 the published paths against Keycloak"; fi
  [ $failed -eq 0 ] || docker logs $name 2>&1 | grep -E 'ERROR' | head
  docker rm -f $name >/dev/null

  [ -n "${DEPLOYTEST_SKIP_MAIL:-}" ] || . deploy/test-mail.sh
fi

[ $failed -eq 0 ] && echo "all checks passed" || echo "some checks failed"
exit $failed
