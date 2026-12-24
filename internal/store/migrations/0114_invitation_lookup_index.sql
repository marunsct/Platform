-- SPDX-License-Identifier: Apache-2.0
-- Invitations by address, and by the person who accepted them (the export and the erasure of a person, a first social
-- sign-in). Until this commits no invitation can be written. On a large installation, create both beforehand with CREATE
-- INDEX CONCURRENTLY and the same names, columns and condition (docs/guide/upgrade.md): this file then finds them and
-- does nothing.
CREATE INDEX IF NOT EXISTS invitation_email_lower ON invitation (email_lower);
CREATE INDEX IF NOT EXISTS invitation_accepted_by ON invitation (accepted_by) WHERE accepted_by IS NOT NULL;
