-- SPDX-License-Identifier: Apache-2.0
-- Operator API tokens (docs/review/2026-11-29-backend.md E5): scoped, expiring credentials for operator automation,
-- made by an operator from their own sign-in. Only a SHA-256 of the token is kept. Installation-wide: no tenant's data,
-- read only in operator scope (maturad authenticates a token in operator scope, before it knows anything else).
--
-- A new table and a wider actor check: the previous maturad never names the table and writes none of the new actor
-- kind, so it keeps working beside this schema during a rolling upgrade.
CREATE TABLE operator_token (
    id           uuid PRIMARY KEY,
    name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    token_hash   bytea NOT NULL UNIQUE,
    -- what the token reaches (internal/api/operatortokens.go keeps the list of scopes and their routes)
    scopes       text[] NOT NULL CHECK (cardinality(scopes) BETWEEN 1 AND 20),
    -- the operator who made it; no reference, so that erasing that person leaves the record
    created_by   uuid NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    last_used_at timestamptz,
    revoked_at   timestamptz,
    CHECK (expires_at > created_at)
);
CREATE INDEX operator_token_created ON operator_token (created_at DESC);

ALTER TABLE operator_token ENABLE ROW LEVEL SECURITY;
ALTER TABLE operator_token FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON operator_token USING (matura_is_operator()) WITH CHECK (matura_is_operator());

-- what such a token does is recorded under the token: actor kind operator-token, actor id the token's id
ALTER TABLE audit_event DROP CONSTRAINT audit_event_actor_kind_check;
ALTER TABLE audit_event ADD CONSTRAINT audit_event_actor_kind_check
    CHECK (actor_kind IN ('user','operator','app','system','agent','service','directory','operator-token')) NOT VALID;
