-- SPDX-License-Identifier: Apache-2.0
-- The Postgres limits of a plan (limits.postgres) on a tenant's own role (docs/spec/02-technical-specification.md
-- §7.7). role_limits is what the provisioner last finished applying; a role is changed when what the tenant's plan and
-- overrides ask for differs. access_pending (0036) covers an interrupted change of the limits too.
ALTER TABLE placement ADD COLUMN role_limits jsonb NOT NULL DEFAULT '{}';
