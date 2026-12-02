-- SPDX-License-Identifier: Apache-2.0
-- Sign-in accounts still to be deleted in the identity provider (technical specification §14.2).
--
-- Erasing a person writes the row in the same transaction, and so does maturad when it discards an account it made and
-- cannot use. The request tries the deletion at once; the privacy worker repeats it, backing off, until the identity
-- provider has done it (an account that is already gone counts) and the row is removed.
--
-- A new table only: a maturad from before this migration keeps working beside it during a rolling upgrade, and the
-- erasures it handles itself leave no row.
CREATE TABLE directory_deletion (
    user_id         uuid PRIMARY KEY, -- no reference: a discarded account may have no app_user row
    requested_at    timestamptz NOT NULL DEFAULT now(),
    attempts        integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text
);
CREATE INDEX directory_deletion_due ON directory_deletion (next_attempt_at);
ALTER TABLE directory_deletion ENABLE ROW LEVEL SECURITY;
ALTER TABLE directory_deletion FORCE ROW LEVEL SECURITY;
-- the installation's own work: no tenant reads or writes it
CREATE POLICY operator_only ON directory_deletion USING (matura_is_operator()) WITH CHECK (matura_is_operator());
