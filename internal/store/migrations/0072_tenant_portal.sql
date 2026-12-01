-- SPDX-License-Identifier: Apache-2.0
-- A portal per organisation (docs/review/2026-11-30-portals-roles-linking.md §1.2, §1.3, §1.5): the built-in portal's
-- branding, and an organisation's own portal, which maturad registers as a Keycloak client bound to that organisation.
--
-- Numbered 0072 although 0090 exists: the numbers between 0068 and 0090 were kept for this work. Migrate applies
-- every file that schema_migrations does not list, in name order, so a database already at 0090 applies this one too
-- (TestMigrationsBelowTheNewestApply).
--
-- One row per organisation that has changed anything; no row reads as the built-in portal without branding. Nothing
-- existing is changed, so the previous maturad keeps working beside this schema during a rolling upgrade.
CREATE TABLE tenant_portal (
    tenant_id        uuid PRIMARY KEY REFERENCES tenant(id),
    -- where members land: Matura's own portal (/portal/o/<slug>) or the organisation's (external_url)
    mode             text NOT NULL DEFAULT 'builtin' CHECK (mode IN ('builtin', 'external')),
    -- branding of the built-in portal. logo: a data: URI of a PNG, SVG or WebP of at most 64 KB decoded (the rules of
    -- an app's launch icon); accent: #rrggbb; both checked by maturad before they are stored
    logo             text CHECK (logo IS NULL OR (logo LIKE 'data:image/%' AND length(logo) <= 90000)),
    accent           text CHECK (accent IS NULL OR accent ~ '^#[0-9a-f]{6}$'),
    welcome          text CHECK (welcome IS NULL OR (length(welcome) <= 140 AND welcome !~ '[\r\n]')),
    support_url      text CHECK (support_url IS NULL OR length(support_url) <= 500),
    -- the organisation's own portal: where members are sent, and the addresses its sign-in may return to
    external_url     text CHECK (external_url IS NULL OR length(external_url) <= 500),
    redirect_uris    text[] NOT NULL DEFAULT '{}' CHECK (cardinality(redirect_uris) <= 5),
    post_logout_uris text[] NOT NULL DEFAULT '{}' CHECK (cardinality(post_logout_uris) <= 5),
    -- derived from the addresses above, never given: the CORS origins of the Portal API and the client's web origins
    origins          text[] NOT NULL DEFAULT '{}',
    -- the Keycloak client maturad made (matura-portal-<tenant id>), as app_client keeps an app's
    client_id        text UNIQUE,
    client_uuid      text,
    client_kind      text CHECK (client_kind IS NULL OR client_kind IN ('public', 'confidential')),
    -- members are sent to the organisation's portal only once its owner turns this on
    send_members     boolean NOT NULL DEFAULT false,
    version          bigint NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    CHECK (mode = 'builtin' OR (external_url IS NOT NULL AND client_id IS NOT NULL)),
    CHECK (NOT send_members OR mode = 'external'),
    CHECK ((client_id IS NULL) = (client_uuid IS NULL) AND (client_id IS NULL) = (client_kind IS NULL))
);
-- the CORS preflight asks which portal an origin belongs to, before anyone is signed in (outside a tenant's scope)
CREATE INDEX tenant_portal_origins ON tenant_portal USING gin (origins);

-- tenant-owned, forced, as every table of a tenant (0001_core.sql). The lookups by client id (a token of a portal
-- client) and by origin (CORS) run in operator scope, as TokenContextFor's lookup of an agent's client does.
ALTER TABLE tenant_portal ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_portal FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON tenant_portal
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());
