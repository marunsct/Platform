-- SPDX-License-Identifier: Apache-2.0
-- The app data map's lifecycle (ADR 0012 §7.1, package W6): the read-only logins an operator registers so that Matura can
-- count an organisation's rows in an app's own database, an operator's approval of a data map, and the runs (plans,
-- checks, claims, vouches) with their reports.
--
-- New tables only: a maturad from before this migration never names them and works beside it during a rolling upgrade
-- (it marks an app's claimed deletion done at once, unchecked, as before). No change to binding or job.

CREATE TABLE app_data_login (
    id                 uuid PRIMARY KEY,
    app_id             uuid NOT NULL REFERENCES app(id) ON DELETE CASCADE,
    service            text NOT NULL,
    purpose            text NOT NULL CHECK (purpose IN ('check', 'delete')),
    host               text NOT NULL,
    port               integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database_name      text NOT NULL,
    username           text NOT NULL,
    secret             bytea NOT NULL,          -- sealed, associated data "app_data_login:<id>"
    secret_fingerprint text NOT NULL,
    sslmode            text NOT NULL,
    status             text NOT NULL DEFAULT 'untested' CHECK (status IN ('untested', 'ok', 'failing')),
    tested_at          timestamptz,
    test_result        jsonb,                   -- codes only
    proven_at          timestamptz,             -- when a run with this login last counted a row (ADR 0012 §4.5)
    proven_hash        text,
    created_by         uuid NOT NULL,           -- no reference: erasing the person leaves the record
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (app_id, service, purpose)
);

CREATE TABLE app_data_map_approval (
    app_id      uuid NOT NULL REFERENCES app(id) ON DELETE CASCADE,
    service     text NOT NULL,
    map_hash    text NOT NULL,
    approved_by uuid NOT NULL,
    approved_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, service)
);

CREATE TABLE data_run (
    id              uuid PRIMARY KEY,
    tenant_id       uuid REFERENCES tenant(id),   -- NULL: an isolation check of the app
    app_id          uuid NOT NULL REFERENCES app(id),
    service         text NOT NULL,
    binding_id      uuid,                          -- no reference: the views of older replicas
    kind            text NOT NULL CHECK (kind IN ('plan', 'check', 'delete', 'claim', 'vouch', 'isolation', 'export', 'erase')),
    state           text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'succeeded', 'failed')),
    result          text,
    runner          text NOT NULL CHECK (runner IN ('matura', 'agent', 'app', 'operator', 'cli')),
    actor           jsonb NOT NULL,                -- as job.actor
    map_hash        text,
    engine_version  text,
    tables          integer NOT NULL DEFAULT 0,
    counted         bigint NOT NULL DEFAULT 0,
    deleted         bigint NOT NULL DEFAULT 0,
    kept            bigint NOT NULL DEFAULT 0,
    remaining       bigint NOT NULL DEFAULT 0,
    report          jsonb,                         -- ADR 0012 §6.1; safe for the organisation to read
    operator_detail jsonb,                         -- what names the installation's servers
    final           boolean NOT NULL DEFAULT false, -- the run that ended a binding's deletion
    attempts        integer NOT NULL DEFAULT 0,
    created_at      timestamptz NOT NULL DEFAULT now(),
    started_at      timestamptz,
    heartbeat_at    timestamptz,
    finished_at     timestamptz,
    expires_at      timestamptz,
    CHECK ((state IN ('succeeded', 'failed')) = (finished_at IS NOT NULL))
);
CREATE INDEX data_run_binding ON data_run (binding_id, created_at DESC, id DESC);
CREATE INDEX data_run_tenant  ON data_run (tenant_id, created_at DESC, id DESC);
CREATE INDEX data_run_app     ON data_run (app_id, kind, created_at DESC);
CREATE INDEX data_run_waiting ON data_run (created_at) WHERE state IN ('queued', 'running');
CREATE INDEX data_run_expires ON data_run (expires_at) WHERE expires_at IS NOT NULL;

ALTER TABLE app_data_login ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_data_login FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON app_data_login USING (matura_is_operator()) WITH CHECK (matura_is_operator());

ALTER TABLE app_data_map_approval ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_data_map_approval FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON app_data_map_approval USING (matura_is_operator()) WITH CHECK (matura_is_operator());

-- an organisation reads its own runs and writes none; a run with no organisation is the operators'. Two policies, so
-- that the organisation's read does not let it delete what it reads.
ALTER TABLE data_run ENABLE ROW LEVEL SECURITY;
ALTER TABLE data_run FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_read ON data_run FOR SELECT USING (tenant_id = matura_current_tenant());
CREATE POLICY operator_only ON data_run USING (matura_is_operator()) WITH CHECK (matura_is_operator());
