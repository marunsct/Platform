#!/bin/bash
# SPDX-License-Identifier: Apache-2.0
# Entry point of Matura's Keycloak image: checks the settings the realm import needs, then runs kc.sh.
# Keycloak keeps a ${NAME} placeholder it cannot resolve as the value itself, so a realm imported without the
# matura-admin secret would have a secret anyone can read in the repository.
set -eu

refuse() { echo "matura: $*" >&2; exit 1; }

case " $* " in *" --import-realm "*)
  secret="${MATURA_KEYCLOAK_CLIENT_SECRET:-}"
  [ "${#secret}" -ge 32 ] ||
    refuse "--import-realm needs MATURA_KEYCLOAK_CLIENT_SECRET, at least 32 characters (openssl rand -hex 32)"
  if [ "${1:-}" != start-dev ] && [ "$secret" = matura-admin-development-secret-0001 ]; then
    refuse "MATURA_KEYCLOAK_CLIENT_SECRET is the published development secret; set one of your own (openssl rand -hex 32)"
  fi
  [ -n "${MATURA_PUBLIC_URL:-}" ] ||
    refuse "--import-realm needs MATURA_PUBLIC_URL, where people reach maturad (the portal's redirect URIs)"
  # The import pastes these into the realm's JSON as they are: such a value would break the import or arrive changed.
  for name in MATURA_KEYCLOAK_SMTP_USER MATURA_KEYCLOAK_SMTP_PASSWORD; do
    case "${!name:-}" in
      *[\"\\[:cntrl:]]* | *'${'*)
        refuse "$name holds a double quote, a backslash, a line break or another control character, or \"\${\"," \
          "which the realm import cannot take: use another SMTP password (an existing realm: keycloak.importRealm=false)" ;;
    esac
  done
  ;;
esac

exec /opt/keycloak/bin/kc.sh "$@"
