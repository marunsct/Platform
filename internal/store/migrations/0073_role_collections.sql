-- SPDX-License-Identifier: Apache-2.0
-- Role collections, and access to apps only through roles (docs/review/2026-11-30-portals-roles-linking.md §2.2 to
-- §2.5). A collection bundles roles of several apps; giving it to people makes ordinary role_grant rows, remembered in
-- role_collection_grant as SCIM's are in scim_managed_grant, so tokens, the change feed and the SDKs do not change.
--
-- Numbered 0073 although 0090 exists (see 0072_tenant_portal.sql). Nothing existing is rewritten: the new columns
-- are nullable or have constant defaults, and the previous maturad never names them, so it keeps working beside this
-- schema during a rolling upgrade.
CREATE TABLE role_collection (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenant(id),
    name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    description text NOT NULL DEFAULT '' CHECK (length(description) <= 500),
    -- given to everyone who joins the organisation, by any path
    on_join     boolean NOT NULL DEFAULT false,
    -- applying: a change that reached more people than one request handles is being applied by the worker
    state       text NOT NULL DEFAULT 'ready' CHECK (state IN ('ready', 'applying')),
    version     bigint NOT NULL,
    created_by  uuid REFERENCES app_user(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id)
);
CREATE UNIQUE INDEX role_collection_name ON role_collection (tenant_id, lower(name));

-- A role of an app in a collection, for the whole organisation or one workspace. A rename of the role carries the
-- item along, as it does grants; a role is deleted only after its items are (deleteRole).
CREATE TABLE role_collection_item (
    tenant_id     uuid NOT NULL,
    collection_id uuid NOT NULL,
    app_id        uuid NOT NULL,
    role          text NOT NULL,
    workspace_id  uuid,
    FOREIGN KEY (tenant_id, collection_id) REFERENCES role_collection (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (app_id, role) REFERENCES app_role (app_id, name) ON UPDATE CASCADE,
    FOREIGN KEY (tenant_id, workspace_id) REFERENCES workspace (tenant_id, id)
);
CREATE UNIQUE INDEX role_collection_item_unique ON role_collection_item
    (collection_id, app_id, role, coalesce(workspace_id, '00000000-0000-0000-0000-000000000000'));
CREATE INDEX role_collection_item_role ON role_collection_item (app_id, role);

-- Who holds a collection: a member directly, or the members of a directory (SCIM) group, named as group mappings
-- name groups (case-insensitive). source says how it was given.
CREATE TABLE role_collection_assignment (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL,
    collection_id uuid NOT NULL,
    subject       text NOT NULL CHECK (subject IN ('user', 'group')),
    user_id       uuid,
    group_name    text CHECK (group_name IS NULL OR length(group_name) BETWEEN 1 AND 256),
    source        text NOT NULL CHECK (source IN ('manual', 'invitation', 'signup_link', 'directory')),
    created_by    uuid REFERENCES app_user(id),
    created_at    timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, collection_id) REFERENCES role_collection (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, user_id) REFERENCES membership (tenant_id, user_id),
    CHECK ((subject = 'user') = (user_id IS NOT NULL) AND (subject = 'group') = (group_name IS NOT NULL))
);
CREATE UNIQUE INDEX role_collection_assignment_user ON role_collection_assignment (collection_id, user_id)
    WHERE subject = 'user';
CREATE UNIQUE INDEX role_collection_assignment_group ON role_collection_assignment (collection_id, lower(group_name))
    WHERE subject = 'group';
CREATE INDEX role_collection_assignment_member ON role_collection_assignment (tenant_id, user_id)
    WHERE subject = 'user';

-- The grants collections made: only these are revoked when no collection of the person wants them any more, and
-- revoking one by hand is refused. Several collections may stand behind one grant. Not cascaded from the collection:
-- its grants are revoked before it goes.
CREATE TABLE role_collection_grant (
    tenant_id     uuid NOT NULL,
    grant_id      uuid NOT NULL REFERENCES role_grant (id) ON DELETE CASCADE,
    collection_id uuid NOT NULL,
    user_id       uuid NOT NULL,
    PRIMARY KEY (tenant_id, grant_id, collection_id),
    FOREIGN KEY (tenant_id, collection_id) REFERENCES role_collection (tenant_id, id)
);
CREATE INDEX role_collection_grant_user ON role_collection_grant (tenant_id, user_id);
CREATE INDEX role_collection_grant_collection ON role_collection_grant (collection_id);

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['role_collection','role_collection_item','role_collection_assignment',
                             'role_collection_grant'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I
                          USING (tenant_id = matura_current_tenant() OR matura_is_operator())
                          WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator())', t);
    END LOOP;
END $$;

-- The collections an invitation or a sign-up link gives when it is used: a JSON array of collection ids, checked by
-- maturad. No CHECK here: one on an added column is verified by reading every existing row under the table's lock.
ALTER TABLE invitation ADD COLUMN collections jsonb NOT NULL DEFAULT '[]';
ALTER TABLE signup_link ADD COLUMN collections jsonb NOT NULL DEFAULT '[]';

-- When the organisation's one-time upgrade to the new access model ran (§2.5): until then its admins still hold each
-- app's owner role implicitly.
ALTER TABLE tenant ADD COLUMN access_v2_at timestamptz;
