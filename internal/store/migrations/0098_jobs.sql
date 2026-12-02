-- SPDX-License-Identifier: Apache-2.0
-- Jobs: operators' long work, run in the background (docs/review/2026-11-29-backend.md A6).
--
-- POST /admin/v1/users:import and POST /admin/v1/keys:rewrap with "Prefer: respond-async" answer 202 with a job, which
-- the jobs leader runs and GET /admin/v1/jobs/{id} reports: progress while it runs, then what the call would have
-- answered. A job whose replica stopped is run again from the start (both kinds may be repeated). The request is
-- cleared when the job ends; the job, result included, is deleted a day after it ended. Installation-wide: read and
-- written only in operator scope.
--
-- A new table only: a maturad from before this migration never names it, and works beside it during a rolling upgrade
-- (it answers those calls at once, as before).
CREATE TABLE job (
    id           uuid PRIMARY KEY,
    kind         text NOT NULL CHECK (kind IN ('users.import', 'keys.rewrap')),
    state        text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'succeeded', 'failed')),
    -- who started it, as the audit log names them: the operator (a person) or the operator token. No reference, so
    -- that erasing the person leaves the record; only they see the job.
    actor        jsonb NOT NULL,
    requested_by uuid NOT NULL,
    input        jsonb,            -- the request; NULL once the job has ended (it may name people)
    result       jsonb,            -- what the call answers when it is not a job
    error        text,
    done         integer NOT NULL DEFAULT 0,
    total        integer NOT NULL DEFAULT 0,
    attempts     integer NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now(),
    started_at   timestamptz,
    heartbeat_at timestamptz,      -- the runner writes it while it works; one that stops is taken over
    finished_at  timestamptz,
    expires_at   timestamptz,      -- set when it ends: the job is deleted then
    CHECK ((state IN ('succeeded', 'failed')) = (finished_at IS NOT NULL))
);
CREATE INDEX job_waiting ON job (created_at) WHERE state IN ('queued', 'running');
CREATE INDEX job_requested_by ON job (requested_by, created_at DESC, id DESC);
CREATE INDEX job_expires ON job (expires_at) WHERE expires_at IS NOT NULL;

ALTER TABLE job ENABLE ROW LEVEL SECURITY;
ALTER TABLE job FORCE ROW LEVEL SECURITY;
-- the installation's own work: no tenant reads or writes it
CREATE POLICY operator_only ON job USING (matura_is_operator()) WITH CHECK (matura_is_operator());
