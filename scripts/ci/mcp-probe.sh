#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# What Keycloak does for outside MCP clients (programs nobody registered by hand): scripts/ci/mcp_probe.py asks the
# given image, first as it is and then with the matching features it has switched on, and prints every answer. Needs a
# Linux host with docker, sudo, openssl and python3; javap for more. Keycloak runs on a network without a way out, and
# the probe inside that network, where it also serves private, loopback and link-local addresses: nothing of the
# machine's own is asked.
#
#   scripts/ci/mcp-probe.sh <keycloak image>
#
# Exit status 1 when a question got no answer; what Keycloak answers never fails it.
set -euo pipefail
cd "$(dirname "$0")/../.."
image="${1:?usage: mcp-probe.sh <keycloak image>}"
name=matura-mcp-probe
port=8085 maturad_port=18007
work="$(mktemp -d)"
trap 'docker rm -f -v "$name" >/dev/null 2>&1; docker network rm "$name" >/dev/null 2>&1; rm -rf "$work"' EXIT

# an authority of its own for the documents' addresses, which Keycloak is told to trust
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=probe authority" -keyout "$work/ca.key" -out "$work/ca.pem" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=client.probe.test" -keyout "$work/tls.key" -out "$work/tls.csr" 2>/dev/null
printf 'subjectAltName=DNS:*.probe.test,DNS:localhost,IP:127.0.0.1,IP:10.99.0.10,IP:169.254.169.254\n' >"$work/ext"
openssl x509 -req -in "$work/tls.csr" -CA "$work/ca.pem" -CAkey "$work/ca.key" -CAcreateserial -days 2 \
    -extfile "$work/ext" -out "$work/tls.pem" 2>/dev/null
chmod 644 "$work/ca.pem"
docker network create --internal "$name" >/dev/null

inside() { sudo nsenter -t "$(docker inspect -f '{{.State.Pid}}' "$name")" -n -- "$@"; }

# start <log file> [option of start-dev…]: Keycloak with the realm imported; 1 when it does not come up
start() {
    local log=$1 host hosts=() address
    shift
    for host in client.probe.test:203.0.113.10 other.probe.test:203.0.113.10 private.probe.test:10.99.0.10 \
        loopback.probe.test:127.0.0.1 metadata.probe.test:169.254.169.254; do hosts+=(--add-host "$host"); done
    docker rm -f -v "$name" >/dev/null 2>&1 || true
    docker run -d --name "$name" --network "$name" "${hosts[@]}" \
        -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin \
        -e MATURA_URL="http://127.0.0.1:$maturad_port" -e MATURA_INTERNAL_TOKEN="$(openssl rand -hex 24)" \
        -e MATURA_KEYCLOAK_CLIENT_SECRET="$(openssl rand -hex 24)" -e MATURA_PUBLIC_URL=http://localhost:6001 \
        -e KC_TRUSTSTORE_PATHS=/opt/keycloak/conf/probe-ca.pem \
        -e KC_LOG_LEVEL=INFO,org.keycloak.events:debug,org.keycloak.services.clientpolicy:debug \
        -v "$work/ca.pem:/opt/keycloak/conf/probe-ca.pem:ro" -v "$PWD/keycloak/realm:/opt/keycloak/data/import:ro" \
        "$image" start-dev --import-realm --http-host=127.0.0.1 --http-port="$port" "$@" >/dev/null
    (docker logs -f "$name" >"$log" 2>&1 &)
    for _ in $(seq 120); do
        if [ "$(docker inspect -f '{{.State.Running}}' "$name")" != true ]; then break; fi
        if inside curl -fsS -o /dev/null "http://127.0.0.1:$port/realms/matura" 2>/dev/null; then
            for address in 203.0.113.10 10.99.0.10 169.254.169.254; do
                inside ip addr add "$address/32" dev lo
            done
            return 0
        fi
        sleep 2
    done
    echo "Keycloak did not come up with: $*" >&2
    tail -n 25 "$log" >&2
    return 1
}

# ask <label> <log file> <answers file>
ask() {
    inside python3 -B scripts/ci/mcp_probe.py live --label "$1" --url "http://127.0.0.1:$port" --log "$2" --out "$3" \
        --realm-file keycloak/realm/matura-realm.json --cert "$work/tls.pem" --key "$work/tls.key" \
        --maturad-port "$maturad_port" || echo "the probe itself failed for: $1" >&2
    sudo chown "$(id -u)" "$3" 2>/dev/null || true
}

python3 -B scripts/ci/mcp_probe.py image --image "$image" --out "$work/1.json" || true
files=("$work/1.json")

if start "$work/shipped.log"; then
    ask "as shipped" "$work/shipped.log" "$work/2.json"
    files+=("$work/2.json")
fi

features=
[ ! -s "$work/2.json" ] || features="$(python3 -B scripts/ci/mcp_probe.py candidates "$work/2.json" || true)"
features="${MATURA_PROBE_FEATURES:-$features}"
echo "features to switch on: ${features:-none}"
if [ -n "$features" ]; then
    if start "$work/all.log" "--features=$features"; then
        ask "with --features=$features" "$work/all.log" "$work/3.json"
        files+=("$work/3.json")
    else # one of them may keep the others from starting
        n=3
        for feature in ${features//,/ }; do
            if start "$work/$n.log" "--features=$feature"; then
                ask "with --features=$feature" "$work/$n.log" "$work/$n.json"
                files+=("$work/$n.json")
            fi
            n=$((n + 1))
        done
    fi
fi

status=0
python3 -B scripts/ci/mcp_probe.py report "${files[@]}" >"$work/report.md" || status=$?
cat "$work/report.md"
cat "$work/report.md" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
exit "$status"
