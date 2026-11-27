-- SPDX-License-Identifier: Apache-2.0
-- What keeps the provisioner's work level as an installation grows (docs/spec/02-technical-specification.md §7.4).
--
-- 0042 gave every existing password the same age, so all would fall due in the same second, 30 days later, and every
-- 30 days after that. Each is made older by its own part of those 30 days: they fall due evenly over the 30 days that
-- follow, and stay apart. Shared mode's bindings of an app, instance and service hold one pair of passwords and move
-- together. With a longer period the first changes come early by that much, never late.

--
-- The provisioner asked every two seconds which tenant's login differs from what its tenant asks for (status, and the
-- Postgres limits of its plan and overrides) by reading every binding. role_check now marks the bindings for which
-- that may be so: triggers set it on whatever can make a difference, whoever writes it (replicas of earlier builds
-- during a rolling upgrade too), and the provisioner clears it on those it finds as they should be. The triggers write
-- the flag even where it is set already: the write waits for a check that holds the row, which would otherwise clear
-- a flag for a change it could not see. A release that changes what a role should be must flag the bindings again.

-- row-level security is forced on the bindings, for the owner too
SELECT set_config('matura.scope', 'operator', true);

ALTER TABLE binding ADD COLUMN role_check boolean NOT NULL DEFAULT false;

-- every existing login is looked at once
UPDATE binding SET role_check = true, password_changed_at = password_changed_at - make_interval(secs => 30 * 86400 *
        CASE WHEN mode = 'shared'
             THEN (hashtextextended(app_id::text || instance_id::text || service, 0) & 2147483647) / 2147483648.0
             ELSE random() END)
    WHERE manager = 'platform' AND role_name IS NOT NULL AND instance_id IS NOT NULL AND state <> 'deleted';

CREATE INDEX binding_role_check ON binding (next_attempt_at, id) WHERE role_check;

CREATE FUNCTION matura_binding_role_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.manager = 'platform' AND NEW.mode IN ('schema', 'database', 'tenant') AND NEW.state <> 'deleted'
       AND NEW.role_name IS NOT NULL AND NEW.instance_id IS NOT NULL THEN
        NEW.role_check := true;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER binding_role_check BEFORE INSERT OR UPDATE OF tenant_id, kind, mode, manager, state, role_name,
    instance_id, login_disabled, access_pending, role_limits ON binding
    FOR EACH ROW EXECUTE FUNCTION matura_binding_role_check();

CREATE FUNCTION matura_tenant_role_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE binding SET role_check = true WHERE tenant_id = NEW.id;
    RETURN NULL;
END $$;
CREATE TRIGGER tenant_role_check AFTER UPDATE OF status, plan, entitlement_overrides ON tenant
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status OR OLD.plan IS DISTINCT FROM NEW.plan
        OR OLD.entitlement_overrides IS DISTINCT FROM NEW.entitlement_overrides)
    EXECUTE FUNCTION matura_tenant_role_check();

CREATE FUNCTION matura_plan_role_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE binding b SET role_check = true FROM tenant t WHERE t.id = b.tenant_id AND t.plan = NEW.id;
    RETURN NULL;
END $$;
CREATE TRIGGER plan_role_check AFTER UPDATE OF limits ON plan
    FOR EACH ROW WHEN (OLD.limits -> 'postgres' IS DISTINCT FROM NEW.limits -> 'postgres')
    EXECUTE FUNCTION matura_plan_role_check();
