-- SPDX-License-Identifier: Apache-2.0
-- The groups an organisation's identity provider sent at a person's last sign-in through it (docs/guide/sso.md).
-- Replaced at every such sign-in. Group mappings read them beside the groups SCIM provisions.
CREATE TABLE sso_group_member (
    tenant_id  uuid NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    user_id    uuid NOT NULL REFERENCES app_user(id),
    group_name text NOT NULL CHECK (length(group_name) BETWEEN 1 AND 255),
    PRIMARY KEY (tenant_id, user_id, group_name)
);
CREATE INDEX sso_group_member_group ON sso_group_member (tenant_id, lower(group_name));
CREATE INDEX sso_group_member_user ON sso_group_member (user_id);

ALTER TABLE sso_group_member ENABLE ROW LEVEL SECURITY;
ALTER TABLE sso_group_member FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sso_group_member
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());
