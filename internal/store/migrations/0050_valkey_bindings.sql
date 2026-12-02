-- SPDX-License-Identifier: Apache-2.0
-- Valkey bindings (docs/spec/02-technical-specification.md §7.9.3): a binding may be in mode "tenant", an ACL user of
-- the tenant's own, and a Valkey binding names what its keys start with and which engine serves it.
--
-- Both columns are null for every existing row and for Postgres. The placement view does not show them, so replicas
-- from before this migration are not affected. The constraint is added NOT VALID and validated in 0051.

ALTER TABLE binding
    ADD COLUMN key_prefix text,
    ADD COLUMN provider   text;

ALTER TABLE binding DROP CONSTRAINT placement_mode_check;
ALTER TABLE binding ADD CONSTRAINT binding_mode_check
    CHECK (mode IN ('shared', 'schema', 'database', 'tenant')) NOT VALID;
