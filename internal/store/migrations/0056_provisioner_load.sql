-- SPDX-License-Identifier: Apache-2.0
-- What keeps the provisioner's work level as an installation grows (docs/spec/02-technical-specification.md §7.4).
--
-- 0042 gave every existing password the same age, so all would fall due in the same second, 30 days later, and every
-- 30 days after that. Each is made older by its own part of those 30 days: they fall due evenly over the 30 days that
-- follow, and stay apart. Shared mode's bindings of an app, instance and service hold one pair of passwords and move
-- together. With a longer period the first changes come early by that much, never late.

-- row-level security is forced on the bindings, for the owner too
SELECT set_config('matura.scope', 'operator', true);

UPDATE binding SET password_changed_at = password_changed_at - make_interval(secs => 30 * 86400 *
        CASE WHEN mode = 'shared'
             THEN (hashtextextended(app_id::text || instance_id::text || service, 0) & 2147483647) / 2147483648.0
             ELSE random() END)
    WHERE manager = 'platform' AND role_name IS NOT NULL AND instance_id IS NOT NULL AND state <> 'deleted';
