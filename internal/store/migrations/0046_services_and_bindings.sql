-- SPDX-License-Identifier: Apache-2.0
-- Linked services (ADR 0010, docs/spec/02-technical-specification.md §7.9.4): service_instance generalises db_server
-- and binding generalises placement. The rows, ids and sealed secrets stay where they are: the tables are renamed, and
-- the names in the secrets' associated data ("db_server:<id>", "placement:<id>:<purpose>") do not change.
--
-- Older replicas keep working during a rolling upgrade: db_server and placement become views of the same columns, over
-- the postgres instances and the bindings of the service "main". Both are security_invoker, so row-level security
-- applies to whoever queries them, as it did on the tables.

-- row-level security is forced on the placements, for the owner too
SELECT set_config('matura.scope', 'operator', true);

ALTER TABLE db_server RENAME TO service_instance;
ALTER TABLE service_instance ADD COLUMN kind text NOT NULL DEFAULT 'postgres';
ALTER TABLE service_instance ADD CONSTRAINT service_instance_kind_check CHECK (kind IN ('postgres', 'valkey')) NOT VALID;

ALTER TABLE placement RENAME TO binding;
ALTER TABLE binding RENAME COLUMN db_server_id TO instance_id;
-- main_app_id is app_id for the service "main" and null otherwise. The placement view shows it as app_id, so that the
-- upsert an older replica makes, ON CONFLICT (tenant_id, app_id), still finds a unique index: binding itself is unique
-- on (tenant_id, app_id, service). A placement row is one binding, one per tenant and app; the update below is small.
ALTER TABLE binding
    ADD COLUMN service     text NOT NULL DEFAULT 'main',
    ADD COLUMN kind        text NOT NULL DEFAULT 'postgres',
    ADD COLUMN main_app_id uuid;
UPDATE binding SET main_app_id = app_id;
CREATE UNIQUE INDEX binding_tenant_app_service_key ON binding (tenant_id, app_id, service);
CREATE UNIQUE INDEX binding_tenant_main_app_key ON binding (tenant_id, main_app_id);
ALTER TABLE binding DROP CONSTRAINT placement_tenant_id_app_id_key;
ALTER INDEX placement_work RENAME TO binding_work;

CREATE FUNCTION matura_binding_app() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.app_id := coalesce(NEW.app_id, NEW.main_app_id); -- an insert through the view names main_app_id only
    NEW.main_app_id := CASE WHEN NEW.service = 'main' THEN NEW.app_id END;
    RETURN NEW;
END $$;
CREATE TRIGGER binding_app BEFORE INSERT OR UPDATE OF app_id, main_app_id, service ON binding
    FOR EACH ROW EXECUTE FUNCTION matura_binding_app();

CREATE VIEW db_server WITH (security_invoker = true) AS
    SELECT id, name, host, port, admin_user, admin_secret, region, dedicated, labels, status, version, created_at,
        updated_at, admin_secret_fingerprint, sslmode
    FROM service_instance WHERE kind = 'postgres';

CREATE VIEW placement WITH (security_invoker = true) AS
    SELECT id, tenant_id, main_app_id AS app_id, mode, manager, instance_id AS db_server_id, database_name, schema_name,
        role_name, role_secret, location_label, state, error, version, created_at, updated_at, owner_role_name,
        owner_role_secret, data_deleted_at, attempts, next_attempt_at, dedicated, login_disabled, access_pending,
        role_limits, password_changed_at, pending_role_secret, pending_owner_secret, rotation_attempt_at,
        rotation_attempts
    FROM binding WHERE service = 'main';

-- Whoever could use a table may use its view, from the moment the view exists: maturad migrate grants the runtime
-- role only after every file has run, and older replicas query the views meanwhile.
DO $$
DECLARE g record;
BEGIN
    FOR g IN SELECT v.name AS view, a.grantee::regrole::text AS role, a.privilege_type AS privilege
        FROM (VALUES ('service_instance', 'db_server'), ('binding', 'placement')) AS v(source, name)
        JOIN pg_class c ON c.oid = v.source::regclass
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE a.grantee <> c.relowner AND a.grantee <> 0
          AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
    LOOP
        EXECUTE format('GRANT %s ON %I TO %s', g.privilege, g.view, g.role);
    END LOOP;
END $$;
