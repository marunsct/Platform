-- SPDX-License-Identifier: Apache-2.0
-- Limits on an organisation's invitations, and an email outbox that sends each message at most once.
--
-- tenant.invitations_sent counts the invitations made and resent on invitations_day (a UTC date); on another day the
-- count starts again.
--
-- email_outbox.handed_over_at is set right before the text of a message goes to the mail server and cleared when the
-- server refuses it. A pending row that keeps it was accepted, or may have been, and is not sent again.
--
-- invitation_id and invitation_send say which sending of which invitation a message carries (invitation.sent_count at
-- the time), so that one whose link no longer works is dropped instead of sent. No foreign key: a message is not kept
-- from being pruned, nor an invitation from being deleted.
--
-- Columns that are nullable or have a constant default: no table is rewritten, and an older maturad ignores them.
ALTER TABLE tenant
    ADD COLUMN invitations_sent integer NOT NULL DEFAULT 0,
    ADD COLUMN invitations_day  date;
ALTER TABLE email_outbox
    ADD COLUMN handed_over_at  timestamptz,
    ADD COLUMN invitation_id   uuid,
    ADD COLUMN invitation_send integer;

-- The mailer takes the organisations' messages in turn. The index holds unsent messages only; where very many wait,
-- create it before the upgrade under the same name with CREATE INDEX CONCURRENTLY.
CREATE INDEX IF NOT EXISTS email_outbox_tenant_due ON email_outbox (tenant_id, id) WHERE state = 'pending';
