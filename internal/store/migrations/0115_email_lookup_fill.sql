-- SPDX-License-Identifier: Apache-2.0
-- Fills email_outbox.to_lower (0115_email_lookup.sql) in the rows written before its trigger. Mail is queued
-- meanwhile; what the mailer records about a message being filled waits until this commits.
SELECT set_config('matura.scope', 'operator', true); -- the policies apply to the owner too
UPDATE email_outbox SET to_lower = lower(to_address) WHERE to_lower IS NULL;
SELECT set_config('matura.scope', '', true);
