-- SPDX-License-Identifier: Apache-2.0
-- Approvals (technical specification §20.6): an app asks one named person whether an agent may do something, the person
-- answers at Matura, and the app acts once. The answer itself is kept in agent_oversight and the audit log; these rows
-- go after 90 days.
--
-- id is Matura's, request_id the app's own. expires_at bounds the answer and the use of it: a row that is pending, or
-- approved and not used, past it counts as expired whether or not state says so yet. mailed_at is when the person was
-- sent a message about it.
CREATE TABLE approval (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    app_id      uuid NOT NULL REFERENCES app(id),
    request_id  text NOT NULL,
    agent_id    uuid NOT NULL,
    person_id   uuid NOT NULL,
    permission  text NOT NULL,
    summary     text NOT NULL,
    state       text NOT NULL CHECK (state IN ('pending','approved','refused','expired','used')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    decided_at  timestamptz,
    used_at     timestamptz,
    mailed_at   timestamptz,
    UNIQUE (tenant_id, app_id, request_id)
);
-- a person's own requests, those waiting and those answered lately
CREATE INDEX approval_person ON approval (person_id, created_at);

ALTER TABLE approval ENABLE ROW LEVEL SECURITY;
ALTER TABLE approval FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON approval
    USING (tenant_id = matura_current_tenant() OR matura_is_operator())
    WITH CHECK (tenant_id = matura_current_tenant() OR matura_is_operator());
