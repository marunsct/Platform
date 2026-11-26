-- Idempotency keys no longer keep responses that hold a one-time secret (those sent with Cache-Control: no-store):
-- such a key records only that the request ran, and a retry is refused instead of replayed.
ALTER TABLE idempotency_key ADD COLUMN replayable boolean NOT NULL DEFAULT true;

-- Rows from before this change may hold secrets in clear text, and which ones cannot be told apart: drop every
-- stored response. A retry of one of those requests is refused, so nothing runs twice.
UPDATE idempotency_key SET response = NULL, replayable = false WHERE status IS NOT NULL;
