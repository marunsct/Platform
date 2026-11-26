-- SPDX-License-Identifier: Apache-2.0
-- The second half of 0033: validating takes a SHARE UPDATE EXCLUSIVE lock, in a transaction of its own after the one
-- that added the constraint has committed.
ALTER TABLE webhook_endpoint VALIDATE CONSTRAINT webhook_endpoint_status_check;
