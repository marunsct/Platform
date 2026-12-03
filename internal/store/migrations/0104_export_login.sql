-- SPDX-License-Identifier: Apache-2.0
-- The export login of the app data map (ADR 0012 section 4.9, package W10): a third purpose of a registered login. It
-- reads every column of the mapped tables except the ones the map marks secret, so that Matura can export one
-- organisation's rows of an app's own database. It can write nothing, like the check login.
--
-- Only the list of allowed purposes grows: a maturad from before this migration never writes the new value and works
-- beside it during a rolling upgrade.

ALTER TABLE app_data_login DROP CONSTRAINT app_data_login_purpose_check;
ALTER TABLE app_data_login ADD CONSTRAINT app_data_login_purpose_check CHECK (purpose IN ('check', 'delete', 'export')) NOT VALID;
-- validated in the next file, in a transaction of its own
