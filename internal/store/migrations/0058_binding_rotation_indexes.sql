-- SPDX-License-Identifier: Apache-2.0
-- The provisioner asks for the next password change on every turn (docs/spec/02-technical-specification.md §7.4). The
-- indexes let it find the bindings with a change to finish, without a password or with one that is due, instead of
-- reading every binding. They are built under a lock that blocks writes to binding, as for 0048: one row per tenant,
-- app and service.

-- a change started and not finished
CREATE INDEX binding_pending_secret ON binding (rotation_attempt_at) WHERE pending_role_secret IS NOT NULL;

-- a login of its own that falls due
CREATE INDEX binding_rotation ON binding (password_changed_at)
    WHERE manager = 'platform' AND mode IN ('schema', 'database', 'tenant')
        AND state IN ('provisioned', 'migrating', 'ready');

-- shared mode: what falls due, what lacks the password, and the bindings that hold one pair together
CREATE INDEX binding_shared_rotation ON binding (password_changed_at)
    WHERE manager = 'platform' AND mode = 'shared' AND state <> 'deleted';
CREATE INDEX binding_shared_secretless ON binding (app_id, instance_id, service)
    WHERE manager = 'platform' AND mode = 'shared' AND state <> 'deleted' AND role_secret IS NULL
        AND role_name IS NOT NULL;
CREATE INDEX binding_shared_group ON binding (app_id, instance_id, service)
    WHERE manager = 'platform' AND mode = 'shared' AND state <> 'deleted';

-- The permission mirror counts the changes it gave up on, because OpenFGA refuses them or they cannot be read
-- (§18). Replicas of earlier builds leave it as it is.
ALTER TABLE fga_state ADD COLUMN skipped bigint NOT NULL DEFAULT 0;
