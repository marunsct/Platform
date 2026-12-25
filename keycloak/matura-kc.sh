#!/bin/bash
# SPDX-License-Identifier: Apache-2.0
# Entry point of Matura's Keycloak image: checks the settings the realm import needs, then runs kc.sh.
# Keycloak keeps a ${NAME} placeholder it cannot resolve as the value itself, so a realm imported without the
# matura-admin secret would have a secret anyone can read in the repository.
set -eu

refuse() { echo "matura: $*" >&2; exit 1; }

# Settings are held to less only where nobody but a developer signs in: Keycloak's development mode, an installation the
# environment calls one, or a Keycloak that is itself reached over plain http.
development=
case " $* " in *" start-dev "*) development=1 ;; esac
[ "${MATURA_ENV:-}" != development ] || development=1
case "${KC_HOSTNAME:-}" in http://*) development=1 ;; esac

case " $* " in *" start "* | *" start-dev "*)
  # without it the extension can ask maturad nothing, and every sign-in and token request would fail
  token="${MATURA_INTERNAL_TOKEN:-}"
  [ "${#token}" -ge 32 ] ||
    refuse "MATURA_INTERNAL_TOKEN must be the token maturad has (its MATURA_INTERNAL_TOKEN), at least 32 characters"
  case "$token" in *[[:cntrl:]]*)
    refuse "MATURA_INTERNAL_TOKEN holds a line break or another control character, which no request can carry" ;;
  esac
  ;;
esac

case " $* " in *" --import-realm "*)
  secret="${MATURA_KEYCLOAK_CLIENT_SECRET:-}"
  [ "${#secret}" -ge 32 ] ||
    refuse "--import-realm needs MATURA_KEYCLOAK_CLIENT_SECRET, at least 32 characters (openssl rand -hex 32)"
  if [ "${1:-}" != start-dev ] && [ "$secret" = matura-admin-development-secret-0001 ]; then
    refuse "MATURA_KEYCLOAK_CLIENT_SECRET is the published development secret; set one of your own (openssl rand -hex 32)"
  fi
  [ -n "${MATURA_PUBLIC_URL:-}" ] ||
    refuse "--import-realm needs MATURA_PUBLIC_URL, where people reach maturad (the portal's redirect URIs)"
  while [ "${MATURA_PUBLIC_URL%/}" != "$MATURA_PUBLIC_URL" ]; do MATURA_PUBLIC_URL="${MATURA_PUBLIC_URL%/}"; done
  export MATURA_PUBLIC_URL
  # the redirect URIs are made by adding a path to it, and a realm is imported only once
  address='^https?://([A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]+)?$'
  [[ "$MATURA_PUBLIC_URL" =~ $address ]] ||
    refuse "MATURA_PUBLIC_URL must be https://<host> or https://<host>:<port>, without a path or anything after it"
  [ -n "$development" ] || [ "${MATURA_PUBLIC_URL#https://}" != "$MATURA_PUBLIC_URL" ] ||
    refuse "MATURA_PUBLIC_URL must start with https:// (a development installation: set MATURA_ENV=development)"
  # The import pastes these into the realm's JSON as they are: such a value would break the import or arrive changed.
  for name in MATURA_KEYCLOAK_SMTP_USER MATURA_KEYCLOAK_SMTP_PASSWORD; do
    case "${!name:-}" in
      *[\"\\[:cntrl:]]* | *'${'*)
        refuse "$name holds a double quote, a backslash, a line break or another control character, or \"\${\"," \
          "which the realm import cannot take: use another SMTP password (an existing realm: keycloak.importRealm=false)" ;;
    esac
  done
  # Mail holds links that reset passwords. The realm asks for STARTTLS unless told otherwise; a server spoken to over
  # TLS from the first byte needs none, and a setting given empty (Compose with its test server) means no.
  ssl="${MATURA_KEYCLOAK_SMTP_SSL:-}" starttls="${MATURA_KEYCLOAK_SMTP_STARTTLS-true}"
  ssl="${ssl,,}" starttls="${starttls,,}"
  [ "$ssl" != true ] || [ -n "${MATURA_KEYCLOAK_SMTP_STARTTLS+given}" ] || starttls=false
  export MATURA_KEYCLOAK_SMTP_STARTTLS="${starttls:-false}"
  if [ -n "${MATURA_KEYCLOAK_SMTP_HOST:-}" ] && [ -z "$development" ] &&
    [ "$starttls" != true ] && [ "$ssl" != true ]; then
    loopback='^(localhost|127(\.[0-9]{1,3}){3}|\[?::1\]?)$'
    [[ "$MATURA_KEYCLOAK_SMTP_HOST" =~ $loopback ]] ||
      refuse "MATURA_KEYCLOAK_SMTP_STARTTLS or MATURA_KEYCLOAK_SMTP_SSL must be true: mail to" \
        "$MATURA_KEYCLOAK_SMTP_HOST would go in clear, password-reset links included (without either only to a server" \
        "on a loopback address, or in a development installation: MATURA_ENV=development)"
  fi
  ;;
esac

# maturad has another address after its container was replaced, which Java would remember for 30 seconds: every sign-in
# in them would fail. A value of your own in JAVA_OPTS_APPEND comes later and wins.
export JAVA_OPTS_APPEND="-Dsun.net.inetaddr.ttl=1${JAVA_OPTS_APPEND:+ $JAVA_OPTS_APPEND}"

exec /opt/keycloak/bin/kc.sh "$@"
