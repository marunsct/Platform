-- SPDX-License-Identifier: Apache-2.0
-- The passwords of platform-managed database roles are changed in place on a schedule (docs/spec/02-technical-
-- specification.md §7.4). Shared mode's placements of one app on one server hold the same passwords and change together.
--   password_changed_at     when the role last got a new password; the next change is a rotation period later
--   pending_*_secret        the next password, stored before the server is told it, so that a change interrupted
--                           halfway is finished with the same password (sealed like the current one)
--   rotation_attempt_at     not before then, after a change that failed
ALTER TABLE placement
    ADD COLUMN password_changed_at  timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN pending_role_secret  bytea,
    ADD COLUMN pending_owner_secret bytea,
    ADD COLUMN rotation_attempt_at  timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN rotation_attempts    integer NOT NULL DEFAULT 0;
