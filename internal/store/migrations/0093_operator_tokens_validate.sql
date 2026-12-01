-- SPDX-License-Identifier: Apache-2.0
-- The second half of 0093: validating takes a SHARE UPDATE EXCLUSIVE lock, so audit writes carry on during the scan.
-- It has to be a transaction of its own, after the one that added the constraint has committed.
ALTER TABLE audit_event VALIDATE CONSTRAINT audit_event_actor_kind_check;
