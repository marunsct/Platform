#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Compose service sign-in-mode-check, which runs before maturad: remembers (in the volume signinmode) how the stack was
# last started to sign people in, and refuses to fall back to development mode, where nobody needs a password, just
# because MATURA_COMPOSE_AUTH was not given this time. CHOSEN is that variable, empty when not given.
set -eu
state=${STATE:-/state}/mode
chosen=${CHOSEN:-}
last=$(cat "$state" 2>/dev/null || true)
case ${chosen:-dev} in
  dev | oidc) ;;
  *) echo "MATURA_COMPOSE_AUTH must be oidc (real sign-in) or dev (development mode), not \"$chosen\"" >&2; exit 1 ;;
esac
if [ -z "$chosen" ] && [ "$last" = oidc ]; then
  cat >&2 <<'END'
NOT STARTING maturad: this stack uses real sign-in (oidc), but MATURA_COMPOSE_AUTH is not set, which would silently
switch it to development mode, where anyone is whoever they say they are. Choose one:

  keep real sign-in, from now on:   echo MATURA_COMPOSE_AUTH=oidc >> deploy/compose/.env
                                    (adds the line; if the file already sets MATURA_COMPOSE_AUTH, change that line)
  keep it for this terminal only:   export MATURA_COMPOSE_AUTH=oidc
  switch to development mode:       export MATURA_COMPOSE_AUTH=dev

Then run your docker compose up command again.
END
  exit 1
fi
echo "${chosen:-dev}" > "$state"
if [ "${chosen:-dev}" = oidc ]; then
  echo "sign-in mode: oidc (real sign-in through Keycloak)"
else
  echo "sign-in mode: dev (DEVELOPMENT: no passwords; maturad believes the caller's headers)"
fi
