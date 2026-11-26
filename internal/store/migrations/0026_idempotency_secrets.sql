-- SPDX-License-Identifier: Apache-2.0
-- Idempotency keys no longer keep responses that hold a one-time secret (those sent with Cache-Control: no-store):
-- such a key records only that the request ran, and a retry is refused instead of replayed.
ALTER TABLE idempotency_key ADD COLUMN replayable boolean NOT NULL DEFAULT true;

-- Rows from before this change may hold secrets in clear text, and which ones cannot be told apart: drop every
-- stored response. A retry of one of those requests is refused, so nothing runs twice.
UPDATE idempotency_key SET response = NULL, replayable = false WHERE status IS NOT NULL;

-- Row-level security for the two shared tables that can have it (decision D3, technical specification §3).
-- A caller (user, app or SCIM token, set as matura.user_id) reaches only its own keys; operator scope clears the
-- expired ones.
ALTER TABLE idempotency_key ENABLE ROW LEVEL SECURITY;
ALTER TABLE idempotency_key FORCE ROW LEVEL SECURITY;
CREATE POLICY own_keys ON idempotency_key
    USING (principal = matura_current_user() OR matura_is_operator())
    WITH CHECK (principal = matura_current_user() OR matura_is_operator());

-- Webhook endpoints belong to the installation: only operators, the relay and the health checks read them.
ALTER TABLE webhook_endpoint ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_endpoint FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_only ON webhook_endpoint
    USING (matura_is_operator()) WITH CHECK (matura_is_operator());
