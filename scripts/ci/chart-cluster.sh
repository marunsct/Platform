#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Installs and upgrades the Helm chart on a small real cluster (kind) and holds the Job that updates the realm to what
# docs/guide/kubernetes.md says of it, "Updating an existing realm" (the CI job chart-cluster): it runs after an install; after
# an upgrade it waits for the new Keycloak pod, adds what the realm lacks, and changes nothing the next time; with a wrong
# administrator the release fails while the pods serve; it also updates a realm the chart does not import.
# It makes the cluster matura-ci and deletes it. Needs docker, kind, kubectl, helm and python3.
#
#   scripts/ci/chart-cluster.sh
#
# The node image is the one that kind itself pins by digest; MATURA_CI_KIND_NODE=kindest/node:<version>@sha256:<digest>
# names another. When a step fails, the end of the output has the pods, their events and every log. The whole takes
# at most MATURA_CI_CLUSTER_MINUTES (18).
set -euo pipefail
cd "$(dirname "$0")/../.."
cluster=matura-ci chart=deploy/helm/matura job=matura-realm-update
for tool in docker kind kubectl helm python3; do command -v "$tool" >/dev/null || { echo "$tool is not installed" >&2; exit 2; }; done
if grep -qx "$cluster" <<<"$(kind get clusters 2>/dev/null)"; then echo "a kind cluster $cluster exists: nothing was done" >&2; exit 2; fi
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
limit=$((${MATURA_CI_CLUSTER_MINUTES:-18} * 60)) step="before the first step"
summary=${GITHUB_STEP_SUMMARY:-/dev/null}

step() { step=$1; printf '\n######## %s   (after %s min %s s)\n' "$1" $((SECONDS / 60)) $((SECONDS % 60)); }
fail() { echo "FAILED: $*" >&2; exit 1; }
ok() { echo "ok    $*"; }
within() { # within <seconds>: that long, or what is left of the whole
  local left=$((limit - SECONDS))
  [ "$left" -gt 10 ] || fail "out of time" # only ends a subshell: the command it is for then fails for want of a time
  echo "$((left < $1 ? left : $1))s"
}
look() { # everything needed to find a cause; the Secrets' values are in none of it
  local pod
  printf '\n======== nodes, releases, workloads\n'
  kubectl get nodes -o wide; helm history matura; helm status matura
  kubectl get pods,jobs,deployments,services,endpointslices,networkpolicies -A -o wide
  printf '\n======== events\n'; kubectl get events -A --sort-by=.lastTimestamp | tail -n 80
  printf '\n======== the Job\n'; kubectl describe job "$job"
  for pod in $(kubectl get pods -o name --sort-by=.metadata.creationTimestamp); do
    printf '\n======== %s\n' "$pod"; kubectl describe "$pod" | sed -n '/^Status:/p;/^Init Containers:/,$p' | cut -c1-300
    printf -- '-------- its log\n'; kubectl logs "$pod" --all-containers --prefix --tail=80 2>&1 | cut -c1-600
    printf -- '-------- the log before its last restart, if any\n'
    kubectl logs "$pod" --all-containers --prefix --tail=40 --previous 2>/dev/null | cut -c1-600
  done
  printf '\n======== this machine\n'; df -h / | tail -n 1; free -m | sed -n 2p; docker ps -a
}
finish() {
  local status=$?
  trap - EXIT INT TERM
  set +e
  if [ "$status" != 0 ]; then
    printf '\n######## FAILED in the step: %s (status %s)\n' "$step" "$status"
    echo "Chart on a cluster: failed in the step **$step**" >>"$summary"
    look 2>&1
    printf '\n######## that was: %s\n' "$step"
  fi
  # shellcheck disable=SC2046 # one word for each
  kill $(jobs -p) 2>/dev/null
  kind delete cluster --name "$cluster" >/dev/null 2>&1
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT TERM

release() { # release <install|upgrade> <helm args…>: settings and the arguments of earlier steps come first
  local verb=$1 time; shift
  time=$(within 420)
  helm "$verb" matura "$chart" -f "$work/values.yaml" "${settings[@]}" --timeout "$time" "$@" 2>&1 |
    grep -v 'found symbolic link in path' | tee "$work/helm.txt"
}
settle() { # until the new pods have replaced the old ones
  local name time
  for name in matura matura-keycloak; do time=$(within 300); kubectl rollout status "deployment/$name" --timeout "$time"; done
}
# the log of the Job that is there now; the pods of the Job it replaced may still be on their way out
joblog() {
  local uid; uid=$(kubectl get job "$job" -o 'jsonpath={.metadata.uid}')
  kubectl logs -l "batch.kubernetes.io/controller-uid=$uid" -c realm-update --prefix --tail=-1 >"$work/job.txt"
  cat "$work/job.txt"
}
succeeded() { [ "$(kubectl get job "$job" -o 'jsonpath={.status.succeeded}')" = 1 ] || fail "the Job did not succeed"; joblog; }
says() { grep -qF -- "$1" "$work/job.txt" || fail "the Job did not say: $1"; ok "the Job says: $1"; }
silent() { ! grep -qE 'changing:|done:' "$work/job.txt" || fail "the Job changed something"; ok "the Job changed nothing"; }
deployed() { # deployed <status>: of the release, as helm has it
  local is; is=$(helm status matura -o json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["info"]["status"])')
  [ "$is" = "$1" ] || fail "the release is $is, not $1"; ok "helm calls the release $is"
}
tools() { kubectl exec -i ci-tools -- "$@"; }
realm() { # realm <python>: with k, the admin API of the realm, and u, the update script's functions
  tools python3 -I -B -c '
import json, sys, urllib.request
sys.path.insert(0, "/keycloak")
import update_realm as u
URL = "http://matura-keycloak:6002"
k = u.Keycloak(URL, "matura", u.admin_token(URL))
exec(sys.argv[1])' "$1"
}
outdate() { # as a realm that an earlier version imported: no client of matura login, and Keycloak's own theme
  realm 'k.call("DELETE", "/clients/" + u.client(k, "matura-cli")["id"])
k.call("PUT", "", {"realm": "matura", "loginTheme": "keycloak"})'
  local status=0; updated || status=$?
  [ "$status" = 9 ] || fail "the realm should lack something now (status $status)"
  ok "the realm lacks what an earlier version did not have"
}
updated() { realm 'sys.exit(0 if u.client(k, "matura-cli") and u.login_theme(k) == "current" else 9)'; }
snapshot() { # the realm, its clients and its flows, in one order
  realm '
def order(v):
    if isinstance(v, dict): return {a: order(b) for a, b in sorted(v.items())}
    return sorted(map(order, v), key=str) if isinstance(v, list) else v
flows = k.call("GET", "/authentication/flows")
print(json.dumps(order({"realm": k.call("GET", ""), "clients": k.call("GET", "/clients"),
                        "steps": {f["alias"]: k.executions(f["alias"]) for f in flows}}), indent=1))'
}
serves() {
  tools python3 -I -c '
import sys, urllib.request
for url in sys.argv[1:]:
    with urllib.request.urlopen(url, timeout=10) as res: print("ok   ", res.status, url)
' http://matura:6001/healthz/ready http://matura-keycloak:6002/realms/matura/.well-known/openid-configuration ||
    fail "maturad or Keycloak does not answer"
}

# without provenance: kind loads an image of one platform, not an index
build() { docker build --provenance=false --progress=plain "$@"; }
built() { # built <process> <log>
  wait "$1" || { tail -n 60 "$2"; fail "an image does not build: $2"; }
}

step "the images begin to build, and the cluster starts meanwhile"
build -t matura-ci/maturad:one . >"$work/maturad.log" 2>&1 & maturad=$!
build -f keycloak/Dockerfile -t matura-ci/keycloak:one . >"$work/keycloak.log" 2>&1 & keycloak=$!
kind version; helm version --short
time=$(within 180)
kind create cluster --name "$cluster" --wait "$time" ${MATURA_CI_KIND_NODE:+--image "$MATURA_CI_KIND_NODE"}
kubectl version
node=$(docker inspect -f '{{.Config.Image}}' "$cluster-control-plane")
echo "node image: $node" | tee -a "$summary"
docker image inspect -f '{{range .RepoDigests}}node digest: {{.}}{{"\n"}}{{end}}' "$(docker inspect -f '{{.Image}}' "$cluster-control-plane")" || true

step "PostgreSQL, the Secrets, and a pod to look at Keycloak from"
image() { sed -n "s#^ *image: \($1:[^ ]*\).*#\1#p" deploy/compose/compose.yaml | head -n1; }
postgres=$(image postgres) python=$(image python)
[ -n "$postgres" ] && [ -n "$python" ] || fail "no image of postgres or python in deploy/compose/compose.yaml"
owner=$(openssl rand -hex 16) app=$(openssl rand -hex 16) kc=$(openssl rand -hex 16)
kubectl create secret generic ci-postgres --from-literal=POSTGRES_PASSWORD="$(openssl rand -hex 16)" \
  --from-literal=MATURA_DB_OWNER_PASSWORD="$owner" --from-literal=MATURA_DB_APP_PASSWORD="$app" \
  --from-literal=KEYCLOAK_DB_PASSWORD="$kc" --from-literal=OPENFGA_DB_PASSWORD="$(openssl rand -hex 16)"
kubectl create secret generic matura-db --from-literal=url="postgres://matura_app:$app@ci-postgres:5432/matura?sslmode=disable" \
  --from-literal=migrateUrl="postgres://matura_owner:$owner@ci-postgres:5432/matura?sslmode=disable"
kubectl create secret generic matura-secrets --from-literal=kek="$(openssl rand -base64 32)" \
  --from-literal=internalToken="$(openssl rand -hex 32)" --from-literal=keycloakClientSecret="$(openssl rand -hex 32)"
kubectl create secret generic keycloak-db --from-literal=url=jdbc:postgresql://ci-postgres:5432/keycloak \
  --from-literal=username=keycloak --from-literal=password="$kc"
kubectl create secret generic keycloak-admin --from-literal=username=admin --from-literal=password="$(openssl rand -hex 16)"
kubectl create secret generic keycloak-nobody --from-literal=username=nobody --from-literal=password="$(openssl rand -hex 16)"
kubectl create configmap ci-postgres --from-file=deploy/compose/init-db.prod.sh
kubectl create configmap ci-keycloak --from-file=keycloak/update_realm.py --from-file=keycloak/require_operator_second_factor.py
kubectl create -f - <<YAML
apiVersion: v1
kind: Pod
metadata: { name: ci-postgres, labels: { app: ci-postgres } }
spec:
  automountServiceAccountToken: false
  containers:
    - name: postgres
      image: "$postgres"
      args: ["-c", "max_connections=300"]
      envFrom: [{ secretRef: { name: ci-postgres } }]
      readinessProbe:                   # over TCP: while the roles are made the server answers on its socket only
        exec: { command: ["pg_isready", "-h", "127.0.0.1", "-U", "postgres"] }
        periodSeconds: 2
      resources: { requests: { cpu: 100m, memory: 256Mi } }
      volumeMounts: [{ name: init, mountPath: /docker-entrypoint-initdb.d }]
  volumes:
    - name: init
      configMap: { name: ci-postgres, defaultMode: 0755 }
---
apiVersion: v1
kind: Service
metadata: { name: ci-postgres }
spec:
  selector: { app: ci-postgres }
  ports: [{ port: 5432 }]
---
apiVersion: v1
kind: Pod
metadata: { name: ci-tools, labels: { app: ci-tools } }
spec:
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 1
  containers:
    - name: tools
      image: "$python"
      command: ["sleep", "86400"]
      env:
        - { name: KC_ADMIN_USER, valueFrom: { secretKeyRef: { name: keycloak-admin, key: username } } }
        - { name: KC_ADMIN_PASSWORD, valueFrom: { secretKeyRef: { name: keycloak-admin, key: password } } }
      volumeMounts: [{ name: keycloak, mountPath: /keycloak }]
  volumes:
    - name: keycloak
      configMap: { name: ci-keycloak }
YAML
time=$(within 180); kubectl wait --for=condition=Ready pod/ci-postgres pod/ci-tools --timeout "$time"

step "the images"
built "$maturad" "$work/maturad.log"; built "$keycloak" "$work/keycloak.log"
printf 'FROM matura-ci/keycloak:one\nLABEL ci=two\n' | build -t matura-ci/keycloak:two - >"$work/two.log" 2>&1 || { cat "$work/two.log"; fail "the second Keycloak image"; }
kind load docker-image --name "$cluster" matura-ci/maturad:one matura-ci/keycloak:one matura-ci/keycloak:two
cat >"$work/values.yaml" <<'YAML'
publicURL: https://id.matura.test
image: { repository: matura-ci/maturad, tag: one }
replicaCount: 1
database: { existingSecret: matura-db }
secrets: { existingSecret: matura-secrets }
keycloak:
  hostname: https://login.matura.test
  image: { repository: matura-ci/keycloak, tag: one }
  replicaCount: 1
  database: { existingSecret: keycloak-db }
  adminSecret: keycloak-admin
  resources: { requests: { cpu: 250m, memory: 768Mi }, limits: { memory: 2Gi } }
YAML
settings=()

step "helm install: the realm it imports lacks nothing"
release install
succeeded; says "The realm matura is up to date."; silent
settle; serves; deployed deployed

step "helm upgrade to another Keycloak image, with a realm that lacks something"
outdate
settings=(--set keycloak.image.tag=two)
release upgrade
succeeded; says 'done: the client "matura-cli"'; says 'done: the sign-in theme "matura"'
settle; updated || fail "the realm still lacks something"; ok "the realm has both"
kubectl get pods -o json >"$work/pods.json"
kubectl get service matura-keycloak-update -o json >"$work/service.json"
python3 -I - "$work/pods.json" "$work/service.json" "$(kubectl get job "$job" -o 'jsonpath={.metadata.uid}')" <<'PY'
import json, sys
pods, service = json.load(open(sys.argv[1]))["items"], json.load(open(sys.argv[2]))
selector = service["spec"]["selector"].items()
image = lambda p: p["spec"]["containers"][0]["image"]
found = [p for p in pods if selector <= p["metadata"]["labels"].items()]
assert found and all(image(p).endswith("keycloak:two") for p in found), f"the Job's Service finds {[image(p) for p in found]}"
new = min(p["status"]["containerStatuses"][0]["state"]["running"]["startedAt"] for p in found)
runs = [p for p in pods if any(o["uid"] == sys.argv[3] for o in p["metadata"].get("ownerReferences", []))]
assert runs, "the Job has no pod"
print(f"      tries of the Job: {len(runs)}")
for run in runs:
    state = run["status"]["containerStatuses"][0]["state"]
    ran = (state.get("terminated") or state["running"])["startedAt"]
    print(f'      the Job\'s pod was made {run["metadata"]["creationTimestamp"]}, the new Keycloak started {new}, the script {ran}')
    assert ran > new, "the script ran before the new Keycloak pod did"
PY
ok "the Job waited for the new pod and called no other"
deployed deployed

step "the same again, with the traffic limited: nothing changes"
settings+=(--set 'networkPolicy.ingressFrom[0].podSelector.matchLabels.app=ci-tools' --set networkPolicy.egress.enabled=true
  --set 'networkPolicy.egress.maturadTo[0].podSelector.matchLabels.app=ci-postgres'
  --set 'networkPolicy.egress.keycloakTo[0].podSelector.matchLabels.app=ci-postgres')
snapshot >"$work/before.json"
release upgrade
succeeded; says "The realm matura is up to date."; silent
snapshot >"$work/after.json"
diff "$work/before.json" "$work/after.json" || fail "the realm changed"
ok "the realm, its clients and its flows are as before"
settle; serves; deployed deployed

step "a wrong administrator: the release fails, the new pods serve"
if release upgrade --set keycloak.realmUpdate.adminSecret=keycloak-nobody --set-string maturad.podAnnotations.ci=four; then
  fail "helm upgrade succeeded"
fi
joblog; says 'could not sign in as the administrator: 400 {"error":"invalid_grant"'
deployed failed
settle; serves
[ "$(kubectl get deployment matura -o 'jsonpath={.spec.template.metadata.annotations.ci}')" = four ] || fail "the pods are not the new ones"
ok "the pods of the failed release serve"

step "a realm the chart does not import, after a failed release"
outdate
release upgrade --set keycloak.importRealm=false
succeeded; says 'done: the client "matura-cli"'
settle; updated || fail "the realm still lacks something"
! kubectl get deployment matura-keycloak -o 'jsonpath={.spec.template.spec.containers[0].args}' | grep -- --import-realm || fail "Keycloak imports the realm"
serves; deployed deployed

printf 'all steps passed in %s min %s s\n' $((SECONDS / 60)) $((SECONDS % 60)) | tee -a "$summary"
