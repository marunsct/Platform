-- SPDX-License-Identifier: Apache-2.0
-- A tenant an operator created for an owner who has not accepted the invitation yet: it has no owner, and only such a
-- tenant lets operators send (and re-address) its owner invitation (docs/spec/02-technical-specification.md §5.3).
-- Cleared when its first owner arrives, and never set again.
ALTER TABLE tenant ADD COLUMN awaiting_owner boolean NOT NULL DEFAULT false;
