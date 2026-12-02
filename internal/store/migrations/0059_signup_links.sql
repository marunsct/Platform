-- SPDX-License-Identifier: Apache-2.0
-- Sign-up links (docs/review/2026-11-29-access-features.md §4): an organisation's owners and admins make secret links
-- that let whoever holds one join as a member, within the link's limits. "Self sign-up is on" means "there is a usable
-- link". The code is looked up by its SHA-256 (as invitation tokens are) and kept besides only sealed under the
-- installation's key (or the tenant's), so that owners can copy a working link again.
--
-- Nothing is dropped or rewritten: the two columns on membership have constant defaults (no table rewrite), existing
-- rows read 'other', and the previous maturad keeps working beside this schema during a rolling upgrade (it never
-- names the new columns or the new table).
CREATE TABLE signup_link (
    id                    uuid PRIMARY KEY,
    tenant_id             uuid NOT NULL REFERENCES tenant(id),
    label                 text NOT NULL CHECK (length(label) BETWEEN 1 AND 100),
    token_hash            bytea NOT NULL UNIQUE,
    sealed_code           bytea NOT NULL,
    -- [{"app","role","workspace_id"?}], as invitation.app_roles
    app_roles             jsonb NOT NULL DEFAULT '[]',
    -- also give each other enabled app's default role
    grant_defaults        boolean NOT NULL DEFAULT true,
    -- empty: any address (the security policy's list still applies)
    allowed_email_domains text[] NOT NULL DEFAULT '{}',
    -- 'none' is refused until unconfirmed sign-up is built (decision D7); the column keeps the contract
    email_verification    text NOT NULL DEFAULT 'required' CHECK (email_verification IN ('required', 'none')),
    max_uses              integer NOT NULL CHECK (max_uses BETWEEN 1 AND 10000),
    used                  integer NOT NULL DEFAULT 0 CHECK (used >= 0),
    expires_at            timestamptz NOT NULL,
    state                 text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'revoked')),
    created_by            uuid REFERENCES app_user(id),
    revoked_at            timestamptz,
    version               bigint NOT NULL,
    created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX signup_link_tenant ON signup_link (tenant_id, created_at DESC);

-- tenant-owned, forced, as invitation
ALTER TABLE signup_link ENABLE ROW LEVEL SECURITY;
ALTER TABLE signup_link FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON signup_link
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());

-- where a membership came from: 'signup' when it was made through a sign-up link
ALTER TABLE membership ADD COLUMN source text NOT NULL DEFAULT 'other' CHECK (source IN ('other', 'signup'));
ALTER TABLE membership ADD COLUMN signup_link_id uuid REFERENCES signup_link(id);
