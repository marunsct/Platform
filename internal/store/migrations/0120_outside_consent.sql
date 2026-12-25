-- SPDX-License-Identifier: Apache-2.0
-- Outside MCP clients (docs/guide/mcp-clients.md): programs nobody registered, known by the https address of the
-- document that describes them. A person allows one some of their permissions in one app of one organisation, for a
-- time. Off for every organisation until its owner turns it on.
CREATE TABLE outside_consent (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    client_id    text NOT NULL,          -- the address of the program's document
    client_name  text NOT NULL,          -- what the program calls itself: shown, and decides nothing
    user_id      uuid NOT NULL REFERENCES app_user(id),
    app_id       uuid NOT NULL REFERENCES app(id),
    permissions  text[] NOT NULL,
    granted_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    last_used_at timestamptz,            -- the last token, to within five minutes
    withdrawn_at timestamptz,
    withdrawn_by uuid                    -- NULL beside withdrawn_at: ended with the person's membership
);
-- one for each program, person and app: it names one organisation
CREATE UNIQUE INDEX outside_consent_live ON outside_consent (user_id, client_id, app_id) WHERE withdrawn_at IS NULL;
CREATE INDEX outside_consent_tenant ON outside_consent (tenant_id, granted_at DESC, id DESC);

ALTER TABLE outside_consent ENABLE ROW LEVEL SECURITY;
ALTER TABLE outside_consent FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON outside_consent
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());

-- one row per organisation at most: checking the new column takes no time that matters
ALTER TABLE security_policy ADD COLUMN outside_clients text NOT NULL DEFAULT 'off' CHECK (outside_clients IN ('on', 'off'));
