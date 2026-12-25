-- SPDX-License-Identifier: Apache-2.0
-- API keys for scripts (docs/guide/api-keys.md). A key belongs to a member (a person) or to a service account of one
-- organisation, names one app and some of its permissions, and may at each use do no more than its holder may then.
-- Only a SHA-256 of a key is kept. An organisation may forbid keys, or shorten how long a new one lives.
CREATE TABLE api_key (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    holder_id    uuid NOT NULL REFERENCES app_user(id),
    app_id       uuid NOT NULL REFERENCES app(id),
    name         text NOT NULL,
    prefix       text NOT NULL,                 -- the key's first 11 characters, to tell keys apart
    key_hash     bytea NOT NULL UNIQUE,
    permissions  text[] NOT NULL,
    created_by   uuid NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    last_used_at timestamptz,
    revoked_at   timestamptz,
    revoked_by   uuid                           -- NULL beside revoked_at: ended with its holder's membership
);
CREATE INDEX api_key_tenant ON api_key (tenant_id, created_at DESC, id DESC);
CREATE INDEX api_key_holder ON api_key (holder_id, tenant_id);

ALTER TABLE api_key ENABLE ROW LEVEL SECURITY;
ALTER TABLE api_key FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON api_key
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());

-- one row per organisation at most: checking the new columns takes no time that matters
ALTER TABLE security_policy ADD COLUMN api_keys text NOT NULL DEFAULT 'on' CHECK (api_keys IN ('on', 'off'));
ALTER TABLE security_policy ADD COLUMN api_key_max_days integer CHECK (api_key_max_days BETWEEN 1 AND 365);
