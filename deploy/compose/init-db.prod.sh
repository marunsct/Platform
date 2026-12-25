#!/bin/bash
# SPDX-License-Identifier: Apache-2.0
# Roles and databases of a production installation (compose.prod.yaml), as init-db.sql makes them for development, with
# the passwords of the environment. PostgreSQL's image runs it for an empty volume; scripts/matura-compose runs it
# again before every start, which completes a first start that was interrupted and changes nothing otherwise.
set -euo pipefail
for name in MATURA_DB_OWNER_PASSWORD MATURA_DB_APP_PASSWORD KEYCLOAK_DB_PASSWORD OPENFGA_DB_PASSWORD; do
  [ -n "${!name:-}" ] || { echo "init-db.prod.sh: $name is empty" >&2; exit 1; }
done
# psql reads the passwords from the environment, so that no command line and no failed statement in a log shows them
psql -X -q -v ON_ERROR_STOP=1 -U "${POSTGRES_USER:-postgres}" -d postgres <<'SQL'
SET log_min_error_statement = panic;
SET log_statement = none;
\getenv owner_password MATURA_DB_OWNER_PASSWORD
\getenv app_password MATURA_DB_APP_PASSWORD
\getenv keycloak_password KEYCLOAK_DB_PASSWORD
\getenv openfga_password OPENFGA_DB_PASSWORD
SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOBYPASSRLS', r)
  FROM unnest(ARRAY['matura_owner', 'matura_app', 'keycloak', 'openfga']) r
  WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r) \gexec
ALTER ROLE matura_owner PASSWORD :'owner_password';
ALTER ROLE matura_app PASSWORD :'app_password';
ALTER ROLE keycloak PASSWORD :'keycloak_password';
ALTER ROLE openfga PASSWORD :'openfga_password';
SELECT format('CREATE DATABASE %I OWNER %I', d, o)
  FROM (VALUES ('matura', 'matura_owner'), ('keycloak', 'keycloak'), ('openfga', 'openfga')) v (d, o)
  WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = d) \gexec
SQL
