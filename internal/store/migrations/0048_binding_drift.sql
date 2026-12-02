-- SPDX-License-Identifier: Apache-2.0
-- The drift pass (docs/spec/02-technical-specification.md §7.9.4): what each platform-managed binding names is checked
-- hourly. drift_check_at is when next; drift is what the last check found and could not repair.
--
-- The default is the same for every existing row and rewrites nothing; replicas that do not know the columns get it
-- too. The index is built under a lock that blocks writes to binding: one row per tenant, app and service.
ALTER TABLE binding
    ADD COLUMN drift_check_at timestamptz NOT NULL DEFAULT now() + interval '1 hour',
    ADD COLUMN drift          text;

CREATE INDEX binding_drift ON binding (drift_check_at)
    WHERE manager = 'platform' AND state IN ('provisioned', 'migrating', 'ready');
