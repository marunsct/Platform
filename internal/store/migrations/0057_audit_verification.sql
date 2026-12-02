-- SPDX-License-Identifier: Apache-2.0
-- What the background verification of the audit chains found (technical specification §13).
--
-- Recomputing a chain reads every event of it, which is too much for one request. maturad's privacy worker does it a
-- little at a time and keeps the result on the chain's own row; the readiness report, the trust page and
-- audit:verify answer from there. The columns are all null until the worker has looked at the chain, and writers of
-- the audit log never touch them. Row-level security of audit_chain applies to them as to the head.
ALTER TABLE audit_chain
    ADD COLUMN verified_seq        bigint,       -- the chain is checked from its anchor up to this position
    ADD COLUMN verified_hash       text,         -- hex hash of that event: where the next check goes on
    ADD COLUMN verified_ok         boolean,      -- false: a break was found, described by verified_break
    ADD COLUMN verified_break      jsonb,
    ADD COLUMN verified_at         timestamptz,  -- last time the check reached the head or a break; null: never yet
    ADD COLUMN verify_attempted_at timestamptz,  -- last time the worker took this chain, whatever came of it
    ADD COLUMN full_verified_at    timestamptz,  -- last time a pass from the anchor to the head finished
    ADD COLUMN full_seq            bigint,       -- where the periodic pass from the anchor is; null: none under way
    ADD COLUMN full_hash           text;
