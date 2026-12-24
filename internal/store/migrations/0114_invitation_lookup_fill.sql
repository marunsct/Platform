-- SPDX-License-Identifier: Apache-2.0
-- Fills invitation.email_lower (0114_invitation_lookup.sql) in the rows written before its trigger. Reading and adding
-- invitations goes on meanwhile; a change to an invitation being filled waits until this commits.
SELECT set_config('matura.scope', 'operator', true); -- the policies apply to the owner too
UPDATE invitation SET email_lower = lower(email) WHERE email_lower IS NULL;
SELECT set_config('matura.scope', '', true);
