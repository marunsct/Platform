-- SPDX-License-Identifier: Apache-2.0
-- Queued and sent mail by the address it goes to, for the erasure of a person: the address in lower case, in a column
-- of its own that a trigger keeps, whoever writes the row. As 0114_invitation_lookup.sql does for invitations, and for
-- the same reason: under row-level security an index on lower(to_address) would never be used.
--
-- The column can be added without looking at a row; 0115_email_lookup_fill.sql fills the rows there are, and
-- 0115_email_lookup_index.sql builds the index, each in its own transaction.
--
-- Every statement of the three may have been run before the upgrade (docs/guide/upgrade.md): it then changes nothing.
ALTER TABLE email_outbox ADD COLUMN IF NOT EXISTS to_lower text;

CREATE OR REPLACE FUNCTION matura_email_to_lower() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.to_lower := lower(NEW.to_address);
    RETURN NEW;
END $$;

CREATE OR REPLACE TRIGGER email_outbox_set_to_lower BEFORE INSERT OR UPDATE OF to_address, to_lower ON email_outbox
    FOR EACH ROW EXECUTE FUNCTION matura_email_to_lower();
