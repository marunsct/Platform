#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Checks the chart's alert rules and dashboard (needs helm, python3 and docker):
#   - promtool accepts the rendered rules and every dashboard query,
#   - each alert fires on the series in alerts.test.yaml and stays quiet on healthy ones,
#   - every matura_* metric they name is one maturad serves (internal/metrics),
#   - every alert has a runbook in docs/guide/alerts.md.
# promtool runs in a container: the image below, or, with PROMTOOL=<path of a linux promtool binary>, that binary.
set -uo pipefail
cd "$(dirname "$0")/../../../.."
chart=deploy/helm/matura
image=${PROMETHEUS_IMAGE:-prom/prometheus:v3.5.0}
tmp=$(mktemp -d "$PWD/deploy/.alerts.XXXXXX"); trap 'rm -rf "$tmp"' EXIT
failed=0
check() { local what=$1; shift; if out=$("$@" 2>&1); then echo "ok    $what"; else echo "FAIL  $what"; echo "$out"; failed=1; fi; }
promtool() {
  if [ -n "${PROMTOOL:-}" ]; then
    docker run --rm --network none -v "$tmp:/w:ro" -v "$(realpath "$PROMTOOL"):/usr/local/bin/promtool:ro" -w /w \
      debian:12-slim promtool "$@"
  else
    docker run --rm --network none -v "$tmp:/w:ro" -w /w --entrypoint promtool "$image" "$@"
  fi
}

render() { helm template matura "$chart" -f "$chart/ci/values.yaml" --namespace test-ns "$@" 2>/dev/null; }
check "no rules or dashboard unless enabled" bash -c \
  "! helm template matura $chart -f $chart/ci/values.yaml 2>/dev/null | grep -qE 'kind: PrometheusRule|-dashboard$'"
render --set metrics.prometheusRule.enabled=true -s templates/prometheusrule.yaml |
  awk '/^spec:/{on=1;next} on{sub(/^  /,""); print}' > "$tmp/rules.yaml"
cp "$chart/ci/alerts.test.yaml" "$chart/ci/keycloak-alerts.test.yaml" "$tmp/"
# Keycloak's rules, which are rendered only with its metrics on, are tested by themselves: with no series of
# Keycloak's, MaturaKeycloakDown would fire beside every case of maturad's
{ echo "groups:"; render --set metrics.prometheusRule.enabled=true --set keycloak.metrics.serviceMonitor.enabled=true \
  -s templates/prometheusrule.yaml | awk '/^    - name: matura-keycloak$/{on=1} on{sub(/^  /,""); print}'; } \
  > "$tmp/keycloak-rules.yaml"
# the dashboard's queries as recording rules, with its variables filled in, so promtool parses them
python3 -I - "$chart/files/grafana-dashboard.json" > "$tmp/dashboard-rules.yaml" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
print("groups:\n  - name: dashboard\n    rules:")
n = 0
for p in d["panels"]:
    for t in p["targets"]:
        e = t["expr"].replace("$__rate_interval", "5m").replace("$namespace", "ns").replace("$job", "matura")
        print(f"      - record: dashboard:query{n}\n        expr: {json.dumps(e)}")
        n += 1
PY
chmod 755 "$tmp"; chmod 644 "$tmp"/*
check "promtool check rules" promtool check rules rules.yaml
check "promtool parses the dashboard's queries" promtool check rules dashboard-rules.yaml
check "promtool test rules" promtool test rules alerts.test.yaml
check "promtool check Keycloak's rules" promtool check rules keycloak-rules.yaml
check "promtool test Keycloak's rules" promtool test rules keycloak-alerts.test.yaml
check "no Keycloak rules without its metrics" bash -c '! grep -q MaturaKeycloak "$1"' _ "$tmp/rules.yaml"

check "every metric named exists in internal/metrics" bash -c '
  known=$(find internal/metrics -name "*.go" ! -name "*_test.go" -exec grep -ohE "matura_[a-z0-9_]+" {} + | sort -u)
  for m in $(grep -ohE "matura_[a-z0-9_]+" "$1" "$2" | sort -u); do
    base=${m%_bucket}; grep -qx "$base" <<<"$known" || { echo "unknown metric $m"; exit 1; }
  done' _ "$tmp/rules.yaml" "$chart/files/grafana-dashboard.json"
check "every alert has a runbook" bash -c '
  for a in $(grep -ohE "alert: [A-Za-z]+" "$@" | cut -d" " -f2); do
    grep -qx "## $a" docs/guide/alerts.md || { echo "no runbook for $a"; exit 1; }
  done' _ "$tmp/rules.yaml" "$tmp/keycloak-rules.yaml"

[ $failed -eq 0 ] && echo "all checks passed" || echo "some checks failed"
exit $failed
