-- SPDX-License-Identifier: Apache-2.0
-- The names of organisations and workspaces have at most 120 characters (finding A4 of
-- docs/review/2026-11-29-backend.md). They are copied into events to apps, audit records, emails and Keycloak's
-- organisation chooser.
--
-- A trigger, not a CHECK constraint: earlier versions took names of any length, and a constraint, NOT VALID included,
-- is checked on every update of a row, so an organisation with a longer name could no longer be suspended, deleted or
-- given another plan. The trigger holds new rows and changed names; a longer name already stored stays until someone
-- changes it. Nothing is rewritten or scanned. A maturad from before this migration that writes a longer name during a
-- rolling upgrade is refused.
CREATE FUNCTION matura_check_name_length() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF char_length(NEW.name) > 120 THEN
        RAISE EXCEPTION 'a name has at most 120 characters'
            USING ERRCODE = 'check_violation', CONSTRAINT = TG_TABLE_NAME || '_name_length', TABLE = TG_TABLE_NAME;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER tenant_name_length_new BEFORE INSERT ON tenant
    FOR EACH ROW EXECUTE FUNCTION matura_check_name_length();
CREATE TRIGGER tenant_name_length_changed BEFORE UPDATE OF name ON tenant
    FOR EACH ROW WHEN (NEW.name IS DISTINCT FROM OLD.name) EXECUTE FUNCTION matura_check_name_length();
CREATE TRIGGER workspace_name_length_new BEFORE INSERT ON workspace
    FOR EACH ROW EXECUTE FUNCTION matura_check_name_length();
CREATE TRIGGER workspace_name_length_changed BEFORE UPDATE OF name ON workspace
    FOR EACH ROW WHEN (NEW.name IS DISTINCT FROM OLD.name) EXECUTE FUNCTION matura_check_name_length();
