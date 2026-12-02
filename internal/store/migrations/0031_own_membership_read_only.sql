-- SPDX-License-Identifier: Apache-2.0
-- A person's own rows are for reading only (technical specification §3). The policies of 0001 let the "own user"
-- clause apply to every command, so someone acting in tenant B, or in none, could delete their membership of tenant A
-- (or lock it, or move it to B) past every check A makes: the last-owner rule, grant revocation, the change feed and
-- the audit log. Writing now needs the tenant's own scope, or operator scope.

DROP POLICY tenant_isolation ON membership;
CREATE POLICY tenant_isolation ON membership
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());
-- "my tenants" and token context: a person reads their own memberships from any scope
CREATE POLICY own_membership_read ON membership FOR SELECT
    USING (user_id = matura_current_user());

DROP POLICY tenant_isolation ON tenant;
CREATE POLICY tenant_isolation ON tenant
    USING (id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (id = matura_current_tenant() OR matura_is_operator());
CREATE POLICY member_read ON tenant FOR SELECT
    USING (id IN (SELECT m.tenant_id FROM membership m
                  WHERE m.user_id = matura_current_user() AND m.status = 'active'));
