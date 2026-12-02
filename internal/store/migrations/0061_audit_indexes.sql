-- SPDX-License-Identifier: Apache-2.0
-- Indexes for audit searches (technical specification §13).
--
-- A search by actor or by time was answered by walking the tenant's whole log. Building these reads all of
-- audit_event, and until the migration commits nothing can be added to the log, so nothing that is audited can change.
-- On a large log, create them beforehand, one at a time, with CREATE INDEX CONCURRENTLY and the same names and
-- columns (docs/guide/upgrade.md): this file then finds them and does nothing.

-- A person's or an app's events. The actor filter also matches what was done on the person's behalf, and both sides of
-- that OR need an index for either to be used.
CREATE INDEX IF NOT EXISTS audit_event_actor ON audit_event (tenant_id, actor_id, id);
CREATE INDEX IF NOT EXISTS audit_event_on_behalf_of ON audit_event (tenant_id, actor_on_behalf_of, id)
    WHERE actor_on_behalf_of IS NOT NULL;
CREATE INDEX IF NOT EXISTS audit_event_time ON audit_event (tenant_id, time);
-- A search by email address has no index: it compares lower(actor_email), and under row-level security Postgres uses
-- an index only for comparisons it knows to leak nothing, which a call of lower() is not.
