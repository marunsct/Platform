-- SPDX-License-Identifier: Apache-2.0
-- Suspension reaches the database server (docs/spec/02-technical-specification.md §7.3). The login of a tenant's own
-- role (schema and database mode) is disabled while the tenant is suspended or waiting for deletion.
--   login_disabled  what the provisioner last finished applying to the role
--   access_pending  a change of the login is being applied; set first, so that an interrupted one is applied again
ALTER TABLE placement
    ADD COLUMN login_disabled boolean NOT NULL DEFAULT false,
    ADD COLUMN access_pending boolean NOT NULL DEFAULT false;
