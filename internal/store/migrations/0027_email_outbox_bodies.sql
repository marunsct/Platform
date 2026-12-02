-- SPDX-License-Identifier: Apache-2.0
-- A message body can hold an invitation link or a temporary password, so it goes as soon as the message is sent or
-- given up on (maturad clears it from now on, and prunes rows after 30 days). Clear what was kept before.
SELECT set_config('matura.scope', 'operator', true); -- the policies apply to the owner too
UPDATE email_outbox SET body_text = '' WHERE state IN ('sent', 'failed') AND body_text <> '';
SELECT set_config('matura.scope', '', true);
