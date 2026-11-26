#!/bin/bash
# SPDX-License-Identifier: Apache-2.0
# Development only (the Compose stack): adds to the imported realm what a production realm must not have, the demo
# app's client "agentcanvas" and the redirect URIs of the portal's dev server (:6005). Safe to run again.
# MATURA_PUBLIC_URL is maturad's address, as given to Keycloak; KEYCLOAK_URL is where to reach Keycloak.
set -euo pipefail
cd /opt/keycloak/bin
here=$(dirname "$0")
cfg=/tmp/kcadm.config
kcadm() { ./kcadm.sh "$@" --config "$cfg"; }
client_id() { kcadm get clients -r matura -q "clientId=$1" --fields id --format csv --noquotes; }

for attempt in $(seq 120); do
  kcadm config credentials --server "$KEYCLOAK_URL" --realm master --user "$KC_BOOTSTRAP_ADMIN_USERNAME" \
    --password "$KC_BOOTSTRAP_ADMIN_PASSWORD" >/dev/null 2>&1 && kcadm get realms/matura >/dev/null 2>&1 && break
  [ "$attempt" -lt 120 ] || { echo "Keycloak with the matura realm did not answer at $KEYCLOAK_URL" >&2; exit 1; }
  sleep 2
done

[ -n "$(client_id agentcanvas)" ] || kcadm create clients -r matura -f "$here/agentcanvas-client.json"

url="${MATURA_PUBLIC_URL%/}"
kcadm update "clients/$(client_id matura-console)" -r matura \
  -s "redirectUris=[\"$url/invitations/accept\",\"$url/portal/*\",\"http://localhost:6005/*\"]" \
  -s "attributes.\"post.logout.redirect.uris\"=$url/portal/*##http://localhost:6005/*"
echo "development additions to the matura realm are in place"
