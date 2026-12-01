-- SPDX-License-Identifier: Apache-2.0
-- Erasing a person also erases what organisations' directories provisioned about them (technical specification §14.2).
--
-- Until now an erased person's SCIM records (userName, externalId, addresses, names, enterprise attributes) stayed in
-- scim_user, with their group memberships, and the audit log showed their userName and externalId. DeleteUser now
-- deletes the records, and audit_redaction keeps hashes of those values too, so that readers show the pseudonym
-- instead in events about the person. This file does the same for the people erased before it: their values are
-- hashed the way maturad hashes them (sha256 of the trimmed, lower-cased text), then their records deleted. Apps are
-- not told of the group memberships deleted here: their memberships ended, with events, when they were erased.
--
-- Additive for older binaries: a column with a default (an older maturad writes audit_redaction without it and reads
-- it not at all), an index and deletions. A person an older replica erases during the rolling upgrade keeps their
-- records; docs/guide/upgrade.md has the statements to run once every replica runs this build.
SELECT set_config('matura.scope', 'operator', true);

ALTER TABLE audit_redaction ADD COLUMN value_hashes bytea[] NOT NULL DEFAULT '{}';

-- DeleteUser finds an erased person's records in every tenant by user. Building it reads scim_user; on a very large
-- one, create it beforehand with CREATE INDEX CONCURRENTLY and the same name and columns: this file then finds it.
CREATE INDEX IF NOT EXISTS scim_user_user ON scim_user (user_id);

UPDATE audit_redaction r SET value_hashes = ARRAY(
    SELECT DISTINCT sha256(convert_to(lower(btrim(v, E' \t\n\r\f\v')), 'UTF8'))
    FROM scim_user s
    CROSS JOIN LATERAL unnest(ARRAY[s.user_name, s.external_id, s.email, s.given_name, s.family_name, s.display_name]
        || ARRAY(SELECT e #>> '{}' FROM jsonb_path_query(s.emails, '$[*].value') e)) AS v
    WHERE s.user_id = r.user_id AND v IS NOT NULL AND btrim(v, E' \t\n\r\f\v') <> '')
WHERE EXISTS (SELECT 1 FROM scim_user s WHERE s.user_id = r.user_id);

DELETE FROM scim_managed_grant m USING app_user u WHERE u.id = m.user_id AND u.status = 'deleted';
-- their group memberships go with them (ON DELETE CASCADE)
DELETE FROM scim_user s USING app_user u WHERE u.id = s.user_id AND u.status = 'deleted';
