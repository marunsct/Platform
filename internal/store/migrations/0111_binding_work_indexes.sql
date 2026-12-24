-- SPDX-License-Identifier: Apache-2.0
-- What the provisioner looks for among the bindings, which is seldom there (technical specification §7.3).
--
-- Each build reads the table binding, and until the migration commits nothing can be written to it. On a large
-- installation, create them beforehand with CREATE INDEX CONCURRENTLY and the same names, columns and conditions
-- (docs/guide/upgrade.md): this file then finds them and does nothing.

-- Bindings that wait for their app to confirm its storage, for ReconcileBindings.
CREATE INDEX IF NOT EXISTS binding_requested_app ON binding (updated_at, id)
    WHERE state = 'requested' AND manager = 'app';

-- Storage to make, and storage to drop. binding_work, from 0006, holds both and also every binding of a deleted
-- organisation whose app has not confirmed yet, which the query for the next job had to pass at every turn.
CREATE INDEX IF NOT EXISTS binding_provision_due ON binding (next_attempt_at, id)
    WHERE manager = 'platform' AND state IN ('requested', 'failed');
CREATE INDEX IF NOT EXISTS binding_retiring_due ON binding (next_attempt_at, id)
    WHERE manager = 'platform' AND state = 'retiring' AND data_deleted_at IS NOT NULL;
