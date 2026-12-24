-- SPDX-License-Identifier: Apache-2.0
-- Access reviews with many items are applied in several transactions: from the first one to the last the review is
-- `completing`, and the lifecycle worker goes on where the last one stopped.
--
-- Only the list of allowed states grows: a maturad from before this migration never writes the new one, and treats a
-- review in it as one that is no longer open, so it works beside this one during a rolling upgrade.

ALTER TABLE access_review DROP CONSTRAINT access_review_status_check;
ALTER TABLE access_review ADD CONSTRAINT access_review_status_check
    CHECK (status IN ('open', 'completing', 'completed', 'cancelled')) NOT VALID;
-- validated in the next file, in a transaction of its own

-- What the worker looks for every round. No review is in this state yet: the index is empty and quick to build.
CREATE INDEX IF NOT EXISTS access_review_completing ON access_review (due_at) WHERE status = 'completing';
