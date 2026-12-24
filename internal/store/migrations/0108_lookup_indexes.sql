-- SPDX-License-Identifier: Apache-2.0
-- Indexes for lookups that have no tenant to start from, and for lists and queues that sorted or read a whole table.
--
-- Each build reads its table, and until the migration commits nothing can be written to it. On a large installation,
-- create the ones on audit_event, role_grant, role_collection_grant and app_user beforehand, one at a time, with CREATE
-- INDEX CONCURRENTLY and the same names and columns (docs/guide/upgrade.md): this file then finds them and does nothing.

-- A person's own events and grants in every organisation, for the export of their data. (role_grant_subject, from 0001,
-- starts with the tenant and holds active grants only.)
CREATE INDEX IF NOT EXISTS audit_event_actor_all ON audit_event (actor_id, id);
CREATE INDEX IF NOT EXISTS role_grant_subject_all ON role_grant (subject_id);

-- The grants of a role, for renaming and deleting it: the columns of the foreign key to app_role. And the foreign key
-- from what a collection made to its grant, looked up for every grant that is deleted.
CREATE INDEX IF NOT EXISTS role_grant_role ON role_grant (app_id, role);
CREATE INDEX IF NOT EXISTS role_collection_grant_grant ON role_collection_grant (grant_id);

-- An account by its address, whatever its case. Not unique: accounts whose addresses differ in case only may exist.
-- app_user has no row-level security, so Postgres may use an index on lower() here. invitation has it, and lower() is
-- not known to leak nothing, so the same index there would never be used (as 0061 says of the audit log).
CREATE INDEX IF NOT EXISTS app_user_email_lower ON app_user (lower(email));

-- An organisation's access reviews, newest first, and its assistant use of a month.
CREATE INDEX IF NOT EXISTS access_review_tenant ON access_review (tenant_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS assistant_usage_tenant_day ON assistant_usage (tenant_id, day);

-- The directory's people and groups in the order SCIM lists them.
CREATE INDEX IF NOT EXISTS scim_user_created ON scim_user (tenant_id, created_at, user_id);
CREATE INDEX IF NOT EXISTS scim_group_created ON scim_group (tenant_id, created_at, id);

-- What background rounds and the metrics look for, which is seldom there.
CREATE INDEX IF NOT EXISTS role_collection_applying ON role_collection (updated_at) WHERE state = 'applying';
CREATE INDEX IF NOT EXISTS data_run_erase_repair ON data_run (id)
    WHERE kind = 'erase' AND (state = 'failed' OR (tenant_id IS NULL AND result = 'superseded'));
CREATE INDEX IF NOT EXISTS email_outbox_failed ON email_outbox (next_attempt_at) WHERE state = 'failed';
