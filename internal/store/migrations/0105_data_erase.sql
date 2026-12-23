-- SPDX-License-Identifier: Apache-2.0
-- Erasing a person inside apps by the data map (ADR 0012 §23, package W11). When a person is erased, one data_run of
-- kind erase is made per binding of an organisation they belonged to whose service's map marks a person column.
--
-- subject_id is the erased person's Matura user id: what the run erases. It is never shown to an organisation, an app's
-- report or a log beyond the run itself; they are shown the pseudonym. NULL on every other kind of run.
--
-- next_attempt_at is when an erase run's next turn is due: a turn that did not end erased leaves it queued, with a
-- back-off. NULL on every other kind of run.
--
-- Two nullable columns and two partial indexes: an older maturad never names them, never takes a run of kind erase
-- (its queues select plan and check only), and works beside them during a rolling upgrade.

ALTER TABLE data_run ADD COLUMN subject_id uuid;
ALTER TABLE data_run ADD COLUMN next_attempt_at timestamptz;
CREATE INDEX data_run_erase_due ON data_run (next_attempt_at) WHERE kind = 'erase' AND state IN ('queued', 'running');
CREATE INDEX data_run_subject ON data_run (subject_id, created_at) WHERE subject_id IS NOT NULL;
