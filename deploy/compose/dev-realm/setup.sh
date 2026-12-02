#!/bin/bash
# SPDX-License-Identifier: Apache-2.0
# Development only (the Compose stack): adds to the imported realm what a production realm must not have, the redirect
# URIs of the portal's dev server (:6005). Apps get their clients when they are registered. Safe to run again.
# It also gives the realm the stack's mail server (MATURA_KEYCLOAK_SMTP_*), which the import sets only the first time.
# MATURA_PUBLIC_URL is maturad's address, as given to Keycloak; KEYCLOAK_URL is where to reach Keycloak.
set -euo pipefail
cd /opt/keycloak/bin
cfg=/tmp/kcadm.config
kcadm() { ./kcadm.sh "$@" --config "$cfg"; }
client_id() { kcadm get clients -r matura -q "clientId=$1" --fields id --format csv --noquotes; }

for attempt in $(seq 120); do
  kcadm config credentials --server "$KEYCLOAK_URL" --realm master --user "$KC_BOOTSTRAP_ADMIN_USERNAME" \
    --password "$KC_BOOTSTRAP_ADMIN_PASSWORD" >/dev/null 2>&1 && kcadm get realms/matura >/dev/null 2>&1 && break
  [ "$attempt" -lt 120 ] || { echo "Keycloak with the matura realm did not answer at $KEYCLOAK_URL" >&2; exit 1; }
  sleep 2
done

url="${MATURA_PUBLIC_URL%/}"
kcadm update "clients/$(client_id matura-console)" -r matura \
  -s "redirectUris=[\"$url/invitations/accept\",\"$url/agents/consent\",\"$url/portal/*\",\"http://localhost:6005/*\"]" \
  -s "attributes.\"post.logout.redirect.uris\"=$url/portal/*##http://localhost:6005/*"
json() { local v=${1//\\/\\\\}; printf '"%s"' "${v//\"/\\\"}"; }
smtp=""
for field in host:HOST port:PORT from:FROM starttls:STARTTLS auth:AUTH user:USER password:PASSWORD; do
  name="MATURA_KEYCLOAK_SMTP_${field#*:}"
  value="${!name:-}"
  [ -z "$value" ] || smtp="$smtp${smtp:+,}\"${field%:*}\":$(json "$value")"
done
kcadm update realms/matura -s "smtpServer={$smtp}"
echo "development additions to the matura realm are in place"
