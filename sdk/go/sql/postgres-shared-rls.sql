-- Shared mode only (one database for all tenants): row-level security on the contract tables (PostgreSQL).
-- Two roles. The one that owns these tables applies events, the change feed and snapshots: it writes rows of every
-- tenant, so the policies do not bind it (NO FORCE). The app's runtime role must not own these tables, be a member of
-- the owner or have BYPASSRLS; each of its transactions sets the tenant,
-- SELECT set_config('matura.tenant_id', '<tid>', true), and sees that tenant only. With a tenant set it may also add a
-- user it learns of from a token (a version-0 row, ON CONFLICT DO NOTHING without a target). Give the app's own tables
-- that carry tenant_id the same tenant_isolation policy, with ENABLE and FORCE.

ALTER TABLE matura_tenant ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_tenant NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_tenant;
CREATE POLICY tenant_isolation ON matura_tenant USING (id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_workspace ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_workspace NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_workspace;
CREATE POLICY tenant_isolation ON matura_workspace USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_membership ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_membership NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_membership;
CREATE POLICY tenant_isolation ON matura_membership USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_role_grant ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_role_grant NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON matura_role_grant;
CREATE POLICY tenant_isolation ON matura_role_grant USING (tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid);
ALTER TABLE matura_user ENABLE ROW LEVEL SECURITY; ALTER TABLE matura_user NO FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS token_user ON matura_user;
CREATE POLICY token_user ON matura_user FOR INSERT
    WITH CHECK (version = 0 AND nullif(current_setting('matura.tenant_id', true), '') IS NOT NULL);
DROP POLICY IF EXISTS tenant_isolation ON matura_user;
CREATE POLICY tenant_isolation ON matura_user USING (EXISTS (SELECT 1 FROM matura_membership m
    WHERE m.user_id = matura_user.id AND m.tenant_id = nullif(current_setting('matura.tenant_id', true), '')::uuid));
