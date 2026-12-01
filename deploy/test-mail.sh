# SPDX-License-Identifier: Apache-2.0
# Part of deploy/test.sh --live, which sources it: Keycloak, with the realm and the settings the chart renders, sends
# through mail catchers (Mailpit) that require a login, over STARTTLS and over TLS, and the commands the guide gives for
# an existing realm do what they say. Uses test.sh's img, long, tmp, chart, render, pass and fail.
echo "# outgoing email (live)"
net=matura-deploytest-mail${DEPLOYTEST_SUFFIX:-} kc=matura-deploytest-mail-kc${DEPLOYTEST_SUFFIX:-}
catchers=(starttls tls plain untrusted)
mail_cleanup() {
  docker rm -f -v "$kc" >/dev/null 2>&1
  local c; for c in "${catchers[@]}"; do docker rm -f -v "$net-$c" >/dev/null 2>&1; done
  docker network rm "$net" >/dev/null 2>&1
}
mail_cleanup
mailpit=$(sed -n 's/.*image: \(axllent\/mailpit:[^ ]*\).*/\1/p' deploy/compose/compose.yaml)
user=mailer password='pw-$#&{}%=!x'               # made up for this test
m=$tmp/mail; mkdir -p "$m/matura/ca" "$m/certs" "$m/import"
# two authorities: Keycloak is given the first only
for ca in ours theirs; do
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=$ca test CA" -keyout "$m/$ca.key" -out "$m/$ca.crt" 2>/dev/null
done
cert() {   # cert <file> <authority> <host name>
  openssl req -newkey rsa:2048 -nodes -subj "/CN=$3" -keyout "$m/certs/$1.key" -out "$m/$1.csr" 2>/dev/null
  openssl x509 -req -in "$m/$1.csr" -CA "$m/$2.crt" -CAkey "$m/$2.key" -CAcreateserial -days 2 \
    -extfile <(printf 'subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth\n' "$3") -out "$m/certs/$1.crt" 2>/dev/null
}
cert starttls ours starttls.mail.test
cert tls ours tls.mail.test
cert untrusted theirs untrusted.mail.test
cp "$m/ours.crt" "$m/matura/ca/ca.crt"
chmod -R a+rX "$tmp"
docker network create "$net" >/dev/null
catcher() {   # catcher <name> [more network aliases…] -- <docker args…>
  local name=$1 aliases=(--network-alias "$1.mail.test"); shift
  while [ "$1" != -- ]; do aliases+=(--network-alias "$1"); shift; done; shift
  docker create --name "$net-$name" --network "$net" "${aliases[@]}" -p 127.0.0.1::8025 \
    -e MP_SMTP_AUTH="$user:$password" "$@" "$mailpit" >/dev/null &&
    docker cp "$m/certs" "$net-$name:/certs" && docker start "$net-$name" >/dev/null
}
tlsfiles() { echo -e "MP_SMTP_TLS_CERT=/certs/$1.crt" -e "MP_SMTP_TLS_KEY=/certs/$1.key"; }
# shellcheck disable=SC2046
{ catcher starttls othername.mail.test -- -e $(tlsfiles starttls) -e MP_SMTP_REQUIRE_STARTTLS=true
  catcher tls -- -e $(tlsfiles tls) -e MP_SMTP_REQUIRE_TLS=true
  catcher plain -- -e MP_SMTP_AUTH_ALLOW_INSECURE=true
  catcher untrusted -- -e $(tlsfiles untrusted) -e MP_SMTP_REQUIRE_STARTTLS=true; }

# the realm and Keycloak's mail settings, as the chart renders them for this server
values=(--set smtp.addr=starttls.mail.test:1025 --set smtp.existingSecret=mail-login --set trustedCA.existingSecret=ca)
render "${values[@]}" --show-only templates/keycloak.yaml > "$m/keycloak.yaml"
python3 -I -c '
import sys, textwrap
doc = open(sys.argv[1]).read().split("matura-realm.json: |-\n", 1)[1].split("\n---", 1)[0]
sys.stdout.write(textwrap.dedent(doc))' "$m/keycloak.yaml" > "$m/import/matura-realm.json"
chmod -R a+rX "$tmp"
settings=()
while IFS= read -r line; do settings+=(-e "$line"); done < <(python3 -I -c '
import re, sys
doc = open(sys.argv[1]).read()
for name, value in re.findall(r"\{ name: (MATURA_KEYCLOAK_SMTP_[A-Z]+|KC_TRUSTSTORE_PATHS), value: \"?([^\" }]+)", doc):
    print(f"{name}={value}")
secret = {"user": sys.argv[2], "password": sys.argv[3]}      # what the Secret mail-login would hold
for name, key in re.findall(r"- name: (MATURA_KEYCLOAK_SMTP_[A-Z]+)\n +valueFrom: \{ secretKeyRef: \{ name: mail-login, key: (\w+)", doc):
    print(f"{name}={secret[key]}")' "$m/keycloak.yaml" "$user" "$password")
docker create --name "$kc" --network "$net" -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin \
  -e MATURA_INTERNAL_TOKEN="$long" -e MATURA_KEYCLOAK_CLIENT_SECRET="$long" -e MATURA_PUBLIC_URL=https://id.example.com \
  "${settings[@]}" "$img" start-dev --import-realm --http-host=0.0.0.0 >/dev/null
docker cp "$m/import/." "$kc:/opt/keycloak/data/import" && docker cp "$m/matura" "$kc:/etc/matura" &&
  docker start "$kc" >/dev/null
adm() { docker exec "$kc" /opt/keycloak/bin/kcadm.sh "$@" --config /tmp/kcadm.config; }
for _ in $(seq 90); do
  adm config credentials --server http://localhost:8080 --realm master --user admin --password admin >/dev/null 2>&1 && break
  docker inspect -f '{{.State.Running}}' "$kc" | grep -q true || break
  read -t 2 <> <(:)
done
uid=$(adm create users -r matura -s username=pat@example.com -s email=pat@example.com -s enabled=true -i 2>/dev/null)
# received <catcher>: how many messages for the test user it holds
received() {
  local port; port=$(docker port "$net-$1" 8025/tcp | sed -n 's/.*://p' | head -n1)
  curl -fsS -m 5 "http://127.0.0.1:$port/api/v1/search?query=to:pat@example.com" |
    python3 -I -c 'import json,sys; print(json.load(sys.stdin)["messages_count"])'
}
send() { sleep 1.1; since=$(date -u +%Y-%m-%dT%H:%M:%SZ); adm update "users/$uid/send-verify-email" -r matura -n >/dev/null 2>&1; }
sends() {     # sends <what> <catcher>
  local before after; before=$(received "$2")
  if send && after=$(received "$2") && [ "$after" = $((before + 1)) ]; then pass "$1"; else fail "$1"; fi
}
nothing() {   # nothing <what>: Keycloak reports a failure and no catcher gets anything
  local before after c
  before=$(for c in "${catchers[@]}"; do received "$c"; done)
  if send; then fail "$1: Keycloak reported success"; return; fi
  after=$(for c in "${catchers[@]}"; do received "$c"; done)
  [ "$(grep -c . <<<"$before")" = ${#catchers[@]} ] && [ "$before" = "$after" ] && pass "$1" ||
    fail "$1: a message arrived, or a catcher does not answer"
}
# because <what> <text of Keycloak's log>: the last attempt failed for that reason
because() { if grep -qF -- "$2" <<<"$(docker logs --since "$since" "$kc" 2>&1)"; then pass "$1"; else fail "$1"; fi; }
sends "SMTP the imported realm sends with a login over STARTTLS" starttls

# the guide's commands, exactly as written, run in the pod with the settings the new pods hold
documented() {
  python3 -I -c '
import re, sys
text = open("docs/guide/kubernetes.md").read().split("### Mail settings of an existing realm", 1)[1]
print(re.findall(r"(?ms)^```sh\n(.*?)^```", text)[int(sys.argv[1])], end="")' "$1" > "$m/block.sh"
  shift
  { echo 'set -e; cd /opt/keycloak/bin; C="--config /tmp/kcadm.config"'; cat "$m/block.sh"; } |
    docker exec -i "$@" "$kc" bash -s >/dev/null 2>&1
}
adm update realms/matura -s 'smtpServer={"host":"mailpit","port":"1025","from":"no-reply@matura.local"}' >/dev/null
nothing "SMTP a realm with an earlier version's settings cannot send"
if documented 0; then sends "SMTP the guide's command moves an existing realm to the configured server" starttls
else fail "SMTP the guide's command for an existing realm"; fi
documented 0 -e MATURA_KEYCLOAK_SMTP_HOST=tls.mail.test -e MATURA_KEYCLOAK_SMTP_STARTTLS=false -e MATURA_KEYCLOAK_SMTP_SSL=true
sends "SMTP with a login over TLS from the first byte" tls
documented 0 -e MATURA_KEYCLOAK_SMTP_PASSWORD=wrong
nothing "SMTP a wrong password sends nothing"
because "SMTP   because the server refused the login" '535 5.7.8 Authentication credentials invalid'
documented 0 -e MATURA_KEYCLOAK_SMTP_HOST=plain.mail.test -e MATURA_KEYCLOAK_SMTP_STARTTLS=false
sends "SMTP (the server without TLS does take this login unencrypted)" plain
documented 0 -e MATURA_KEYCLOAK_SMTP_HOST=plain.mail.test
nothing "SMTP STARTTLS is required: nothing goes to a server without it"
because "SMTP   because the server offers no STARTTLS" 'STARTTLS is required but host does not support STARTTLS'
documented 0 -e MATURA_KEYCLOAK_SMTP_HOST=untrusted.mail.test
nothing "SMTP a certificate from an unknown authority is refused"
because "SMTP   because the authority is not trusted" 'unable to find valid certification path'
documented 0 -e MATURA_KEYCLOAK_SMTP_HOST=othername.mail.test
nothing "SMTP a certificate for another name is refused"
because "SMTP   because the name does not match" 'No subject alternative DNS name matching othername.mail.test'
documented 0
sends "SMTP and the configured server works again" starttls
if documented 1 && [ -z "$(adm get realms/matura --fields 'smtpServer(host)' 2>/dev/null | grep '"host"')" ]; then
  nothing "SMTP the guide's command removes the mail settings"
else fail "SMTP the guide's command removing the mail settings"; fi
[ $failed -eq 0 ] || docker logs "$kc" 2>&1 | grep -E 'ERROR|Caused by' | tail -n 15
mail_cleanup
