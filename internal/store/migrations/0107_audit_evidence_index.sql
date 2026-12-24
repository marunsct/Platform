-- SPDX-License-Identifier: Apache-2.0
-- An index for the conformance kit's evidence in the installation's audit log (docs/guide/isolation-levels.md).
--
-- An app's isolation level looks up the app's latest kit run each time it is read. This index holds only those events,
-- so the lookup does not depend on how long the log is. Building it reads all of audit_event, and until the migration
-- commits nothing can be added to the log, so nothing that is audited can change. On a large log, create it beforehand
-- with CREATE INDEX CONCURRENTLY and the same name, columns and condition (docs/guide/upgrade.md): this file then finds
-- it and does nothing.
CREATE INDEX IF NOT EXISTS audit_event_evidence ON audit_event ((data #>> '{details,app}'), seq DESC)
    WHERE tenant_id IS NULL AND action = 'evidence.app-conformance';
