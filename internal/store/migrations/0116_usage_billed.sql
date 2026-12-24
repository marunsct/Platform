-- SPDX-License-Identifier: Apache-2.0
-- Which usage was handed to a billing provider, so that no other provider is sent it and a rewind leaves it out
-- (technical specification §22.3).
--
-- billed_to is set before usage is sent, and cleared when it is certain that the provider did not count it; billed_at
-- is when it was first handed over. Both are empty in usage from before this migration: how far a maturad that does
-- not set them may have sent is kept per provider instead, in earlier_through. marked_through is the cursor as this
-- version or a later one left it: a cursor that differs was moved by an earlier one.
--
-- Nullable columns and a constant default: no table is rewritten.
ALTER TABLE usage_event
    ADD COLUMN IF NOT EXISTS billed_to text,
    ADD COLUMN IF NOT EXISTS billed_at timestamptz;
ALTER TABLE billing_export
    ADD COLUMN IF NOT EXISTS marked_through  bigint,
    ADD COLUMN IF NOT EXISTS earlier_through bigint NOT NULL DEFAULT 0;
