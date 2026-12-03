-- SPDX-License-Identifier: Apache-2.0
-- Launch with the organisation already chosen (docs/review/2026-12-03-launch-with-organisation.md, package P4): the
-- portal's tile opens maturad's GET /v1/launch?t=<ticket>, which records the organisation for the person's sign-in
-- session and the app's client; Keycloak's chooser reads the record at the next authorisation request and asks no
-- question. The record grants nothing: token-context decides at every token and never reads it.
--
-- New tables only: a maturad from before this migration never names them and works beside it during a rolling upgrade
-- (its launcher gives the app's own address, as before).

-- One row per person, Keycloak sign-in session (the token's sid) and client; a new launch replaces it. Rows older than
-- 12 hours are ignored and removed by the purger. No tenant data: ids only, like app_user.last_tenant_id.
CREATE TABLE launch_choice (
    user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    session_id text NOT NULL CHECK (length(session_id) BETWEEN 1 AND 255),
    client_id  text NOT NULL CHECK (length(client_id) BETWEEN 1 AND 255),
    tenant_id  uuid NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    chosen_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, session_id, client_id)
);
CREATE INDEX launch_choice_chosen_at ON launch_choice (chosen_at);
CREATE INDEX launch_choice_tenant ON launch_choice (tenant_id);

-- The tickets already used: a ticket opens an app once. Rows are removed an hour after the ticket expired.
CREATE TABLE launch_ticket (
    nonce      text PRIMARY KEY CHECK (length(nonce) BETWEEN 16 AND 64),
    expires_at timestamptz NOT NULL
);
CREATE INDEX launch_ticket_expires_at ON launch_ticket (expires_at);

-- The keys tickets are signed with: 32 random bytes each, sealed by the installation's key ring (associated data
-- "launch_key:<id>"). The newest signs; the others are still accepted for a day after a newer one appeared.
CREATE TABLE launch_key (
    id         uuid PRIMARY KEY,
    secret     bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- maturad's own: no tenant reads or writes them
ALTER TABLE launch_choice ENABLE ROW LEVEL SECURITY;
ALTER TABLE launch_choice FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON launch_choice USING (matura_is_operator()) WITH CHECK (matura_is_operator());

ALTER TABLE launch_ticket ENABLE ROW LEVEL SECURITY;
ALTER TABLE launch_ticket FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON launch_ticket USING (matura_is_operator()) WITH CHECK (matura_is_operator());

ALTER TABLE launch_key ENABLE ROW LEVEL SECURITY;
ALTER TABLE launch_key FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON launch_key USING (matura_is_operator()) WITH CHECK (matura_is_operator());
