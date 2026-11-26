-- SPDX-License-Identifier: Apache-2.0
-- A webhook endpoint that can no longer catch up is 'failed' (technical specification §8): either events it had not
-- received were pruned from the change feed, or nothing could be delivered to it for as long as the feed keeps
-- events. maturad sends it nothing until an operator restarts it, which skips what it missed.
ALTER TABLE webhook_endpoint DROP CONSTRAINT webhook_endpoint_status_check;
ALTER TABLE webhook_endpoint ADD CONSTRAINT webhook_endpoint_status_check
    CHECK (status IN ('active','failing','failed','disabled')) NOT VALID;
-- NOT VALID: adding it does not scan the table under the exclusive lock; 0034_webhook_failed_validate.sql does.
ALTER TABLE webhook_endpoint
    ADD COLUMN failing_since timestamptz, -- the first failure since the last successful delivery
    ADD COLUMN failed_at     timestamptz,
    ADD COLUMN failed_reason text;
DROP INDEX webhook_endpoint_due;
CREATE INDEX webhook_endpoint_due ON webhook_endpoint (next_attempt_at) WHERE status IN ('active','failing');
