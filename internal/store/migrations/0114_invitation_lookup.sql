-- SPDX-License-Identifier: Apache-2.0
-- Invitations by the address invited, in every organisation: the address in lower case, in a column of its own.
--
-- invitation has row-level security, under which Postgres uses an index only for comparisons it knows to leak nothing.
-- A call of lower() on a column is not one, so an index on lower(email) would never serve these lookups; one on a plain
-- column does.
--
-- A trigger keeps the column, whoever writes the row: a maturad from before this migration does not know it. Not a
-- generated column, which rewrites the table while nobody can read it. The column can be added without looking at a
-- row; 0114_invitation_lookup_fill.sql fills the rows there are, and 0114_invitation_lookup_index.sql builds the
-- indexes, each in its own transaction so that this one's lock is held for a moment only.
--
-- Every statement of the three may have been run before the upgrade (docs/guide/upgrade.md): it then changes nothing.
ALTER TABLE invitation ADD COLUMN IF NOT EXISTS email_lower text;

CREATE OR REPLACE FUNCTION matura_invitation_email_lower() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.email_lower := lower(NEW.email);
    RETURN NEW;
END $$;

CREATE OR REPLACE TRIGGER invitation_set_email_lower BEFORE INSERT OR UPDATE OF email, email_lower ON invitation
    FOR EACH ROW EXECUTE FUNCTION matura_invitation_email_lower();
