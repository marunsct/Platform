-- SPDX-License-Identifier: Apache-2.0
-- Which applied migrations an older maturad cannot work beside (docs/guide/upgrade.md, "Rolling back").
--
-- One row per migration file whose leading comment carries the line "matura:breaks-older-binaries"; migrate.go writes
-- it in the transaction that applies the file. maturad refuses to serve or migrate a database that names a file it does
-- not have. A new table only: a maturad from before this migration never reads it, and works beside it.
--
-- IF NOT EXISTS: a marked migration that sorts before this one makes the table itself.
CREATE TABLE IF NOT EXISTS schema_compat (
    migration   text PRIMARY KEY,
    recorded_at timestamptz NOT NULL DEFAULT now()
);
