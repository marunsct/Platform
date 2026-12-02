-- SPDX-License-Identifier: Apache-2.0
-- The Google and GitHub identities linked to a person's account, as maturad last saw them in Keycloak
-- (docs/review/2026-11-30-portals-roles-linking.md §3.3). Keycloak holds the links; this table is what lets maturad
-- notice a link made or removed elsewhere (Keycloak's own account page) and record and announce it once. Erased with
-- the person, and in their own export.
--
-- Numbered 0074 although 0090 exists (see 0072_tenant_portal.sql). A new table only: the previous maturad never names
-- it.
CREATE TABLE user_identity (
    user_id           uuid NOT NULL REFERENCES app_user(id),
    -- the identity provider's alias in the realm: google or github (an organisation's own provider is never listed)
    alias             text NOT NULL CHECK (alias ~ '^[a-z0-9][a-z0-9-]{0,63}$'),
    -- the provider's user name for the account (an address for Google, a login for GitHub)
    external_username text NOT NULL DEFAULT '' CHECK (length(external_username) <= 320),
    first_seen_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, alias)
);

-- A person's own, as idempotency keys are a caller's (0026): their scope reads and writes their rows; operator scope
-- (the erasure, the export of a person's data) reaches every row.
ALTER TABLE user_identity ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_identity FORCE ROW LEVEL SECURITY;
CREATE POLICY own_identities ON user_identity
    USING (user_id = matura_current_user() OR matura_is_operator())
    WITH CHECK (user_id = matura_current_user() OR matura_is_operator());
