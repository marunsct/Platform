-- SPDX-License-Identifier: Apache-2.0
-- Defaults that depend on how old an installation is, decided once, when it is first migrated to this version
-- (docs/spec/02-technical-specification.md §4). A setting in the environment overrides them.
--
-- operator_second_factor: whether maturad asks an operator for proof of a second factor. An installation somebody has
-- signed in to keeps working as before ('off') until its operators turn it on, which needs the current Keycloak image
-- and realm; a new one asks from the start ('required'). app_user holds every account that ever called, and rows are
-- never removed from it, so a first migration interrupted and run again decides the same.
CREATE TABLE installation_default (
    name  text PRIMARY KEY,
    value text NOT NULL
);

INSERT INTO installation_default (name, value)
SELECT 'operator_second_factor', CASE WHEN EXISTS (SELECT 1 FROM app_user) THEN 'off' ELSE 'required' END;
