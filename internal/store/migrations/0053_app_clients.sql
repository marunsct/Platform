-- SPDX-License-Identifier: Apache-2.0
-- The Keycloak clients maturad created for apps (RL-1, docs/spec/02-technical-specification.md §6.2). A token for one
-- of these gets the app as its audience from maturad; a client made by hand brings its own.
CREATE TABLE app_client (
    app_id      uuid PRIMARY KEY REFERENCES app (id) ON DELETE CASCADE,
    client_id   text NOT NULL,           -- Keycloak clientId
    client_uuid text NOT NULL,           -- Keycloak's internal id
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
